package agent

import (
	"bufio"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"mini-control-plane/internal/catalog"
	"mini-control-plane/internal/types"
)

var (
	reFrom    = regexp.MustCompile(`(?i)^FROM\s+(\S+)`)
	reExpose  = regexp.MustCompile(`(?i)^EXPOSE\s+(.+)`)
	reEnvEq   = regexp.MustCompile(`(?i)^ENV\s+([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	reEnvSp   = regexp.MustCompile(`(?i)^ENV\s+([A-Za-z_][A-Za-z0-9_]*)\s+(.+)$`)
	reVolume  = regexp.MustCompile(`(?i)^VOLUME\s+(.+)$`)
	reHealth  = regexp.MustCompile(`(?i)^HEALTHCHECK\s+(?:--\S+\s+\S+\s+)*CMD(?:-SHELL)?\s+(.+)$`)
	rePortNum = regexp.MustCompile(`(\d+)`)
)

type composeFile struct {
	Services map[string]composeService `yaml:"services"`
}

type composeService struct {
	Image       string      `yaml:"image"`
	Command     any         `yaml:"command"`
	Environment any         `yaml:"environment"`
	Ports       []any       `yaml:"ports"`
	Volumes     []any       `yaml:"volumes"`
	Healthcheck *struct {
		Test any `yaml:"test"`
	} `yaml:"healthcheck"`
	Build any `yaml:"build"`
}

// DetectSource guesses dockerfile vs compose vs openapi from the blob.
func DetectSource(content string) string {
	trim := strings.TrimSpace(content)
	upper := strings.ToUpper(trim)
	if strings.Contains(upper, "OPENAPI:") || strings.Contains(upper, `"openapi"`) || strings.Contains(upper, "swagger:") {
		return "openapi"
	}
	if strings.HasPrefix(trim, "FROM ") || strings.Contains("\n"+upper, "\nFROM ") {
		return "dockerfile"
	}
	if strings.Contains(trim, "services:") || strings.Contains(trim, "services:\n") {
		return "compose"
	}
	if strings.HasPrefix(trim, "{") && strings.Contains(upper, "PATHS") {
		return "openapi"
	}
	return "dockerfile"
}

func ParseDockerfile(content, serviceName string) types.ServiceSpec {
	spec := types.ServiceSpec{
		Name:      defaultName(serviceName, "app"),
		Env:       map[string]string{},
		Resources: types.ResourceLimits{MemoryMB: 256, NanoCPUs: 500_000_000},
		Build:     &types.BuildSpec{Dockerfile: content},
	}

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := reFrom.FindStringSubmatch(line); m != nil {
			img := m[1]
			if !strings.EqualFold(img, "scratch") && img != "." {
				spec.Image = img
			}
			continue
		}
		if m := reExpose.FindStringSubmatch(line); m != nil {
			for _, p := range strings.Fields(m[1]) {
				p = strings.Split(p, "/")[0]
				n, err := strconv.Atoi(p)
				if err == nil {
					spec.Ports = append(spec.Ports, types.PortSpec{ContainerPort: n, Protocol: "tcp"})
				}
			}
			continue
		}
		if m := reEnvEq.FindStringSubmatch(line); m != nil {
			spec.Env[m[1]] = strings.Trim(m[2], `"'`)
			continue
		}
		if m := reEnvSp.FindStringSubmatch(line); m != nil {
			spec.Env[m[1]] = strings.Trim(m[2], `"'`)
			continue
		}
		if m := reVolume.FindStringSubmatch(line); m != nil {
			raw := strings.TrimSpace(m[1])
			raw = strings.Trim(raw, `[]`)
			parts := strings.Split(raw, ",")
			for _, part := range parts {
				part = strings.Trim(strings.TrimSpace(part), `"'`)
				if part != "" && spec.VolumePath == "" {
					spec.VolumePath = part
				}
			}
			continue
		}
		if m := reHealth.FindStringSubmatch(line); m != nil {
			spec.Healthcheck = &types.Healthcheck{
				Test:        []string{"CMD-SHELL", strings.TrimSpace(m[1])},
				IntervalSec: 10,
				TimeoutSec:  3,
				Retries:     3,
			}
		}
	}

	enrichKnown(&spec)
	if spec.Image == "" {
		spec.Image = "" // provisioner will build from spec.Build
	}
	return spec
}

