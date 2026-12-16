// Command automate-service runs AutomationType rules (Spec 7.2's Automate): polls edits.outbox
// for event triggers, and a cron-driven scheduler for schedule triggers. Both invoke their
// target action as a SERVICE actor through the same action.Engine action-service uses.
//
// Write-back actions: when ONTO_TEMPORAL_HOSTPORT is set, the engine dispatches them to Temporal
// on the same task queue action-service uses. This process registers no worker: the workflows
// run on action-service's worker (--role=worker or --role=all), which must be running. The engine
// waits up to ONTO_AUTOMATE_SYNC_WAIT (default 5s) for the outcome; a write-back still in flight
// after that is recorded as a PENDING run, whose final status is in edits.action_run. Without
// ONTO_TEMPORAL_HOSTPORT, write-back actions fail (recorded as FAILED runs, not a crash).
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
	"strconv"
	"syscall"
	"time"

	"go.temporal.io/sdk/client"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/action/functions"
	"github.com/acme/ontology/internal/action/workflow"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/obs/obstemporal"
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
	if hostport := os.Getenv("ONTO_TEMPORAL_HOSTPORT"); hostport != "" {
		interceptors, err := obstemporal.ClientInterceptors()
		if err != nil {
			return err
		}
		tc, err := client.Dial(client.Options{
			HostPort:     hostport,
			Namespace:    envOr("ONTO_TEMPORAL_NAMESPACE", "default"),
			Interceptors: interceptors,
		})
		if err != nil {
			return err
		}
		defer tc.Close()
		engine.Dispatcher = &workflow.Dispatcher{Client: tc}
		engine.SyncWait = envDuration("ONTO_AUTOMATE_SYNC_WAIT", 5*time.Second)
		slog.Info("write-back actions enabled; their workflows run on action-service's worker",
			"temporal", hostport, "taskQueue", workflow.TaskQueue, "syncWait", engine.SyncWait)
	} else {
		slog.Warn("ONTO_TEMPORAL_HOSTPORT is not set: automations that invoke write-back actions will fail")
	}

	as := &automate.Store{Pool: pool}
	poller := &automate.Poller{
		Store:      as,
		Objects:    store,
		Ontologies: cache,
		Applier:    engine,
		Interval:   envDuration("ONTO_AUTOMATE_POLL_INTERVAL", 2*time.Second),
		Partitions: envInt("ONTO_AUTOMATE_PARTITIONS", automate.DefaultPartitions),
		MaxDepth:   envInt("ONTO_AUTOMATE_MAX_DEPTH", automate.DefaultMaxCausalDepth),
	}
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

func envInt(k string, d int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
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
