package controller

import (
	"context"
	"testing"
	"time"

	"mini-control-plane/internal/provisioner"
	"mini-control-plane/internal/store"
	"mini-control-plane/internal/types"
)

type fakeRuntime struct {
	replicas map[int]types.Replica
}

func (f *fakeRuntime) Observe(context.Context, string) (provisioner.Observed, error) {
	var reps []types.Replica
	for _, r := range f.replicas {
		reps = append(reps, r)
	}
	return provisioner.Observed{NetworkID: "net", Replicas: reps}, nil
}

func (f *fakeRuntime) EnsureNetwork(context.Context, *types.Tenant) error { return nil }

func (f *fakeRuntime) EnsureReplica(_ context.Context, tenant *types.Tenant, index int) (types.Replica, error) {
	if f.replicas == nil {
		f.replicas = map[int]types.Replica{}
	}
	r := types.Replica{
		Index:         index,
		ContainerID:   "c" + string(rune('a'+index)),
		ContainerName: "mcp-r" + string(rune('0'+index)),
		HostPort:      20000 + index,
		Status:        "running",
		Healthy:       true,
		Endpoint:      "127.0.0.1:2000" + string(rune('0'+index)),
	}
	f.replicas[index] = r
	return r, nil
}

func (f *fakeRuntime) StartReplica(context.Context, types.Replica) error { return nil }
func (f *fakeRuntime) StopReplica(_ context.Context, replica types.Replica) error {
	if r, ok := f.replicas[replica.Index]; ok {
		r.Status = "exited"
		r.Healthy = false
		f.replicas[replica.Index] = r
	}
	return nil
}
func (f *fakeRuntime) RemoveReplica(_ context.Context, replica types.Replica, _ bool) error {
	delete(f.replicas, replica.Index)
	return nil
}
func (f *fakeRuntime) Teardown(context.Context, *types.Tenant) error {
	f.replicas = map[int]types.Replica{}
	return nil
}
func (f *fakeRuntime) BuildImage(context.Context, string, types.ServiceSpec) (string, error) {
	return "img", nil
}
func (f *fakeRuntime) Ping(context.Context) error { return nil }

func TestReconcileScalesAndStops(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{}
	c := New(st, rt, nil, time.Second)

	tenant := &types.Tenant{
		ID:       "acme-1",
		Name:     "acme",
		Service:  "redis",
		Desired:  types.PhaseRunning,
		Status:   types.PhasePending,
		Replicas: 2,
		Spec:     types.ServiceSpec{Image: "redis:7-alpine"},
	}
	if err := st.Create(tenant); err != nil {
		t.Fatal(err)
	}
	if err := c.Reconcile(context.Background(), tenant.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Get(tenant.ID)
	if got.Status != types.PhaseRunning {
		t.Fatalf("status = %s (%s)", got.Status, got.Message)
	}
	if len(rt.replicas) != 2 {
		t.Fatalf("replicas = %d", len(rt.replicas))
	}

	_, err = st.Mutate(tenant.ID, func(tn *types.Tenant) error {
		tn.Replicas = 1
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Reconcile(context.Background(), tenant.ID); err != nil {
		t.Fatal(err)
	}
	if len(rt.replicas) != 1 {
		t.Fatalf("after scale-in replicas = %d", len(rt.replicas))
	}

	_, err = st.Mutate(tenant.ID, func(tn *types.Tenant) error {
		tn.Desired = types.PhaseStopped
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Reconcile(context.Background(), tenant.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Get(tenant.ID)
	if got.Status != types.PhaseStopped {
		t.Fatalf("expected Stopped, got %s", got.Status)
	}

	_, err = st.Mutate(tenant.ID, func(tn *types.Tenant) error {
		tn.Desired = types.PhaseDeleting
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Reconcile(context.Background(), tenant.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(tenant.ID); err == nil {
		t.Fatal("expected tenant to be deleted")
	}
}