func ParseCompose(content, serviceName string) (types.ServiceSpec, error) {
	var f composeFile
	if err := yaml.Unmarshal([]byte(content), &f); err != nil {
		return types.ServiceSpec{}, err
	}
	if len(f.Services) == 0 {
		return types.ServiceSpec{}, nil
	}

	name, svc := pickService(f.Services, serviceName)
	spec := types.ServiceSpec{
		Name:      defaultName(serviceName, name),
		Image:     svc.Image,
		Env:       parseEnv(svc.Environment),
		Resources: types.ResourceLimits{MemoryMB: 256, NanoCPUs: 500_000_000},
	}
	if spec.Image == "" {
		spec.Build = &types.BuildSpec{Dockerfile: "FROM alpine:3.20\nCMD [\"sleep\",\"infinity\"]\n"}
	}
	for _, p := range svc.Ports {
		if port := composePort(p); port > 0 {
			spec.Ports = append(spec.Ports, types.PortSpec{ContainerPort: port, Protocol: "tcp"})
		}
	}
	for _, v := range svc.Volumes {
		if path := composeVolumePath(v); path != "" && spec.VolumePath == "" {
			spec.VolumePath = path
		}
	}
	if cmd := composeCommand(svc.Command); len(cmd) > 0 {
		spec.Command = cmd
	}
	if svc.Healthcheck != nil {
		if test := healthTest(svc.Healthcheck.Test); len(test) > 0 {
			spec.Healthcheck = &types.Healthcheck{Test: test, IntervalSec: 10, TimeoutSec: 3, Retries: 3}
		}
	}
	enrichKnown(&spec)
	return spec, nil
}

func ParseOpenAPI(content, serviceName string) types.ServiceSpec {
	spec := types.ServiceSpec{
		Name:      defaultName(serviceName, "api"),
		Image:     "",
		Ports:     []types.PortSpec{{ContainerPort: 8080, Protocol: "tcp", Name: "http"}},
		Resources: types.ResourceLimits{MemoryMB: 256, NanoCPUs: 500_000_000},
		Notes:     "Derived from an OpenAPI document. Pair this spec with a Dockerfile so the control plane can build and run the service.",
	}
	if m := rePortNum.FindString(content); m != "" {
		if n, err := strconv.Atoi(m); err == nil && n > 0 && n < 65536 {
			// Prefer typical HTTP ports if present.
			if strings.Contains(content, ":8080") || strings.Contains(content, "8080") {
				spec.Ports[0].ContainerPort = 8080
			} else if n == 80 || n == 443 || n == 8000 || n == 3000 || n == 8080 {
				spec.Ports[0].ContainerPort = n
			}
		}
	}
	return spec
}

func Heuristic(source, content, serviceName string) (types.ServiceSpec, string, error) {
	if source == "" || source == "auto" {
		source = DetectSource(content)
	}
	var spec types.ServiceSpec
	var err error
	rationale := ""
	switch source {
	case "compose":
		spec, err = ParseCompose(content, serviceName)
		rationale = "Parsed docker-compose.yml: image, ports, environment, and the first named volume mount."
	case "openapi":
		spec = ParseOpenAPI(content, serviceName)
		rationale = "Extracted a default HTTP port from the OpenAPI document. Supply a Dockerfile to build the image."
	default:
		spec = ParseDockerfile(content, serviceName)
		rationale = "Parsed Dockerfile instructions (FROM, EXPOSE, ENV, VOLUME, HEALTHCHECK) into a tenant ServiceSpec."
		source = "dockerfile"
	}
	if spec.Name == "" {
		spec.Name = "app"
	}
	if len(spec.Ports) == 0 {
		spec.Ports = []types.PortSpec{{ContainerPort: 8080, Protocol: "tcp"}}
		rationale += " No EXPOSE/ports found; defaulted container port to 8080."
	}
	return spec, rationale, err
}

