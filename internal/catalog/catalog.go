package catalog

import "mini-control-plane/internal/types"

// Builtin is the small service catalog the control plane can provision
// without going through the agent. Custom services come from a generated spec.
func Builtin() map[string]types.ServiceSpec {
	return map[string]types.ServiceSpec{
		"redis": {
			Name:  "redis",
			Image: "redis:7-alpine",
			Ports: []types.PortSpec{{ContainerPort: 6379, Protocol: "tcp", Name: "redis"}},
			// Redis persistence directory.
			VolumePath:    "/data",
			CredentialEnv: "REDIS_PASSWORD",
			Command:       []string{"redis-server", "--appendonly", "yes", "--requirepass", "${TENANT_PASSWORD}"},
			Resources:     types.ResourceLimits{MemoryMB: 128, NanoCPUs: 250_000_000},
			Healthcheck: &types.Healthcheck{
				Test:        []string{"CMD", "redis-cli", "ping"},
				IntervalSec: 5,
				TimeoutSec:  3,
				Retries:     5,
			},
			Notes: "Dedicated Redis per tenant. Password is injected via --requirepass; AOF persistence on a private volume.",
		},
		"postgres": {
			Name:          "postgres",
			Image:         "postgres:16-alpine",
			Ports:         []types.PortSpec{{ContainerPort: 5432, Protocol: "tcp", Name: "postgres"}},
			VolumePath:    "/var/lib/postgresql/data",
			CredentialEnv: "POSTGRES_PASSWORD",
			Env: map[string]string{
				"POSTGRES_USER": "tenant",
				"POSTGRES_DB":   "app",
			},
			Resources: types.ResourceLimits{MemoryMB: 256, NanoCPUs: 500_000_000},
			Healthcheck: &types.Healthcheck{
				Test:        []string{"CMD-SHELL", "pg_isready -U tenant -d app"},
				IntervalSec: 5,
				TimeoutSec:  3,
				Retries:     10,
			},
			Notes: "Dedicated Postgres per tenant. Superuser password is generated; data lives on a private volume.",
		},
	}
}

func Lookup(name string) (types.ServiceSpec, bool) {
	spec, ok := Builtin()[name]
	return spec, ok
}

func Names() []string {
	c := Builtin()
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	return out
}
