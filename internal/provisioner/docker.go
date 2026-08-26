package provisioner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	dockertypes "github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"

	"mini-control-plane/internal/types"
)

const (
	labelManaged = "mcp.managed"
	labelTenant  = "mcp.tenant"
	labelReplica = "mcp.replica"
	labelService = "mcp.service"
)

// Runtime is the infrastructure surface the controller talks to.
type Runtime interface {
	Observe(ctx context.Context, tenantID string) (Observed, error)
	EnsureNetwork(ctx context.Context, tenant *types.Tenant) error
	EnsureReplica(ctx context.Context, tenant *types.Tenant, index int) (types.Replica, error)
	StartReplica(ctx context.Context, replica types.Replica) error
	StopReplica(ctx context.Context, replica types.Replica) error
	RemoveReplica(ctx context.Context, replica types.Replica, keepVolume bool) error
	Teardown(ctx context.Context, tenant *types.Tenant) error
	BuildImage(ctx context.Context, tenantID string, spec types.ServiceSpec) (string, error)
	Ping(ctx context.Context) error
}

type Observed struct {
	NetworkID string
	Replicas  []types.Replica
}

type Docker struct {
	cli       *client.Client
	ports     *PortPool
	log       *slog.Logger
	hostIP    string
	advertise string
}

func NewDocker(cli *client.Client, ports *PortPool, log *slog.Logger, hostIP, advertise string) *Docker {
	if hostIP == "" {
		hostIP = "127.0.0.1"
	}
	if advertise == "" {
		advertise = "127.0.0.1"
	}
	return &Docker{cli: cli, ports: ports, log: log, hostIP: hostIP, advertise: advertise}
}

func (d *Docker) Ping(ctx context.Context) error {
	_, err := d.cli.Ping(ctx)
	return err
}

func tenantNetwork(id string) string { return "mcp-" + id }
func replicaName(id string, i int) string {
	return fmt.Sprintf("mcp-%s-r%d", id, i)
}
func volumeName(id string, i int) string {
	return fmt.Sprintf("mcp-%s-r%d-data", id, i)
}

func labelsFor(tenant *types.Tenant, replica int) map[string]string {
	return map[string]string{
		labelManaged: "true",
		labelTenant:  tenant.ID,
		labelService: tenant.Service,
		labelReplica: strconv.Itoa(replica),
	}
}

func (d *Docker) Observe(ctx context.Context, tenantID string) (Observed, error) {
	var out Observed

	nets, err := d.cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(
			filters.Arg("label", labelManaged+"=true"),
			filters.Arg("label", labelTenant+"="+tenantID),
		),
	})
	if err != nil {
		return out, err
	}
	if len(nets) > 0 {
		out.NetworkID = nets[0].ID
	}

	list, err := d.cli.ContainerList(ctx, container.ListOptions{
		All: true,
		Filters: filters.NewArgs(
			filters.Arg("label", labelManaged+"=true"),
			filters.Arg("label", labelTenant+"="+tenantID),
		),
	})
	if err != nil {
		return out, err
	}

	for _, c := range list {
		idx, _ := strconv.Atoi(c.Labels[labelReplica])
		hostPort := publishedPort(c)
		if hostPort == 0 {
			hostPort = d.inspectPublishedPort(ctx, c.ID)
		}
		status := strings.ToLower(c.State)
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		rep := types.Replica{
			Index:         idx,
			ContainerID:   c.ID,
			ContainerName: name,
			HostPort:      hostPort,
			Volume:        volumeName(tenantID, idx),
			Endpoint:      net.JoinHostPort(d.advertise, strconv.Itoa(hostPort)),
			Status:        status,
			Healthy:       status == "running" && tcpAlive(d.hostIP, hostPort),
		}
		out.Replicas = append(out.Replicas, rep)
		if hostPort > 0 {
			d.ports.Reserve(hostPort, tenantID)
		}
	}
	return out, nil
}

func publishedPort(c dockertypes.Container) int {
	for _, p := range c.Ports {
		if p.PublicPort > 0 {
			return int(p.PublicPort)
		}
	}
	return 0
}

