package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"mini-control-plane/internal/catalog"
	"mini-control-plane/internal/secrets"
	"mini-control-plane/internal/store"
	"mini-control-plane/internal/types"
)

func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) {
	var req types.CreateTenantRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	if s.store.Count() >= s.cfg.MaxTenants {
		writeErr(w, http.StatusConflict, "quota", fmt.Sprintf("max tenants (%d) reached", s.cfg.MaxTenants))
		return
	}
	replicas, err := parseReplicas(req.Replicas, s.cfg.MaxReplicas)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("replicas must be 1..%d", s.cfg.MaxReplicas))
		return
	}

	service := req.Service
	if service == "" {
		if req.Spec != nil && req.Spec.Name != "" {
			service = req.Spec.Name
		} else {
			service = "custom"
		}
	}

	var spec types.ServiceSpec
	if req.Spec != nil {
		spec = *req.Spec
	} else {
		known, ok := catalog.Lookup(service)
		if !ok {
			writeErr(w, http.StatusBadRequest, "unknown_service", "unknown service '"+service+"'; pass spec or use /v1/agent/generate")
			return
		}
		spec = known
	}
	if spec.Name == "" {
		spec.Name = service
	}

	id := slug(req.Name) + "-" + uuid.NewString()[:8]
	password, err := secrets.RandomPassword()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "could not generate tenant secret")
		return
	}

	t := &types.Tenant{
		ID:        id,
		Name:      req.Name,
		Service:   service,
		Desired:   types.PhaseRunning,
		Status:    types.PhasePending,
		Replicas:  replicas,
		Isolation: types.IsolationDedicated,
		Network:   "mcp-" + id,
		Spec:      spec,
		Credentials: secrets.ForService(service, spec, password, "pending"),
	}
	t.AppendEvent("create", "tenant accepted; waiting for reconciler")

	if err := s.store.Create(t); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}

	wait := true
	if req.Wait != nil {
		wait = *req.Wait
	}
	if wait {
		ctx, cancel := context.WithTimeout(r.Context(), s.cfg.ProvisionWait)
		defer cancel()
		_ = s.ctrl.Reconcile(ctx, id)
		if latest, err := s.store.Get(id); err == nil {
			t = latest
		}
	}

	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) listTenants(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tenants": s.store.List()})
}

func (s *Server) getTenant(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) startTenant(w http.ResponseWriter, r *http.Request) {
	s.setDesired(w, r, types.PhaseRunning, "start requested")
}

func (s *Server) stopTenant(w http.ResponseWriter, r *http.Request) {
	s.setDesired(w, r, types.PhaseStopped, "stop requested")
}

func (s *Server) deleteTenant(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.store.Mutate(id, func(t *types.Tenant) error {
		t.Desired = types.PhaseDeleting
		t.Status = types.PhaseDeleting
		t.AppendEvent("delete", "teardown requested")
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	_ = s.ctrl.Reconcile(ctx, id)

	if _, err := s.store.Get(id); errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"deleted": id, "status": "gone"})
		return
	}
	writeJSON(w, http.StatusAccepted, t)
}

func (s *Server) scaleTenant(w http.ResponseWriter, r *http.Request) {
	var req types.ScaleRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	n, err := parseReplicas(req.Replicas, s.cfg.MaxReplicas)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("replicas must be 1..%d", s.cfg.MaxReplicas))
		return
	}
	id := r.PathValue("id")
	t, err := s.store.Mutate(id, func(t *types.Tenant) error {
		if t.Desired == types.PhaseDeleting {
			return fmt.Errorf("tenant is deleting")
		}
		t.Replicas = n
		t.Desired = types.PhaseRunning
		t.AppendEvent("scale", fmt.Sprintf("desired replicas set to %d", n))
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	_ = s.ctrl.Reconcile(r.Context(), id)
	if latest, err := s.store.Get(id); err == nil {
		t = latest
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) setDesired(w http.ResponseWriter, r *http.Request, desired types.Phase, event string) {
	id := r.PathValue("id")
	t, err := s.store.Mutate(id, func(t *types.Tenant) error {
		if t.Desired == types.PhaseDeleting {
			return fmt.Errorf("tenant is deleting")
		}
		t.Desired = desired
		t.AppendEvent(string(desired), event)
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	_ = s.ctrl.Reconcile(r.Context(), id)
	if latest, err := s.store.Get(id); err == nil {
		t = latest
	}
	writeJSON(w, http.StatusOK, t)
}
