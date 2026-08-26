package main

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/docker/docker/client"

	"mini-control-plane/internal/agent"
	"mini-control-plane/internal/api"
	"mini-control-plane/internal/config"
	"mini-control-plane/internal/controller"
	"mini-control-plane/internal/provisioner"
	"mini-control-plane/internal/store"
	"mini-control-plane/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Error("invalid config", "err", err)
		os.Exit(1)
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		log.Error("open store", "err", err)
		os.Exit(1)
	}

	opts := []client.Opt{client.FromEnv, client.WithAPIVersionNegotiation()}
	cli, err := client.NewClientWithOpts(opts...)
	if err != nil {
		log.Error("docker client", "err", err)
		os.Exit(1)
	}
	defer cli.Close()

	ports := provisioner.NewPortPool(cfg.PortRangeStart, cfg.PortRangeEnd)
	for _, t := range st.List() {
		for _, r := range t.Instances {
			ports.Reserve(r.HostPort, t.ID)
		}
	}

	rt := provisioner.NewDocker(cli, ports, log, cfg.HostIP, cfg.AdvertiseHost)
	ctrl := controller.New(st, rt, log, cfg.ReconcileEvery)
	ag := agent.New(cfg, log)

	var webFS fs.FS
	if sub, err := fs.Sub(web.FS, "static"); err == nil {
		webFS = sub
	}

	handler := api.New(cfg, st, ctrl, ag, log, webFS, func(ctx context.Context) error {
		return rt.Ping(ctx)
	})

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go ctrl.Run(ctx)

	go func() {
		log.Info("mini control plane listening",
			"addr", cfg.ListenAddr,
			"data_dir", cfg.DataDir,
			"llm", cfg.LLMAPIKey != "",
		)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Error("http server", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	log.Info("shutdown complete")
}
