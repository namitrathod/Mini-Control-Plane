# Mini Control Plane

**SaaS-ify a containerized service in minutes.**

A small-scale exploration of the **control-plane-as-a-service** pattern, inspired by what [Omnistrate](https://omnistrate.com) does at production scale. This is a learning / interview-demo replica of that idea — not a substitute for a production control plane.

Point it at Redis, Postgres, or any Dockerized service. The control plane provisions an **isolated dedicated tenant instance**, keeps it running, scales replica count, and tears it down — driven through a simple API (and a thin agent that can turn a Dockerfile or compose file into the tenant spec).

## Why this exists

Most “platform” demos are generic microservices. This one is the actual abstraction a SaaS infrastructure company sells:

1. **You bring a service** (a Dockerfile, an image, a compose file).
2. **The control plane wraps it** with tenant lifecycle: create, start, stop, scale, delete.
3. **Each tenant is isolated** — its own Docker network, volumes, host ports, and generated credentials.
4. **An agentic layer** generates the provisioning spec from the service definition, instead of hand-writing YAML for every workload.

If you already know Kubernetes: this is a baby Deployment+Service controller, except the unit of tenancy is “a customer’s dedicated instance of *your* software,” not “a pod in a cluster you already operate.”

## Architecture

```
   curl / UI / agent
           |
           v
     HTTP API  ---------------- desired state --------------->  Store (data/tenants.json)
     (POST /tenants, start,                                          ^
      stop, scale, delete)                                           |
           |                                                         |
           +------->  Controller (reconcile loop)  ------------------+
                           |
                           v
                    Docker runtime
         per tenant: bridge network + N containers + N volumes
```

API handlers **only mutate desired state**. A reconciler observes Docker (labels `mcp.managed=true`) and converges:

| Desired | Controller does |
|---|---|
| `Running` | Ensure network, bring replica count to N, restart anything that died |
| `Stopped` | Stop containers, **keep volumes** |
| `Deleting` | Remove containers, volumes, network, then drop the store record |

If a replica container exits, the next tick starts it again. Partial failures mark the tenant `Degraded` instead of pretending everything is fine.

## Tenant isolation model

This implements **dedicated tenancy**, not shared-process multi-tenancy (one Redis with N logical DBs). Each tenant gets:

| Resource | Pattern |
|---|---|
| Docker network | `mcp-{tenantID}` (bridge; tenants cannot talk to each other) |
| Replica container | `mcp-{tenantID}-r{n}` |
| Volume | `mcp-{tenantID}-r{n}-data` |
| Host port | allocated from `20000–29999` |
| Secret | generated password (`--requirepass` for Redis, `POSTGRES_PASSWORD` for Postgres) |
| Labels | `mcp.managed`, `mcp.tenant`, `mcp.replica`, `mcp.service` |

Scale-out creates additional **independent replicas** of the same tenant (separate ports/volumes on the same tenant network). This is “more dedicated instances,” not Redis Cluster / Postgres HA — those are out of scope on purpose.

## Quick start

Requirements: **Docker** (Desktop is fine on Windows). **Go 1.25+** is optional if you run via Compose.

```bash
git clone <this-repo>
cd mini-control-plane

# option A — local Go 1.25+
go run ./cmd/mcp

# option B — no local Go toolchain
docker compose up --build
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080) for the dashboard, or:

```bash
# provision a dedicated Redis tenant
curl -sS -X POST http://127.0.0.1:8080/v1/tenants \
  -H 'Content-Type: application/json' \
  -d '{"name":"acme","service":"redis"}'

# Windows PowerShell
.\examples\demo.ps1
```

The create call waits (up to 90s) for the first reconcile so image pulls do not return an empty tenant. Pass `"wait": false` for async.

## API

| Method | Path | What it does |
|---|---|---|
| `GET` | `/health` | process liveness |
| `GET` | `/ready` | Docker daemon ping |
| `GET` | `/v1/catalog` | builtin Redis / Postgres specs |
| `POST` | `/v1/tenants` | provision (`name`, `service`, optional `spec`, `replicas`) |
| `GET` | `/v1/tenants` | list |
| `GET` | `/v1/tenants/{id}` | status, endpoints, credentials, events |
| `POST` | `/v1/tenants/{id}/start` | desired = Running |
| `POST` | `/v1/tenants/{id}/stop` | desired = Stopped (volumes kept) |
| `POST` | `/v1/tenants/{id}/scale` | `{"replicas": 2}` |
| `DELETE` | `/v1/tenants/{id}` | teardown everything |
| `POST` | `/v1/agent/generate` | Dockerfile / compose / OpenAPI → `ServiceSpec` |

Full contract: [`openapi.yaml`](openapi.yaml).

### Agent

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/agent/generate \
  -H 'Content-Type: application/json' \
  -d "{\"source\":\"dockerfile\",\"content\":$(cat examples/redis/Dockerfile | python -c 'import json,sys; print(json.dumps(sys.stdin.read()))')}"
```

- **Heuristic parser** always works (FROM / EXPOSE / ENV / VOLUME, compose `services`, a coarse OpenAPI port guess). Known images (`redis`, `postgres`) are enriched from the catalog (password injection, data directory, healthcheck).
- **LLM path** is used when `MCP_LLM_API_KEY` or `OPENAI_API_KEY` is set. Compatible with any OpenAI-style `/v1/chat/completions` endpoint (`MCP_LLM_BASE_URL`, `MCP_LLM_MODEL`). If the model call fails, it falls back to the heuristic — the control plane still provisions.

POST the generated `spec` to `/v1/tenants` with `"service":"custom"`. If the spec has a `build.dockerfile` and no image, the provisioner builds `mcp-built/{tenantID}:v1` first.

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `MCP_LISTEN` | `:8080` | HTTP bind |
| `MCP_DATA_DIR` | `./data` | tenant JSON + restart recovery |
| `MCP_PORT_START` / `MCP_PORT_END` | `20000` / `29999` | published host ports |
| `MCP_MAX_TENANTS` | `50` | admission quota |
| `MCP_MAX_REPLICAS` | `5` | per-tenant replica cap |
| `MCP_RECONCILE_EVERY` | `3s` | control loop period |
| `MCP_PROVISION_WAIT` | `90s` | max wait on create |
| `MCP_LLM_API_KEY` | empty | enable LLM agent |
| `MCP_LLM_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible base |
| `MCP_LLM_MODEL` | `gpt-4o-mini` | model id |
| `MCP_HOST_IP` | `127.0.0.1` | address the control plane uses for replica health probes (use `host.docker.internal` if the control plane itself runs in Docker) |
| `MCP_ADVERTISE_HOST` | `127.0.0.1` | host shown in connection strings |

Docker connection uses the standard SDK (`DOCKER_HOST`, npipe on Windows, unix socket on Linux).

## Failure handling

- Docker mutating calls retry with exponential backoff (3 attempts).
- If replica 0 comes up and replica 1 fails, status is `Degraded` with a concrete message — not a silent partial success.
- Stop retains volumes so a later start is not an empty database.
- Delete is the only path that removes volumes and the tenant network.
- Desired state is persisted; if the control plane process restarts, the loop resumes from `data/tenants.json` and re-reserves published ports.

## What this is not

Honest positioning, because overclaiming is worse than a small demo:

- Not multi-cluster, not Kubernetes, not BYOC.
- Not a mesh, not an autoscaler based on CPU (scale is an explicit replica count).
- No authn/z on the API, no TLS, no secret store (passwords live in the tenant record so the demo can print a connection string).
- Redis/Postgres “scale” is N isolated instances, not a clustered datastore.
- The agent is a spec generator, not an autonomous operator that debugs production incidents.

Those are exactly the gaps a production control plane (Omnistrate and peers) has to close: identity, multi-cloud placement, upgrades, backup/restore, networking policy, metering.

## Project layout

```
cmd/mcp/                 entrypoint
internal/api/            HTTP surface
internal/controller/     desired → observed reconcile
internal/provisioner/    Docker isolation + port pool + retries
internal/agent/          Dockerfile/compose parser + optional LLM
internal/catalog/        builtin Redis / Postgres specs
internal/store/          JSON file desired-state store
web/static/              dashboard
examples/                sample Dockerfile, compose, demo scripts
```

## Develop

```bash
go test ./...
go run ./cmd/mcp
```

```bash
make test
make run
```

## License

MIT
