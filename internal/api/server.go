package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"mini-control-plane/internal/agent"
	"mini-control-plane/internal/catalog"
	"mini-control-plane/internal/config"
	"mini-control-plane/internal/controller"
	"mini-control-plane/internal/store"
	"mini-control-plane/internal/types"
)

type Server struct {
	cfg    config.Config
	store  *store.Store
	ctrl   *controller.Controller
	agent  *agent.Agent
	log    *slog.Logger
	web    fs.FS
	ready  func(context.Context) error
}

func New(cfg config.Config, st *store.Store, ctrl *controller.Controller, ag *agent.Agent, log *slog.Logger, web fs.FS, ready func(context.Context) error) http.Handler {
	s := &Server{cfg: cfg, store: st, ctrl: ctrl, agent: ag, log: log, web: web, ready: ready}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("GET /ready", s.readiness)
	mux.HandleFunc("GET /v1/catalog", s.listCatalog)
	mux.HandleFunc("POST /v1/tenants", s.createTenant)
	mux.HandleFunc("GET /v1/tenants", s.listTenants)
	mux.HandleFunc("GET /v1/tenants/{id}", s.getTenant)
	mux.HandleFunc("POST /v1/tenants/{id}/start", s.startTenant)
	mux.HandleFunc("POST /v1/tenants/{id}/stop", s.stopTenant)
	mux.HandleFunc("POST /v1/tenants/{id}/scale", s.scaleTenant)
	mux.HandleFunc("DELETE /v1/tenants/{id}", s.deleteTenant)
	mux.HandleFunc("POST /v1/agent/generate", s.generate)

	if web != nil {
		fileServer := http.FileServer(http.FS(web))
		mux.Handle("GET /ui/", http.StripPrefix("/ui/", fileServer))
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, "/ui/", http.StatusFound)
		})
	}

	return withCORS(withLog(log, mux))
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	if s.ready != nil {
		if err := s.ready(r.Context()); err != nil {
			writeErr(w, http.StatusServiceUnavailable, "not_ready", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) listCatalog(w http.ResponseWriter, _ *http.Request) {
	items := catalog.Builtin()
	type entry struct {
		Name string            `json:"name"`
		Spec types.ServiceSpec `json:"spec"`
	}
	out := make([]entry, 0, len(items))
	for name, spec := range items {
		out = append(out, entry{Name: name, Spec: spec})
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": out})
}

func (s *Server) generate(w http.ResponseWriter, r *http.Request) {
	var req types.GenerateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	resp, err := s.agent.Generate(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "generate_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	writeJSON(w, code, types.ErrorBody{Error: types.APIError{Code: kind, Message: msg}})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, code: 200}
		next.ServeHTTP(rw, r)
		log.Info("http", "method", r.Method, "path", r.URL.Path, "status", rw.code, "dur_ms", time.Since(start).Milliseconds())
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func parseReplicas(v int, max int) (int, error) {
	if v == 0 {
		return 1, nil
	}
	if v < 1 || v > max {
		return 0, errors.New("replicas out of range")
	}
	return v, nil
}

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else if r == ' ' || r == '_' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "tenant"
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}
