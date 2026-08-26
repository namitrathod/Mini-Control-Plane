package agent

import (
	"strings"
	"testing"
)

func TestParseDockerfileRedis(t *testing.T) {
	df := `FROM redis:7-alpine
EXPOSE 6379
VOLUME /data
ENV REDIS_PASSWORD=changeme
`
	spec := ParseDockerfile(df, "cache")
	if spec.Image != "redis:7-alpine" {
		t.Fatalf("image = %q", spec.Image)
	}
	if spec.Name != "cache" {
		t.Fatalf("name = %q", spec.Name)
	}
	if len(spec.Ports) != 1 || spec.Ports[0].ContainerPort != 6379 {
		t.Fatalf("ports = %#v", spec.Ports)
	}
	if spec.VolumePath != "/data" {
		t.Fatalf("volume = %q", spec.VolumePath)
	}
	if spec.CredentialEnv != "REDIS_PASSWORD" {
		t.Fatalf("credential env = %q", spec.CredentialEnv)
	}
	if !strings.Contains(strings.Join(spec.Command, " "), "requirepass") {
		t.Fatalf("expected redis requirepass command, got %v", spec.Command)
	}
}

func TestParseComposePostgres(t *testing.T) {
	yml := `
services:
  db:
    image: postgres:16-alpine
    ports:
      - "5432:5432"
    environment:
      POSTGRES_USER: tenant
      POSTGRES_DB: app
      POSTGRES_PASSWORD: secret
    volumes:
      - pgdata:/var/lib/postgresql/data
`
	spec, err := ParseCompose(yml, "")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Image != "postgres:16-alpine" {
		t.Fatalf("image = %q", spec.Image)
	}
	if spec.VolumePath != "/var/lib/postgresql/data" {
		t.Fatalf("volume = %q", spec.VolumePath)
	}
	if spec.CredentialEnv != "POSTGRES_PASSWORD" {
		t.Fatalf("credential env = %q", spec.CredentialEnv)
	}
}

func TestDetectSource(t *testing.T) {
	if got := DetectSource("FROM alpine:3.20\n"); got != "dockerfile" {
		t.Fatalf("got %s", got)
	}
	if got := DetectSource("services:\n  web:\n    image: nginx\n"); got != "compose" {
		t.Fatalf("got %s", got)
	}
	if got := DetectSource("openapi: 3.0.0\ninfo:\n  title: demo\n"); got != "openapi" {
		t.Fatalf("got %s", got)
	}
}

func TestHeuristicDefaultPort(t *testing.T) {
	spec, _, err := Heuristic("dockerfile", "FROM alpine:3.20\nCMD [\"sleep\",\"infinity\"]\n", "worker")
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Ports) != 1 || spec.Ports[0].ContainerPort != 8080 {
		t.Fatalf("expected default 8080, got %#v", spec.Ports)
	}
}
