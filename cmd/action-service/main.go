// Command action-service runs the Action Service HTTP API and its Temporal worker (Spec §7, §13).
//
//	--role=api     HTTP only (starts workflows, does not execute them)
//	--role=worker  Temporal worker only
//	--role=all     both (default; convenient for local development)
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/action/functions"
	"github.com/acme/ontology/internal/action/workflow"
	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/obs/obstemporal"
	"github.com/acme/ontology/internal/webhook"
)

const service = "action-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	role := flag.String("role", "all", "api | worker | all")
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	runAPI := *role == "api" || *role == "all"
	runWorker := *role == "worker" || *role == "all"
	if !runAPI && !runWorker {
		slog.Error("invalid --role", "role", *role)
		os.Exit(2)
	}

	addr := envOr("ONTO_SERVER_ADDR", ":8081")
	dsn := mustEnv("ONTO_DB_DSN")
	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	ontology := envOr("ONTO_ONTOLOGY", "mro")
	allowedOnts, allowAnyOnt := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), ontology)
	if len(allowedOnts) > 0 && os.Getenv("ONTO_ONTOLOGY") == "" {
		ontology = allowedOnts[0]
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, service))
	obs.StartMetricsServer(ctx)

	pool, err := obs.NewPool(ctx, dsn)
	if err != nil {
		slog.Error("connect db", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	omsToken := os.Getenv("ONTO_OMS_TOKEN") // service token for reading metadata from OMS
	omsActor := envOr("ONTO_OMS_ACTOR", "action-service")
	reg := omsclient.NewRegistry(ontology, allowedOnts, allowAnyOnt, 3, func(ont string) omsclient.Loader {
		loader := omsclient.NewHTTPLoader(omsURL, ont)
		loader.Token = omsToken
		loader.Actor = omsActor
		return loader
	}, func(ont string, c *omsclient.Cache) {
		go oms.ListenVersions(ctx, func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }, ont, c)
	})
	for _, ont := range allowedOnts {
		_, _ = reg.CacheFor(ont)
	}

	store := objstore.New(pool)
	committer := action.NewPGCommitter(pool, store)

	interceptors, err := obstemporal.ClientInterceptors()
	if err != nil {
		slog.Error("temporal tracing", "err", err)
		os.Exit(1)
	}
	tc, err := client.Dial(client.Options{
		HostPort:     envOr("ONTO_TEMPORAL_HOSTPORT", "localhost:7233"),
		Namespace:    envOr("ONTO_TEMPORAL_NAMESPACE", "default"),
		Interceptors: interceptors,
	})
	if err != nil {
		slog.Error("connect temporal", "err", err)
		os.Exit(1)
	}
	defer tc.Close()

	if runWorker {
		w := worker.New(tc, workflow.TaskQueue, worker.Options{})
		w.RegisterWorkflow(workflow.ActionWorkflow)
		w.RegisterWorkflow(workflow.SideEffectsWorkflow)
		w.RegisterActivity(&workflow.Activities{
			Store:      committer,
			Ontologies: reg,
			Webhooks:   webhook.NewExecutor(mustSecrets(), splitList(os.Getenv("ONTO_WEBHOOK_ALLOWED_HOSTS"))),
			Notifier:   mustNotifier(),
		})
		if err := w.Start(); err != nil {
			slog.Error("start worker", "err", err)
			os.Exit(1)
		}
		defer w.Stop()
		slog.Info("temporal worker started", "taskQueue", workflow.TaskQueue)
		if iv := os.Getenv("ONTO_SWEEP_INTERVAL"); iv != "off" {
			sw := &action.Sweeper{Store: committer, Dispatcher: &workflow.Dispatcher{Client: tc},
				Interval:  envDuration("ONTO_SWEEP_INTERVAL", time.Minute),
				OlderThan: envDuration("ONTO_SWEEP_OLDER_THAN", 5*time.Minute)}
			go sw.Run(ctx)
			slog.Info("stuck-run sweeper started", "interval", sw.Interval, "olderThan", sw.OlderThan)
		}
	}

	if runAPI {
		az := mustAuthorizer()
		authn, _, err := auth.FromEnv(ctx)
		if err != nil {
			slog.Error("authentication setup", "err", err)
			os.Exit(1)
		}
		registry := action.NewFunctionRegistry()
		functions.Register(registry)
		webhookExec := webhook.NewExecutor(mustSecrets(), splitList(os.Getenv("ONTO_WEBHOOK_ALLOWED_HOSTS")))
		runtimes, callbacks := mustRuntimes()
		if callbacks != nil {
			callbacks.Webhooks = webhookExec
			callbacks.OSDKBaseURL = os.Getenv("ONTO_QUERY_URL")
		}
		visible, err := authz.VisibleSetsFromEnv(az)
		if err != nil {
			slog.Error("permission push-down", "err", err)
			os.Exit(1)
		}
		if visible != nil {
			go authz.ListenInvalidations(ctx, func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }, visible)
		}
		auditGroups := splitList(os.Getenv("ONTO_AUDIT_GROUPS"))
		approverGroups := splitList(os.Getenv("ONTO_SCENARIO_APPROVER_GROUPS"))
		if len(approverGroups) == 0 {
			approverGroups = auditGroups
		}
		h := &action.Handler{
			Engine: &action.Engine{Ontologies: reg, Objects: store, Authz: az, Committer: committer,
				Functions: registry, Dispatcher: &workflow.Dispatcher{Client: tc},
				SyncWait: envDuration("ONTO_ACTION_SYNC_WAIT", 10*time.Second), Runtimes: runtimes, Visible: visible,
				Attachments:    attachment.FromEnv(pool),
				Scenarios:      &objstore.PGScenarioStore{DB: pool},
				ApproverGroups: approverGroups,
				Webhooks:       webhookExec},
			Committer:         committer,
			Ontology:          ontology,
			AllowedOntologies: reg.AllowedMap(),
			AllowAnyOntology:  reg.AllowAny(),
			Identity:          action.IdentityFrom(authn),
			MaxBatch:          100,
			Audit:             committer,
			Limiter:           mustLimiter(pool),
		}
		h.AuditGroups = auditGroups
		routes := http.NewServeMux()
		routes.Handle("/", h.Routes())
		if callbacks != nil {
			// Read callbacks for TypeScript/Python functions. Each path carries a random per-invocation
			// token. With ONTO_FUNCTION_CALLBACK_ADDR they get a listener of their own, so a network
			// policy can admit only the runtimes to that port; otherwise they share the API port.
			cbRoutes := http.NewServeMux()
			cbRoutes.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", callbacks.Handler()))
			if cbAddr := os.Getenv("ONTO_FUNCTION_CALLBACK_ADDR"); cbAddr != "" {
				cbSrv := &http.Server{Addr: cbAddr, Handler: obs.Middleware(cbRoutes), ReadHeaderTimeout: 10 * time.Second}
				go func() {
					slog.Info("function read callbacks listening", "addr", cbAddr)
					if err := cbSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
						slog.Error("callback server error", "err", err)
						stop()
					}
				}()
				defer func() {
					shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_ = cbSrv.Shutdown(shut)
				}()
			} else {
				routes.Handle("/internal/function-reads/", cbRoutes)
			}
		}
		srv := &http.Server{Addr: addr, Handler: obs.Handler(routes), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			slog.Info("action-service listening", "addr", addr, "ontology", ontology)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("server error", "err", err)
				stop()
			}
		}()
		defer func() {
			shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = srv.Shutdown(shut)
		}()
	}
	<-ctx.Done()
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

