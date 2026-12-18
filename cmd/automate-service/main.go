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
// It also delivers object changes to the write-back sinks of the same ontologies (internal/writeback), every
// ONTO_WRITEBACK_INTERVAL (default 2s). The addresses come from ONTO_SOURCE_<CONNECTOR>_DSN or the connector's
// dsnRef; webhook sinks need their host in ONTO_WEBHOOK_ALLOWED_HOSTS or the console's egress allowlist.
//
// There is no HTTP business API; /healthz and /metrics come from the shared metrics server
// (ONTO_METRICS_ADDR), same as the indexer and fga-sync.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"go.temporal.io/sdk/client"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/action/workflow"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/obs/obstemporal"
	"github.com/acme/ontology/internal/runtimeclient"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/writeback"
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
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		slog.Error("database roles", "err", err)
		os.Exit(1)
	}

	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", "automate-service")
	defaultOnt := envOr("ONTO_ONTOLOGY", "mro")
	allowedOnts, _ := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), defaultOnt)
	if len(allowedOnts) == 0 {
		allowedOnts = []string{defaultOnt}
	}

	store := objstore.New(pool)
	committer := action.NewPGCommitter(pool, store)
	registry := action.NewFunctionRegistry()
	az := mustAuthorizer()
	clearances, err := authz.ParseClearances(os.Getenv("ONTO_CLEARANCE_GROUPS"))
	if err != nil {
		return err
	}
	pgConnect := func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }

	// Ephemeral loopback callback listener so automations can invoke pluggable function runtimes too.
	callbacks := action.NewFunctionCallbacks()
	callbacks.OSDKBaseURL = os.Getenv("ONTO_QUERY_URL")
	cbAddr := envOr("ONTO_FUNCTION_CALLBACK_ADDR", "127.0.0.1:0")
	cbLn, err := net.Listen("tcp", cbAddr)
	if err != nil {
		return err
	}
	cbMux := http.NewServeMux()
	cbMux.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", callbacks.Handler()))
	cbSrv := &http.Server{Handler: obs.Middleware(cbMux), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = cbSrv.Serve(cbLn) }()
	defer func() {
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = cbSrv.Shutdown(shut)
	}()
	rtReg := runtimeclient.New(runtimeclient.OptionsFromEnv(omsURL, omsToken, omsActor, "http://"+cbLn.Addr().String(), callbacks))
	go rtReg.Watch(ctx, pgConnect)

	ontReg := omsclient.NewRegistry(defaultOnt, allowedOnts, false, 2, func(ont string) omsclient.Loader {
		loader := omsclient.NewHTTPLoader(omsURL, ont)
		loader.Token = omsToken
		loader.Actor = omsActor
		return loader
	}, nil)
	go oms.ListenAllVersions(ctx, pgConnect, ontReg.OnVersionChange)
	var dispatcher action.Dispatcher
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
		dispatcher = &workflow.Dispatcher{Client: tc}
		slog.Info("write-back actions enabled; their workflows run on action-service's worker",
			"temporal", hostport, "taskQueue", workflow.TaskQueue, "syncWait", envDuration("ONTO_AUTOMATE_SYNC_WAIT", 5*time.Second))
	} else {
		slog.Warn("ONTO_TEMPORAL_HOSTPORT is not set: automations that invoke write-back actions will fail")
	}

	secretProvider, err := secrets.ProviderFromEnv(pool, service)
	if err != nil {
		return err
	}
	deliveries := writeback.NewEngine(pool, secrets.EgressStoreFromEnv(pool), secretProvider)

	as := &automate.Store{Pool: pool}
	var agentDisp *automate.AgentTaskDispatcher
	if agentURL := envOr("ONTO_AGENT_URL", ""); agentURL != "" {
		agentDisp = &automate.AgentTaskDispatcher{BaseURL: agentURL, Token: omsToken}
	}
	var wg sync.WaitGroup
	for _, ont := range allowedOnts {
		cache, err := ontReg.CacheFor(ont)
		if err != nil {
			return err
		}
		engine := &action.Engine{
			Ontologies:      cache,
			Objects:         store,
			Authz:           az,
			Clearances:      clearances,
			Committer:       committer,
			Functions:       registry,
			RuntimeResolver: rtReg.Resolve,
			Dispatcher:      dispatcher,
			SyncWait:        envDuration("ONTO_AUTOMATE_SYNC_WAIT", 5*time.Second),
		}
		poller := &automate.Poller{
			Store:           as,
			Objects:         store,
			Ontologies:      cache,
			Applier:         engine,
			AgentDispatcher: agentDisp,
			Interval:        envDuration("ONTO_AUTOMATE_POLL_INTERVAL", 2*time.Second),
			Partitions:      envInt("ONTO_AUTOMATE_PARTITIONS", automate.DefaultPartitions),
			MaxDepth:        envInt("ONTO_AUTOMATE_MAX_DEPTH", automate.DefaultMaxCausalDepth),
		}
		sched := &automate.Scheduler{
			Store:           as,
			Ontologies:      cache,
			Applier:         engine,
			AgentDispatcher: agentDisp,
			Tick:            envDuration("ONTO_AUTOMATE_SCHEDULE_TICK", time.Minute),
		}
		slog.Info("automate-service runner started", "ontology", ont)
		wg.Add(3)
		go func(w *writeback.Worker) {
			defer wg.Done()
			w.Run(ctx)
		}(&writeback.Worker{Engine: deliveries, Ontologies: cache, Interval: envDuration("ONTO_WRITEBACK_INTERVAL", 2*time.Second)})
		go func(p *automate.Poller) {
			defer wg.Done()
			p.Run(ctx)
		}(poller)
		go func(s *automate.Scheduler) {
			defer wg.Done()
			s.Run(ctx)
		}(sched)
	}
	wg.Wait()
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
