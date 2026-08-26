package types

import "time"

// Phase is the desired (or observed) lifecycle of a tenant.
// The controller continuously drives observed state toward Desired.
type Phase string

const (
	PhasePending     Phase = "Pending"
	PhaseProvisioning Phase = "Provisioning"
	PhaseRunning     Phase = "Running"
	PhaseDegraded    Phase = "Degraded"
	PhaseStopped     Phase = "Stopped"
	PhaseFailed      Phase = "Failed"
	PhaseDeleting    Phase = "Deleting"
)

// IsolationModel is how a tenant is carved out of the shared host.
// Mini Control Plane implements dedicated tenancy: one Docker network,
// N replica containers, N volumes, and a unique host port per replica.
type IsolationModel string

const (
	IsolationDedicated IsolationModel = "dedicated"
)

// ResourceLimits are soft Docker resource constraints applied per replica.
type ResourceLimits struct {
	MemoryMB int   `json:"memory_mb"`
	NanoCPUs int64 `json:"nano_cpus"` // 1e9 = 1 CPU
}

// PortSpec describes a container port that should be published.
type PortSpec struct {
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"` // tcp (default) or udp
	Name          string `json:"name,omitempty"`
}

// Healthcheck is a Docker HEALTHCHECK, optional.
type Healthcheck struct {
	Test        []string `json:"test,omitempty"`
	IntervalSec int      `json:"interval_sec,omitempty"`
	TimeoutSec  int      `json:"timeout_sec,omitempty"`
	Retries     int      `json:"retries,omitempty"`
}

// BuildSpec lets the control plane build an image from an inline Dockerfile
// before provisioning replicas. Used by the agentic path.
type BuildSpec struct {
	Dockerfile string            `json:"dockerfile,omitempty"`
	Tags       []string          `json:"tags,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
}

// ServiceSpec is the declarative "what to run for each tenant replica".
// This is the artifact the agent generates from a Dockerfile / compose file.
type ServiceSpec struct {
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	Command     []string          `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Ports       []PortSpec        `json:"ports"`
	VolumePath  string            `json:"volume_path,omitempty"`
	Healthcheck *Healthcheck      `json:"healthcheck,omitempty"`
	Resources   ResourceLimits    `json:"resources"`
	Build       *BuildSpec        `json:"build,omitempty"`
	// CredentialEnv is the env key that should receive a generated per-tenant secret.
	CredentialEnv string `json:"credential_env,omitempty"`
	// Notes are human-readable hints from the agent (not used at runtime).
	Notes string `json:"notes,omitempty"`
}

// Credentials are generated at provision time and returned once to the caller.
type Credentials struct {
	Username         string `json:"username,omitempty"`
	Password         string `json:"password,omitempty"`
	Database         string `json:"database,omitempty"`
	ConnectionString string `json:"connection_string,omitempty"`
}

// Replica is one running (or desired) instance of the tenant's service.
type Replica struct {
	Index         int    `json:"index"`
	ContainerID   string `json:"container_id,omitempty"`
	ContainerName string `json:"container_name"`
	HostPort      int    `json:"host_port"`
	Volume        string `json:"volume"`
	Endpoint      string `json:"endpoint"`
	Status        string `json:"status"`
	Healthy       bool   `json:"healthy"`
	Message       string `json:"message,omitempty"`
}

// Event is an append-only audit record for a tenant.
type Event struct {
	At      time.Time `json:"at"`
	Type    string    `json:"type"`
	Message string    `json:"message"`
}

// Tenant is the control-plane object: desired spec + observed status.
type Tenant struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Service     string         `json:"service"`
	Desired     Phase          `json:"desired"`
	Status      Phase          `json:"status"`
	Replicas    int            `json:"replicas"`
	Isolation   IsolationModel `json:"isolation"`
	Network     string         `json:"network"`
	Spec        ServiceSpec    `json:"spec"`
	Instances   []Replica      `json:"instances"`
	Credentials *Credentials   `json:"credentials,omitempty"`
	Message     string         `json:"message,omitempty"`
	Events      []Event        `json:"events,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

func (t *Tenant) AppendEvent(kind, message string) {
	t.Events = append(t.Events, Event{At: time.Now().UTC(), Type: kind, Message: message})
	const max = 50
	if len(t.Events) > max {
		t.Events = t.Events[len(t.Events)-max:]
	}
}

// CreateTenantRequest is the body of POST /v1/tenants.
type CreateTenantRequest struct {
	Name     string       `json:"name"`
	Service  string       `json:"service"` // redis | postgres | custom
	Replicas int          `json:"replicas,omitempty"`
	Spec     *ServiceSpec `json:"spec,omitempty"`
	Wait     *bool        `json:"wait,omitempty"`
}

// ScaleRequest is the body of POST /v1/tenants/{id}/scale.
type ScaleRequest struct {
	Replicas int `json:"replicas"`
}

// GenerateRequest is the body of POST /v1/agent/generate.
type GenerateRequest struct {
	Source      string `json:"source"` // dockerfile | compose | openapi | auto
	Content     string `json:"content"`
	ServiceName string `json:"service_name,omitempty"`
}

// GenerateResponse is the agent output: a ready-to-provision ServiceSpec.
type GenerateResponse struct {
	Spec        ServiceSpec `json:"spec"`
	GeneratedBy string      `json:"generated_by"` // llm | heuristic
	Rationale   string      `json:"rationale"`
}

// APIError is the JSON error envelope.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ErrorBody struct {
	Error APIError `json:"error"`
}