// mustNotifier builds the Notifier used for the "notify" side effect. ONTO_NOTIFY_URL unset
// keeps action.LogNotifier (log-only, same as before this was configurable); set, it wires up
// webhook.WebhookNotifier, optionally signing requests with ONTO_NOTIFY_SECRET (env:// or
// vault://, via the same SecretProvider the write-back webhooks use).
func mustNotifier() workflow.Notifier {
	url := os.Getenv("ONTO_NOTIFY_URL")
	if url == "" {
		return action.LogNotifier{}
	}
	n := &webhook.WebhookNotifier{
		URL:       url,
		SecretRef: os.Getenv("ONTO_NOTIFY_SECRET"),
		Secrets:   mustSecrets(),
		Client:    &http.Client{Transport: obs.Transport(nil)},
		TimeoutMs: int(envDuration("ONTO_NOTIFY_TIMEOUT", 5*time.Second).Milliseconds()),
	}
	slog.Info("notifications delivered by webhook", "url", url, "signed", n.SecretRef != "")
	return n
}

// mustSecrets resolves env:// always and vault:// when VAULT_ADDR is set.
func mustSecrets() webhook.SecretProvider {
	v, err := webhook.VaultFromEnv()
	if err != nil {
		slog.Error("vault configuration", "err", err)
		os.Exit(1)
	}
	if v == nil {
		return webhook.Secrets{}
	}
	slog.Info("vault secrets enabled", "addr", v.Addr)
	return webhook.Secrets{Vault: v}
}