func (d *Docker) inspectPublishedPort(ctx context.Context, id string) int {
	ins, err := d.cli.ContainerInspect(ctx, id)
	if err != nil {
		return 0
	}
	if ins.NetworkSettings != nil {
		for _, bindings := range ins.NetworkSettings.Ports {
			for _, b := range bindings {
				if p, err := strconv.Atoi(b.HostPort); err == nil && p > 0 {
					return p
				}
			}
		}
	}
	if ins.HostConfig != nil {
		for _, bindings := range ins.HostConfig.PortBindings {
			for _, b := range bindings {
				if p, err := strconv.Atoi(b.HostPort); err == nil && p > 0 {
					return p
				}
			}
		}
	}
	return 0
}

func tcpAlive(host string, port int) bool {
	if port <= 0 {
		return false
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 800*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (d *Docker) EnsureNetwork(ctx context.Context, tenant *types.Tenant) error {
	name := tenantNetwork(tenant.ID)
	found, err := d.cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(filters.Arg("name", name)),
	})
	if err != nil {
		return err
	}
	for _, n := range found {
		if n.Name == name {
			tenant.Network = name
			return nil
		}
	}
	_, err = d.cli.NetworkCreate(ctx, name, network.CreateOptions{
		Driver: "bridge",
		Labels: map[string]string{
			labelManaged: "true",
			labelTenant:  tenant.ID,
			labelService: tenant.Service,
		},
		Internal: false,
	})
	if err != nil {
		return fmt.Errorf("create network %s: %w", name, err)
	}
	tenant.Network = name
	d.log.Info("created tenant network", "network", name, "tenant", tenant.ID)
	return nil
}

func (d *Docker) EnsureReplica(ctx context.Context, tenant *types.Tenant, index int) (types.Replica, error) {
	name := replicaName(tenant.ID, index)
	existing, err := d.findContainer(ctx, name)
	if err != nil {
		return types.Replica{}, err
	}
	if existing != nil {
		hostPort := publishedPort(*existing)
		rep := types.Replica{
			Index:         index,
			ContainerID:   existing.ID,
			ContainerName: name,
			HostPort:      hostPort,
			Volume:        volumeName(tenant.ID, index),
			Endpoint:      net.JoinHostPort(d.advertise, strconv.Itoa(hostPort)),
			Status:        existing.State,
			Healthy:       existing.State == "running",
		}
		if existing.State != "running" {
			if err := d.cli.ContainerStart(ctx, existing.ID, container.StartOptions{}); err != nil {
				return rep, fmt.Errorf("start existing replica: %w", err)
			}
			rep.Status = "running"
		}
		if hostPort > 0 {
			d.ports.Reserve(hostPort, tenant.ID)
		}
		return rep, nil
	}

	if tenant.Spec.Image == "" && tenant.Spec.Build != nil {
		tag, err := d.BuildImage(ctx, tenant.ID, tenant.Spec)
		if err != nil {
			return types.Replica{}, err
		}
		tenant.Spec.Image = tag
	}
	if tenant.Spec.Image == "" {
		return types.Replica{}, fmt.Errorf("service spec has no image")
	}

	if err := d.pull(ctx, tenant.Spec.Image); err != nil {
		return types.Replica{}, err
	}

	if tenant.Spec.VolumePath != "" {
		if err := d.ensureVolume(ctx, tenant, index); err != nil {
			return types.Replica{}, err
		}
	}

	hostPort, err := d.ports.Allocate(tenant.ID)
	if err != nil {
		return types.Replica{}, err
	}

	rep, err := d.createAndStart(ctx, tenant, index, hostPort)
	if err != nil {
		d.ports.Release(hostPort)
		return types.Replica{}, err
	}
	return rep, nil
}