func enrichKnown(spec *types.ServiceSpec) {
	img := strings.ToLower(spec.Image)
	switch {
	case strings.Contains(img, "redis"):
		if known, ok := catalog.Lookup("redis"); ok {
			mergeCatalog(spec, known)
		}
	case strings.Contains(img, "postgres"):
		if known, ok := catalog.Lookup("postgres"); ok {
			mergeCatalog(spec, known)
		}
	}
	for k := range spec.Env {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "password") && spec.CredentialEnv == "" {
			spec.CredentialEnv = k
		}
	}
}

func mergeCatalog(dst *types.ServiceSpec, src types.ServiceSpec) {
	if dst.VolumePath == "" {
		dst.VolumePath = src.VolumePath
	}
	if len(dst.Ports) == 0 {
		dst.Ports = src.Ports
	}
	if dst.CredentialEnv == "" {
		dst.CredentialEnv = src.CredentialEnv
	}
	if len(dst.Command) == 0 && len(src.Command) > 0 {
		dst.Command = src.Command
	}
	if dst.Healthcheck == nil {
		dst.Healthcheck = src.Healthcheck
	}
	if dst.Resources.MemoryMB == 0 {
		dst.Resources = src.Resources
	}
	if len(dst.Env) == 0 && len(src.Env) > 0 {
		dst.Env = src.Env
	}
	if dst.Notes == "" {
		dst.Notes = src.Notes
	}
}

func pickService(services map[string]composeService, want string) (string, composeService) {
	if want != "" {
		if s, ok := services[want]; ok {
			return want, s
		}
	}
	for name, s := range services {
		return name, s
	}
	return "app", composeService{}
}

func parseEnv(v any) map[string]string {
	out := map[string]string{}
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			out[k] = stringify(val)
		}
	case map[string]string:
		for k, val := range t {
			out[k] = val
		}
	case []any:
		for _, item := range t {
			s := stringify(item)
			k, val, ok := strings.Cut(s, "=")
			if ok {
				out[k] = val
			}
		}
	}
	return out
}

func composePort(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case string:
		// "host:container" or "container"
		parts := strings.Split(t, ":")
		last := parts[len(parts)-1]
		last = strings.Split(last, "/")[0]
		n, _ := strconv.Atoi(last)
		return n
	case map[string]any:
		if target, ok := t["target"]; ok {
			n, _ := strconv.Atoi(stringify(target))
			return n
		}
	}
	return 0
}

func composeVolumePath(v any) string {
	s := stringify(v)
	if s == "" {
		return ""
	}
	parts := strings.Split(s, ":")
	if len(parts) >= 2 {
		return parts[1]
	}
	if strings.HasPrefix(s, "/") {
		return s
	}
	return ""
}

func composeCommand(v any) []string {
	switch t := v.(type) {
	case string:
		return strings.Fields(t)
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			out = append(out, stringify(x))
		}
		return out
	}
	return nil
}

func healthTest(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{"CMD-SHELL", t}
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			out = append(out, stringify(x))
		}
		if len(out) > 0 && out[0] != "CMD" && out[0] != "CMD-SHELL" && out[0] != "NONE" {
			return append([]string{"CMD"}, out...)
		}
		return out
	}
	return nil
}

func stringify(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case int:
		return strconv.Itoa(t)
	default:
		return strings.TrimSpace(strings.Trim(strings.ReplaceAll(toStr(v), "\n", ""), `"`))
	}
}

func toStr(v any) string {
	b, _ := yaml.Marshal(v)
	return strings.TrimSpace(string(b))
}

func defaultName(want, fallback string) string {
	if strings.TrimSpace(want) != "" {
		return want
	}
	return fallback
}
