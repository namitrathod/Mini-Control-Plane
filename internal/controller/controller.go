package controller

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"mini-control-plane/internal/provisioner"
	"mini-control-plane/internal/store"
	"mini-control-plane/internal/types"
)

// Controller is the reconciliation loop: desired tenant spec vs observed Docker state.
// API handlers only mutate desired state; this loop is what actually converges infrastructure.
type Controller struct {
	store *store.Store
	rt    provisioner.Runtime
	log   *slog.Logger
	every time.Duration
}

func New(st *store.Store, rt provisioner.Runtime, log *slog.Logger, every time.Duration) *Controller {
	if every <= 0 {
		every = 3 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Controller{store: st, rt: rt, log: log, every: every}
}

func (c *Controller) Run(ctx context.Context) {
	t := time.NewTicker(c.every)
	defer t.Stop()
	c.ReconcileAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.ReconcileAll(ctx)
		}
	}
}

func (c *Controller) ReconcileAll(ctx context.Context) {
	for _, t := range c.store.List() {
		if err := c.Reconcile(ctx, t.ID); err != nil {
			c.log.Warn("reconcile failed", "tenant", t.ID, "err", err)
		}
	}
}

func (c *Controller) Reconcile(ctx context.Context, id string) error {
	t, err := c.store.Get(id)
	if err != nil {
		return err
	}

	switch t.Desired {
	case types.PhaseDeleting:
		return c.teardown(ctx, t)
	case types.PhaseStopped:
		return c.stop(ctx, t)
	default:
		return c.convergeRunning(ctx, t)
	}
}

func (c *Controller) teardown(ctx context.Context, t *types.Tenant) error {
	t.Status = types.PhaseDeleting
	t.Message = "tearing down isolated network, containers, and volumes"
	_ = c.store.Update(t)

	if err := c.rt.Teardown(ctx, t); err != nil {
		t.Status = types.PhaseFailed
		t.Message = err.Error()
		t.AppendEvent("error", "teardown failed: "+err.Error())
		_ = c.store.Update(t)
		return err
	}
	return c.store.Delete(t.ID)
}

func (c *Controller) stop(ctx context.Context, t *types.Tenant) error {
	obs, err := c.rt.Observe(ctx, t.ID)
	if err != nil {
		return c.fail(t, err)
	}
	for _, r := range obs.Replicas {
		if r.Status == "running" {
			if err := c.rt.StopReplica(ctx, r); err != nil {
				return c.fail(t, err)
			}
		}
	}
	obs, _ = c.rt.Observe(ctx, t.ID)
	t.Instances = sortReplicas(obs.Replicas)
	t.Status = types.PhaseStopped
	t.Message = "all replicas stopped; volumes retained"
	return c.store.Update(t)
}

func (c *Controller) convergeRunning(ctx context.Context, t *types.Tenant) error {
	if t.Status == types.PhasePending || t.Status == "" {
		t.Status = types.PhaseProvisioning
		t.Message = "provisioning isolated instance"
		t.AppendEvent("provision", "starting dedicated tenancy")
		_ = c.store.Update(t)
	}

	if err := c.rt.EnsureNetwork(ctx, t); err != nil {
		return c.fail(t, fmt.Errorf("network: %w", err))
	}

	obs, err := c.rt.Observe(ctx, t.ID)
	if err != nil {
		return c.fail(t, err)
	}

	have := map[int]types.Replica{}
	for _, r := range obs.Replicas {
		have[r.Index] = r
	}

	desired := t.Replicas
	if desired < 1 {
		desired = 1
	}

	var instances []types.Replica
	var degraded []string

	for i := 0; i < desired; i++ {
		rep, ok := have[i]
		if !ok {
			created, err := c.rt.EnsureReplica(ctx, t, i)
			if err != nil {
				degraded = append(degraded, fmt.Sprintf("r%d: %v", i, err))
				continue
			}
			t.AppendEvent("replica", fmt.Sprintf("started replica %d on %s", i, created.Endpoint))
			instances = append(instances, created)
			continue
		}
		if rep.Status != "running" {
			if err := c.rt.StartReplica(ctx, rep); err != nil {
				degraded = append(degraded, fmt.Sprintf("r%d start: %v", i, err))
			} else {
				rep.Status = "running"
			}
		}
		instances = append(instances, rep)
	}

	for idx, rep := range have {
		if idx >= desired {
			if err := c.rt.RemoveReplica(ctx, rep, true); err != nil {
				degraded = append(degraded, fmt.Sprintf("scale-in r%d: %v", idx, err))
			} else {
				t.AppendEvent("scale", fmt.Sprintf("removed replica %d (volume retained)", idx))
			}
		}
	}

	if fresh, err := c.rt.Observe(ctx, t.ID); err == nil {
		instances = nil
		for _, r := range fresh.Replicas {
			if r.Index < desired {
				instances = append(instances, r)
			}
		}
	}

	t.Instances = sortReplicas(instances)
	healthy := 0
	for i := range t.Instances {
		if t.Instances[i].Status == "running" {
			healthy++
		}
	}

	switch {
	case len(degraded) > 0 && healthy == 0:
		t.Status = types.PhaseFailed
		t.Message = fmt.Sprintf("all replicas failed: %s", degraded[0])
	case len(degraded) > 0 || healthy < desired:
		t.Status = types.PhaseDegraded
		t.Message = fmt.Sprintf("%d/%d replicas healthy", healthy, desired)
		if len(degraded) > 0 {
			t.Message += "; " + degraded[0]
		}
	default:
		t.Status = types.PhaseRunning
		t.Message = fmt.Sprintf("%d dedicated replica(s) running", desired)
	}

	if len(t.Instances) > 0 && t.Credentials != nil && t.Credentials.ConnectionString != "" {
		// Keep the first replica as the advertised endpoint.
		t.Credentials = patchEndpoint(t.Credentials, t.Service, t.Spec, t.Instances[0].Endpoint)
	}

	return c.store.Update(t)
}

func (c *Controller) fail(t *types.Tenant, err error) error {
	t.Status = types.PhaseFailed
	t.Message = err.Error()
	t.AppendEvent("error", err.Error())
	_ = c.store.Update(t)
	return err
}

func sortReplicas(in []types.Replica) []types.Replica {
	out := append([]types.Replica{}, in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

func patchEndpoint(cred *types.Credentials, service string, spec types.ServiceSpec, endpoint string) *types.Credentials {
	if cred == nil {
		return nil
	}
	cp := *cred
	switch service {
	case "redis":
		cp.ConnectionString = fmt.Sprintf("redis://:%s@%s", cred.Password, endpoint)
	case "postgres":
		user := spec.Env["POSTGRES_USER"]
		if user == "" {
			user = cred.Username
		}
		db := spec.Env["POSTGRES_DB"]
		if db == "" {
			db = cred.Database
		}
		cp.ConnectionString = fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", user, cred.Password, endpoint, db)
	default:
		if cp.ConnectionString == "" {
			cp.ConnectionString = endpoint
		}
	}
	return &cp
}
