package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"mini-control-plane/internal/config"
	"mini-control-plane/internal/types"
)

type Agent struct {
	cfg    config.Config
	log    *slog.Logger
	client *http.Client
}

func New(cfg config.Config, log *slog.Logger) *Agent {
	return &Agent{
		cfg: cfg,
		log: log,
		client: &http.Client{
			Timeout: 45 * time.Second,
		},
	}
}

func (a *Agent) Generate(ctx context.Context, req types.GenerateRequest) (types.GenerateResponse, error) {
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return types.GenerateResponse{}, fmt.Errorf("content is required")
	}
	source := req.Source
	if source == "" || source == "auto" {
		source = DetectSource(content)
	}

	if a.cfg.LLMAPIKey != "" {
		spec, rationale, err := a.fromLLM(ctx, source, content, req.ServiceName)
		if err == nil {
			return types.GenerateResponse{Spec: spec, GeneratedBy: "llm", Rationale: rationale}, nil
		}
		a.log.Warn("llm generate failed, falling back to heuristic", "err", err)
	}

	spec, rationale, err := Heuristic(source, content, req.ServiceName)
	if err != nil {
		return types.GenerateResponse{}, err
	}
	return types.GenerateResponse{Spec: spec, GeneratedBy: "heuristic", Rationale: rationale}, nil
}

const systemPrompt = `You are a control-plane agent. Convert a Dockerfile, docker-compose.yml, or OpenAPI spec into a JSON ServiceSpec used to provision an isolated dedicated tenant instance.

Return ONLY JSON matching this schema (no markdown):
{
  "name": "string",
  "image": "string (omit or empty if the image must be built from the Dockerfile)",
  "command": ["optional","args"],
  "env": {"KEY":"value"},
  "ports": [{"container_port": 6379, "protocol": "tcp", "name": "redis"}],
  "volume_path": "container path for persistent data, or empty",
  "credential_env": "env var that should receive a generated per-tenant password, or empty",
  "resources": {"memory_mb": 256, "nano_cpus": 500000000},
  "healthcheck": {"test": ["CMD","..."], "interval_sec": 10, "timeout_sec": 3, "retries": 3},
  "build": {"dockerfile": "full Dockerfile text if image must be built"},
  "notes": "one-sentence isolation/runtime notes"
}

Rules:
- Prefer official images when FROM is a known service (redis, postgres, mysql, nginx).
- For Redis, set command to use --requirepass ${TENANT_PASSWORD} and credential_env REDIS_PASSWORD, volume_path /data.
- For Postgres, set POSTGRES_USER/POSTGRES_DB env, credential_env POSTGRES_PASSWORD, volume_path /var/lib/postgresql/data.
- Pick conservative resource limits.
- If the input is only OpenAPI, leave image empty, port 8080, and explain that a Dockerfile is still required to build.`

func (a *Agent) fromLLM(ctx context.Context, source, content, serviceName string) (types.ServiceSpec, string, error) {
	user := fmt.Sprintf("source=%s\nservice_name=%s\n\n-----BEGIN INPUT-----\n%s\n-----END INPUT-----", source, serviceName, content)

	body := map[string]any{
		"model": a.cfg.LLMModel,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": user},
		},
		"temperature": 0.1,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return types.ServiceSpec{}, "", err
	}

	endpoint := strings.TrimRight(a.cfg.LLMBaseURL, "/") + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return types.ServiceSpec{}, "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+a.cfg.LLMAPIKey)

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return types.ServiceSpec{}, "", err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return types.ServiceSpec{}, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return types.ServiceSpec{}, "", fmt.Errorf("llm http %d: %s", resp.StatusCode, truncate(payload, 400))
	}

	var chat struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(payload, &chat); err != nil {
		return types.ServiceSpec{}, "", err
	}
	if len(chat.Choices) == 0 {
		return types.ServiceSpec{}, "", fmt.Errorf("llm returned no choices")
	}

	spec, err := decodeSpec(chat.Choices[0].Message.Content)
	if err != nil {
		return types.ServiceSpec{}, "", err
	}
	if spec.Name == "" && serviceName != "" {
		spec.Name = serviceName
	}
	if len(spec.Ports) == 0 {
		spec.Ports = []types.PortSpec{{ContainerPort: 8080, Protocol: "tcp"}}
	}
	rationale := spec.Notes
	if rationale == "" {
		rationale = "LLM-generated ServiceSpec from " + source
	}
	return spec, rationale, nil
}

func decodeSpec(content string) (types.ServiceSpec, error) {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var spec types.ServiceSpec
	if err := json.Unmarshal([]byte(content), &spec); err != nil {
		return types.ServiceSpec{}, fmt.Errorf("parse llm json: %w", err)
	}
	return spec, nil
}

func truncate(b []byte, n int) string {
	s := string(b)
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
