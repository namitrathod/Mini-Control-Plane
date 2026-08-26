package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	ListenAddr     string
	DataDir        string
	PortRangeStart int
	PortRangeEnd   int
	MaxTenants     int
	MaxReplicas    int
	ReconcileEvery time.Duration
	ProvisionWait  time.Duration
	LLMAPIKey      string
	LLMBaseURL     string
	LLMModel       string
	DockerHost     string
	HostIP         string
	AdvertiseHost  string
}

func Load() Config {
	return Config{
		ListenAddr:     env("MCP_LISTEN", ":8080"),
		DataDir:        env("MCP_DATA_DIR", "./data"),
		PortRangeStart: envInt("MCP_PORT_START", 20000),
		PortRangeEnd:   envInt("MCP_PORT_END", 29999),
		MaxTenants:     envInt("MCP_MAX_TENANTS", 50),
		MaxReplicas:    envInt("MCP_MAX_REPLICAS", 5),
		ReconcileEvery: envDuration("MCP_RECONCILE_EVERY", 3*time.Second),
		ProvisionWait:  envDuration("MCP_PROVISION_WAIT", 90*time.Second),
		LLMAPIKey:      firstNonEmpty(os.Getenv("MCP_LLM_API_KEY"), os.Getenv("OPENAI_API_KEY")),
		LLMBaseURL:     env("MCP_LLM_BASE_URL", "https://api.openai.com/v1"),
		LLMModel:       env("MCP_LLM_MODEL", "gpt-4o-mini"),
		DockerHost:     os.Getenv("DOCKER_HOST"),
		HostIP:         env("MCP_HOST_IP", "127.0.0.1"),
		AdvertiseHost:  env("MCP_ADVERTISE_HOST", "127.0.0.1"),
	}
}

func (c Config) Validate() error {
	if c.PortRangeStart <= 0 || c.PortRangeEnd <= c.PortRangeStart {
		return fmt.Errorf("invalid port range %d-%d", c.PortRangeStart, c.PortRangeEnd)
	}
	if c.MaxReplicas < 1 {
		return fmt.Errorf("MCP_MAX_REPLICAS must be >= 1")
	}
	return nil
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil {
			return n
		}
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil {
			return d
		}
	}
	return fallback
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