func (d *Docker) createAndStart(ctx context.Context, tenant *types.Tenant, index, hostPort int) (types.Replica, error) {
	name := replicaName(tenant.ID, index)
	spec := tenant.Spec

	containerPort := 8080
	proto := "tcp"
	if len(spec.Ports) > 0 {
		containerPort = spec.Ports[0].ContainerPort
		if spec.Ports[0].Protocol != "" {
			proto = spec.Ports[0].Protocol
		}
	}
	natPort, err := nat.NewPort(proto, strconv.Itoa(containerPort))
	if err != nil {
		return types.Replica{}, err
	}

	env := flattenEnv(resolveEnv(spec, tenant))
	cmd := resolveCommand(spec, tenant)

	cfg := &container.Config{
		Image: spec.Image,
		Env:   env,
		Cmd:   cmd,
		Labels: labelsFor(tenant, index),
		ExposedPorts: nat.PortSet{
			natPort: struct{}{},
		},
	}
	if spec.Healthcheck != nil && len(spec.Healthcheck.Test) > 0 {
		cfg.Healthcheck = &container.HealthConfig{
			Test:     spec.Healthcheck.Test,
			Interval: time.Duration(nonzero(spec.Healthcheck.IntervalSec, 10)) * time.Second,
			Timeout:  time.Duration(nonzero(spec.Healthcheck.TimeoutSec, 3)) * time.Second,
			Retries:  nonzero(spec.Healthcheck.Retries, 3),
		}
	}

	host := &container.HostConfig{
		PortBindings: nat.PortMap{
			natPort: []nat.PortBinding{{HostIP: "0.0.0.0", HostPort: strconv.Itoa(hostPort)}},
		},
		RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
		NetworkMode:   container.NetworkMode(tenantNetwork(tenant.ID)),
	}
	if spec.VolumePath != "" {
		host.Binds = []string{volumeName(tenant.ID, index) + ":" + spec.VolumePath}
	}
	if spec.Resources.MemoryMB > 0 {
		host.Resources.Memory = int64(spec.Resources.MemoryMB) * 1024 * 1024
	}
	if spec.Resources.NanoCPUs > 0 {
		host.Resources.NanoCPUs = spec.Resources.NanoCPUs
	}

	netCfg := &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			tenantNetwork(tenant.ID): {},
		},
	}

	var resp container.CreateResponse
	err = withRetry(ctx, 3, func() error {
		var e error
		resp, e = d.cli.ContainerCreate(ctx, cfg, host, netCfg, nil, name)
		return e
	})
	if err != nil {
		return types.Replica{}, fmt.Errorf("create container %s: %w", name, err)
	}

	if err := d.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		_ = d.cli.ContainerRemove(ctx, resp.ID, container.RemoveOptions{Force: true})
		return types.Replica{}, fmt.Errorf("start container %s: %w", name, err)
	}

	d.log.Info("started replica", "tenant", tenant.ID, "replica", index, "port", hostPort, "container", resp.ID[:12])
	return types.Replica{
		Index:         index,
		ContainerID:   resp.ID,
		ContainerName: name,
		HostPort:      hostPort,
		Volume:        volumeName(tenant.ID, index),
		Endpoint:      net.JoinHostPort(d.advertise, strconv.Itoa(hostPort)),
		Status:        "running",
		Healthy:       true,
	}, nil
}

func (d *Docker) StartReplica(ctx context.Context, replica types.Replica) error {
	if replica.ContainerID == "" {
		return fmt.Errorf("replica %d has no container", replica.Index)
	}
	return d.cli.ContainerStart(ctx, replica.ContainerID, container.StartOptions{})
}

func (d *Docker) StopReplica(ctx context.Context, replica types.Replica) error {
	if replica.ContainerID == "" {
		return nil
	}
	timeout := 10
	return d.cli.ContainerStop(ctx, replica.ContainerID, container.StopOptions{Timeout: &timeout})
}

func (d *Docker) RemoveReplica(ctx context.Context, replica types.Replica, keepVolume bool) error {
	if replica.ContainerID != "" {
		if err := d.cli.ContainerRemove(ctx, replica.ContainerID, container.RemoveOptions{Force: true}); err != nil && !client.IsErrNotFound(err) {
			return err
		}
	}
	d.ports.Release(replica.HostPort)
	if !keepVolume && replica.Volume != "" {
		_ = d.cli.VolumeRemove(ctx, replica.Volume, true)
	}
	return nil
}

func (d *Docker) Teardown(ctx context.Context, tenant *types.Tenant) error {
	obs, err := d.Observe(ctx, tenant.ID)
	if err != nil {
		return err
	}
	var first error
	for _, r := range obs.Replicas {
		if err := d.RemoveReplica(ctx, r, false); err != nil && first == nil {
			first = err
		}
	}
	netName := tenantNetwork(tenant.ID)
	if err := d.cli.NetworkRemove(ctx, netName); err != nil && first == nil && !isNotFound(err) {
		first = err
	}
	d.ports.ReleaseTenant(tenant.ID)
	d.log.Info("tore down tenant", "tenant", tenant.ID)
	return first
}

