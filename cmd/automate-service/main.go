// Command automate-service runs AutomationType rules (Spec 7.2's Automate): polls edits.outbox
// for event triggers, and a cron-driven scheduler for schedule triggers. Both invoke their
// target action as a SERVICE actor through the same action.Engine action-service uses, minus the
// Temporal dispatcher — a WRITEBACK action type run from an automation gets 501
// FUNCTION_RUNTIME_UNAVAILABLE-style "not configured" behaviour (recorded as a FAILED run, not a
// crash); give automations only rule/function-backed, non-writeback actions to invoke.
//
// There is no HTTP business API; /healthz and /metrics come from the shared metrics server
// (ONTO_METRICS_ADDR), same as the indexer and fga-sync.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/action/functions"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
)

const service = "automate-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	if err := run(); err != nil {
		slog.Error(service, "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdown, err := obs.Setup(ctx, service)
	if err != nil {
		return err
	}
	defer obs.Flush(shutdown)
	obs.StartMetricsServer(ctx)

	dsn := mustEnv("ONTO_DB_DSN")
	pool, err := obs.NewPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()

	loader := omsclient.NewHTTPLoader(envOr("ONTO_OMS_URL", "http://localhost:8080"), envOr("ONTO_ONTOLOGY", "mro"))
	loader.Token = os.Getenv("ONTO_OMS_TOKEN")
	loader.Actor = envOr("ONTO_OMS_ACTOR", "automate-service")
	cache := omsclient.New(loader, 2)

	store := objstore.New(pool)
	committer := action.NewPGCommitter(pool, store)
	registry := action.NewFunctionRegistry()
	functions.Register(registry)
	engine := &action.Engine{Ontologies: cache, Objects: store, Authz: mustAuthorizer(), Committer: committer, Functions: registry}

	as := &automate.Store{Pool: pool}
	poller := &automate.Poller{Store: as, Objects: store, Ontologies: cache, Applier: engine, Interval: envDuration("ONTO_AUTOMATE_POLL_INTERVAL", 2*time.Second)}
	sched := &automate.Scheduler{Store: as, Ontologies: cache, Applier: engine, Tick: envDuration("ONTO_AUTOMATE_SCHEDULE_TICK", time.Minute)}

	slog.Info("automate-service started", "ontology", loader.Ontology)
	go poller.Run(ctx)
	sched.Run(ctx) // blocks until ctx is cancelled
	return nil
}

func mustAuthorizer() authz.Authorizer {
	switch {
	case os.Getenv("ONTO_FGA_URL") != "":
		return authz.NewOpenFGA(os.Getenv("ONTO_FGA_URL"), mustEnv("ONTO_FGA_STORE_ID"), os.Getenv("ONTO_FGA_MODEL_ID"))
	case os.Getenv("ONTO_AUTHZ_ALLOW_ALL") == "true":
		slog.Warn("authorization disabled (ONTO_AUTHZ_ALLOW_ALL=true); development only")
		return authz.AllowAll{}
	}
	slog.Error("set ONTO_FGA_URL (or ONTO_AUTHZ_ALLOW_ALL=true for local dev)")
	os.Exit(1)
	return nil
}

func envDuration(k string, d time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if p, err := time.ParseDuration(v); err == nil {
			return p
		}
	}
	return d
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		slog.Error("missing required environment variable", "name", k)
		os.Exit(1)
	}
	return v
}
