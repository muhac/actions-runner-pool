// Package main is the entrypoint for the GitHub Actions runner autoscaler.
// It initializes configuration, storage, GitHub client, scheduler, reconciler,
// and HTTP API server, then runs them concurrently with graceful shutdown support.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/httpapi"
	"github.com/muhac/actions-runner-pool/internal/reconciler"
	"github.com/muhac/actions-runner-pool/internal/runner"
	"github.com/muhac/actions-runner-pool/internal/scheduler"
	"github.com/muhac/actions-runner-pool/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	logAdminAccess(log, cfg)

	st, err := store.OpenSQLite(cfg.StoreDSN)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Error("failed to close store", "err", err)
		}
	}()

	if cfg.InstanceID == "" {
		id, err := st.GetOrCreateInstanceID(context.Background())
		if err != nil {
			return err
		}
		cfg.InstanceID = id
	}
	setupStateKey, err := st.GetOrCreateSetupStateKey(context.Background())
	if err != nil {
		return err
	}
	cfg.SetupStateKey = setupStateKey
	// Effective prefix scopes both scheduler-minted container names and
	// reconciler sweeps. Two gharps sharing a docker daemon each pick a
	// distinct instance id from their own store, so neither's sweep
	// matches the other's containers — even when both use the default
	// RUNNER_NAME_PREFIX.
	cfg.ContainerNamePrefix = cfg.RunnerNamePrefix + cfg.InstanceID + "-"
	log.Info("instance id resolved",
		"instance_id", cfg.InstanceID,
		"container_name_prefix", cfg.ContainerNamePrefix)

	setupTokenFromEnv := cfg.SetupToken != ""
	if !setupTokenFromEnv {
		setupToken, err := newSetupToken()
		if err != nil {
			return err
		}
		cfg.SetupToken = setupToken
	}

	if existing, err := st.GetAppConfig(context.Background()); err != nil {
		log.Warn("could not load app_config for BASE_URL drift check", "err", err)
	} else {
		if warn, msg := checkBaseURLDrift(existing, cfg.BaseURL); warn {
			log.Warn("BASE_URL drift detected", "details", msg)
		}
		if msg, link := setupNotice(existing, cfg.BaseURL, cfg.SetupToken, setupTokenFromEnv); link != "" {
			announceSetup(os.Stderr, msg, link)
		}
	}

	gh := github.NewClient(cfg)
	rn := runner.NewLauncher(cfg)
	sch := scheduler.New(cfg, st, gh, rn, log)

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	drainCtx, drainCancel := context.WithCancel(context.Background())
	defer drainCancel()

	var schedulerWG sync.WaitGroup
	schedulerWG.Add(1)
	go func() {
		defer schedulerWG.Done()
		if err := sch.RunWithDrain(signalCtx, drainCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("scheduler stopped", "err", err)
		}
	}()

	go func() {
		<-signalCtx.Done()
		log.Info("shutdown signal received; draining scheduler", "timeout", cfg.ShutdownDrainTimeout)
		timer := time.NewTimer(cfg.ShutdownDrainTimeout)
		defer timer.Stop()
		select {
		case <-timer.C:
			drainCancel()
		case <-drainCtx.Done():
		}
	}()

	rec := reconciler.New(st, reconciler.NewExecDocker(), gh, log, cfg.RunnerMaxLifetime, cfg.ContainerNamePrefix, cfg.RunnerNamePrefix, cfg.RunnerWorkdirRoot, cfg.MaintenanceCommand, cfg.MaintenanceInterval)
	go func() {
		if err := rec.Run(signalCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("reconciler stopped", "err", err)
		}
	}()

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           httpapi.NewRouter(cfg, st, gh, sch, log),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-signalCtx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownDrainTimeout)
		defer shutdownCancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Info("gharp listening", "addr", srv.Addr, "base_url", cfg.BaseURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if signalCtx.Err() != nil {
		// Bound the final wait: drainCancel above already signalled the
		// scheduler, but if a dispatch goroutine is wedged on a syscall
		// or unbounded I/O that doesn't observe ctx, we don't want main
		// to hang forever. Give it the same drain budget then give up.
		done := make(chan struct{})
		go func() {
			schedulerWG.Wait()
			close(done)
		}()
		select {
		case <-done:
			log.Info("scheduler drain completed")
		case <-time.After(cfg.ShutdownDrainTimeout):
			log.Warn("scheduler drain timed out; exiting with goroutines still running", "timeout", cfg.ShutdownDrainTimeout)
		}
	}
	return nil
}