func (d *Docker) BuildImage(ctx context.Context, tenantID string, spec types.ServiceSpec) (string, error) {
	if spec.Build == nil || strings.TrimSpace(spec.Build.Dockerfile) == "" {
		return "", fmt.Errorf("no Dockerfile to build")
	}
	tag := fmt.Sprintf("mcp-built/%s:v1", tenantID)
	if len(spec.Build.Tags) > 0 {
		tag = spec.Build.Tags[0]
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte(spec.Build.Dockerfile)
	if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0644, Size: int64(len(body))}); err != nil {
		return "", err
	}
	if _, err := tw.Write(body); err != nil {
		return "", err
	}
	if err := tw.Close(); err != nil {
		return "", err
	}

	opts := dockertypes.ImageBuildOptions{
		Dockerfile: "Dockerfile",
		Tags:       []string{tag},
		Remove:     true,
		BuildArgs:  map[string]*string{},
	}
	for k, v := range spec.Build.Args {
		val := v
		opts.BuildArgs[k] = &val
	}

	resp, err := d.cli.ImageBuild(ctx, &buf, opts)
	if err != nil {
		return "", fmt.Errorf("docker build: %w", err)
	}
	defer resp.Body.Close()
	if err := drainBuild(resp.Body); err != nil {
		return "", err
	}
	d.log.Info("built image", "tag", tag, "tenant", tenantID)
	return tag, nil
}

func drainBuild(r io.Reader) error {
	dec := json.NewDecoder(r)
	for {
		var msg map[string]any
		if err := dec.Decode(&msg); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if errStr, ok := msg["error"].(string); ok && errStr != "" {
			return fmt.Errorf("build: %s", errStr)
		}
	}
}

func (d *Docker) pull(ctx context.Context, ref string) error {
	if !strings.Contains(ref, "/") && !strings.Contains(ref, ":") {
		// still pullable (e.g. redis)
	}
	return withRetry(ctx, 3, func() error {
		rc, err := d.cli.ImagePull(ctx, ref, image.PullOptions{})
		if err != nil {
			return err
		}
		defer rc.Close()
		_, _ = io.Copy(io.Discard, rc)
		return nil
	})
}

func (d *Docker) ensureVolume(ctx context.Context, tenant *types.Tenant, index int) error {
	name := volumeName(tenant.ID, index)
	_, err := d.cli.VolumeInspect(ctx, name)
	if err == nil {
		return nil
	}
	_, err = d.cli.VolumeCreate(ctx, volume.CreateOptions{
		Name: name,
		Labels: map[string]string{
			labelManaged: "true",
			labelTenant:  tenant.ID,
			labelReplica: strconv.Itoa(index),
		},
	})
	return err
}

func (d *Docker) findContainer(ctx context.Context, name string) (*dockertypes.Container, error) {
	list, err := d.cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("name", name)),
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		for _, n := range list[i].Names {
			if strings.TrimPrefix(n, "/") == name {
				return &list[i], nil
			}
		}
	}
	return nil, nil
}

func flattenEnv(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func resolveEnv(spec types.ServiceSpec, tenant *types.Tenant) map[string]string {
	env := map[string]string{}
	for k, v := range spec.Env {
		env[k] = expand(v, tenant)
	}
	if tenant.Credentials != nil && spec.CredentialEnv != "" {
		env[spec.CredentialEnv] = tenant.Credentials.Password
	}
	env["MCP_TENANT_ID"] = tenant.ID
	env["MCP_TENANT_NAME"] = tenant.Name
	return env
}

func resolveCommand(spec types.ServiceSpec, tenant *types.Tenant) []string {
	if len(spec.Command) == 0 {
		return nil
	}
	out := make([]string, len(spec.Command))
	for i, c := range spec.Command {
		out[i] = expand(c, tenant)
	}
	if len(spec.Args) > 0 {
		for _, a := range spec.Args {
			out = append(out, expand(a, tenant))
		}
	}
	return out
}

func expand(s string, tenant *types.Tenant) string {
	pw := ""
	if tenant.Credentials != nil {
		pw = tenant.Credentials.Password
	}
	s = strings.ReplaceAll(s, "${TENANT_PASSWORD}", pw)
	s = strings.ReplaceAll(s, "${TENANT_ID}", tenant.ID)
	s = strings.ReplaceAll(s, "${TENANT_NAME}", tenant.Name)
	return s
}

func nonzero(v, fallback int) int {
	if v == 0 {
		return fallback
	}
	return v
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	return client.IsErrNotFound(err) || strings.Contains(strings.ToLower(err.Error()), "not found")
}