// mustRuntimes reads ONTO_FUNCTION_RUNTIMES ("python=<url>,typescript=<url>"), ONTO_FUNCTION_CALLBACK_URL
// (this service as the runtimes reach it), ONTO_FUNCTION_RUNTIME_TOKEN and ONTO_FUNCTION_TIMEOUT.
// Per-runtime isolation (Spec 5.3): ONTO_FUNCTION_MAX_CONCURRENCY caps calls in flight to each
// runtime (0 = unlimited); ONTO_FUNCTION_CIRCUIT_FAIL_THRESHOLD and ONTO_FUNCTION_CIRCUIT_OPEN_FOR
// configure the circuit breaker that short-circuits a runtime after repeated infrastructure
// failures (defaults 5 and 30s; see action.CircuitBreaker).
func mustRuntimes() (map[string]*action.RemoteRuntime, *action.FunctionCallbacks) {
	urls, err := action.ParseRuntimes(os.Getenv("ONTO_FUNCTION_RUNTIMES"))
	if err != nil {
		slog.Error("ONTO_FUNCTION_RUNTIMES", "err", err)
		os.Exit(1)
	}
	if len(urls) == 0 {
		return nil, nil
	}
	maxConcurrency := envInt("ONTO_FUNCTION_MAX_CONCURRENCY", 0)
	failThreshold := envInt("ONTO_FUNCTION_CIRCUIT_FAIL_THRESHOLD", 0)
	openFor := envDuration("ONTO_FUNCTION_CIRCUIT_OPEN_FOR", 0)
	cb := action.NewFunctionCallbacks()
	out := map[string]*action.RemoteRuntime{}
	for name, u := range urls {
		out[name] = &action.RemoteRuntime{Name: name, URL: u, CallbackURL: mustEnv("ONTO_FUNCTION_CALLBACK_URL"),
			Token: os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN"), Timeout: envDuration("ONTO_FUNCTION_TIMEOUT", 10*time.Second),
			Callbacks: cb, MaxConcurrency: maxConcurrency,
			Breaker: &action.CircuitBreaker{Name: name, FailThreshold: failThreshold, OpenFor: openFor}}
		slog.Info("function runtime configured", "runtime", name, "url", u, "maxConcurrency", maxConcurrency)
	}
	return out, cb
}

func envInt(k string, d int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return d
}

// mustLimiter reads ONTO_RATE_LIMIT ("<perMinute>[/<burst>]", default unlimited),
// ONTO_RATE_LIMIT_AGENT (same format, for AGENT callers) and ONTO_RATE_LIMIT_ACTIONS
// ("<action>=<perMinute>[/<burst>],..."). It returns nil when no limit is set at all. When at
// least one limit is set, ONTO_RATE_LIMIT_STORE picks where buckets live: memory (default, per
// replica), redis (ONTO_REDIS_ADDR) or postgres (this service's own pool, migrations/000006).
func mustLimiter(pool *pgxpool.Pool) *action.Limiter {
	def, err := action.ParseRateLimit(os.Getenv("ONTO_RATE_LIMIT"))
	if err != nil {
		slog.Error("ONTO_RATE_LIMIT", "err", err)
		os.Exit(1)
	}
	per, err := action.ParseActionRateLimits(os.Getenv("ONTO_RATE_LIMIT_ACTIONS"))
	if err != nil {
		slog.Error("ONTO_RATE_LIMIT_ACTIONS", "err", err)
		os.Exit(1)
	}
	l := &action.Limiter{Default: def, PerAction: per}
	if v := os.Getenv("ONTO_RATE_LIMIT_AGENT"); v != "" {
		rl, err := action.ParseRateLimit(v)
		if err != nil {
			slog.Error("ONTO_RATE_LIMIT_AGENT", "err", err)
			os.Exit(1)
		}
		l.Agents = &rl
	}
	if def.PerMinute <= 0 && len(per) == 0 && l.Agents == nil {
		return nil
	}
	l.FailClosed = os.Getenv("ONTO_RATE_LIMIT_FAIL_CLOSED") == "true"
	switch store := envOr("ONTO_RATE_LIMIT_STORE", "memory"); store {
	case "memory":
	case "redis":
		addr := mustEnv("ONTO_REDIS_ADDR")
		l.Store = &action.RedisStore{Client: redis.NewClient(&redis.Options{Addr: addr})}
		l.StoreName = "redis"
		slog.Info("rate limiting backed by redis", "addr", addr, "failClosed", l.FailClosed)
	case "postgres":
		l.Store = &action.PGRateLimitStore{Pool: pool}
		l.StoreName = "postgres"
		slog.Info("rate limiting backed by postgres", "failClosed", l.FailClosed)
	default:
		slog.Error("invalid ONTO_RATE_LIMIT_STORE (want memory, redis or postgres)", "value", store)
		os.Exit(1)
	}
	return l
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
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
