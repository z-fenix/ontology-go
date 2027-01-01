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
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/action/workflow"
	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/obs/obstemporal"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/runtimeclient"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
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
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		slog.Error("database roles", "err", err)
		os.Exit(1)
	}

	pgConnect := func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }
	omsToken := os.Getenv("ONTO_OMS_TOKEN") // service token for reading metadata from OMS
	omsActor := envOr("ONTO_OMS_ACTOR", "action-service")
	reg := omsclient.NewRegistry(ontology, allowedOnts, allowAnyOnt, 3, func(ont string) omsclient.Loader {
		loader := omsclient.NewHTTPLoader(omsURL, ont)
		loader.Token = omsToken
		loader.Actor = omsActor
		return loader
	}, nil)
	go oms.ListenAllVersions(ctx, pgConnect, reg.OnVersionChange)
	for _, ont := range allowedOnts {
		_, _ = reg.CacheFor(ont)
	}

	codeGen := idgen.NewEngine(idgen.NewPGStore(pool))
	store := objstore.New(pool)
	committer := action.NewPGCommitter(pool, store)
	committer.CodeGen = codeGen

	interceptors, err := obstemporal.ClientInterceptors()
	if err != nil {
		slog.Error("temporal tracing", "err", err)
		os.Exit(1)
	}
	tc, err := client.Dial(client.Options{
		HostPort:           envOr("ONTO_TEMPORAL_HOSTPORT", "localhost:7233"),
		Namespace:          envOr("ONTO_TEMPORAL_NAMESPACE", "default"),
		Interceptors:       interceptors,
		ContextPropagators: workflow.ContextPropagators(),
	})
	if err != nil {
		slog.Error("connect temporal", "err", err)
		os.Exit(1)
	}
	defer tc.Close()

	secretProvider, err := secrets.ProviderFromEnv(pool, service)
	if err != nil {
		slog.Error("secrets configuration", "err", err)
		os.Exit(1)
	}
	egressStore := secrets.EgressStoreFromEnv(pool)
	notifySvc := notify.NewService(notify.NewPGStore(pool), notify.NewPGIAMRecipientResolver(pool), secretProvider, egressStore)

	if runWorker {
		w := worker.New(tc, workflow.TaskQueue, worker.Options{})
		w.RegisterWorkflow(workflow.ActionWorkflow)
		w.RegisterWorkflow(workflow.SideEffectsWorkflow)
		w.RegisterWorkflow(workflow.BatchWritebackSagaWorkflow)
		workerWebhooks := webhook.NewExecutor(secretProvider, nil)
		workerWebhooks.Egress = egressStore
		w.RegisterActivity(&workflow.Activities{
			Store:      committer,
			Ontologies: reg,
			Webhooks:   workerWebhooks,
			Notifier:   mustNotifier(pool, notifySvc),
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
		clearances, err := authz.ParseClearances(os.Getenv("ONTO_CLEARANCE_GROUPS"))
		if err != nil {
			slog.Error("ONTO_CLEARANCE_GROUPS", "err", err)
			os.Exit(1)
		}
		webhookExec := webhook.NewExecutor(mustSecrets(pool), nil)
		webhookExec.Egress = secrets.EgressStoreFromEnv(pool)
		callbacks := action.NewFunctionCallbacks()
		callbacks.Webhooks = webhookExec
		callbacks.OSDKBaseURL = os.Getenv("ONTO_QUERY_URL")
		rtOpts := runtimeclient.OptionsFromEnv(omsURL, omsToken, omsActor, defaultCallbackURL(addr), callbacks)
		rtReg := runtimeclient.New(rtOpts)
		go rtReg.Watch(ctx, pgConnect)
		visible, err := authz.VisibleSetsFromEnv(az)
		if err != nil {
			slog.Error("permission push-down", "err", err)
			os.Exit(1)
		}
		if visible != nil {
			go authz.ListenInvalidations(ctx, pgConnect, visible)
		}
		auditGroups := splitList(os.Getenv("ONTO_AUDIT_GROUPS"))
		approverGroups := config.ScenarioApproverGroups()
		requesterTokens := auth.RequesterTokensFromEnv()
		schedulingRefused := action.SchedulingRefusal(os.Getenv("ONTO_AUTOMATE_ENABLED") == "true", requesterTokens)
		if schedulingRefused != nil {
			slog.Info("scheduled actions are refused", "reason", schedulingRefused)
		}
		attMgr := attachment.FromEnv(pool)
		var osClient *search.Client
		if sURL := strings.TrimSpace(os.Getenv("ONTO_SEARCH_URL")); sURL != "" {
			osClient = &search.Client{
				URL:                sURL,
				Username:           os.Getenv("ONTO_SEARCH_USERNAME"),
				Password:           os.Getenv("ONTO_SEARCH_PASSWORD"),
				InsecureSkipVerify: os.Getenv("ONTO_SEARCH_INSECURE_SKIP_VERIFY") == "true",
			}
		}
		jobStore := &action.PGActionJobStore{Pool: pool}
		compassGuard := compassguard.New(pool)
		h := &action.Handler{
			Engine: &action.Engine{Ontologies: reg, Objects: store, Authz: az, Clearances: clearances, Committer: committer,
				OntologyResolver: func(ctx context.Context, ontName string) (*spec.CompiledOntology, error) {
					reg.Allow(ontName)
					return reg.Active(omsclient.WithOntology(ctx, ontName))
				},
				Compass:           compassGuard,
				CipherStore:       secretProvider.BuiltIn,
				CipherLicenses:    &action.PGCipherLicenseChecker{Pool: pool},
				Dispatcher:        &workflow.Dispatcher{Client: tc},
				SyncWait:          envDuration("ONTO_ACTION_SYNC_WAIT", 10*time.Second),
				RuntimeResolver:   rtReg.Resolve,
				RuntimeSelector:   rtReg.Select,
				Visible:           visible,
				Attachments:       attMgr,
				MediaRefs:         &action.PGMediaReferenceValidator{Pool: pool, Compass: compassGuard},
				SystemAccounts:    serviceprincipal.NewPGResolver(pool),
				ReadAudit:         audit.NewPGReadAuditStore(pool),
				Scenarios:         &objstore.PGScenarioStore{DB: pool},
				Approvals:         &action.PGApprovalStore{DB: pool},
				Delegations:       &action.PGApprovalDelegationStore{DB: pool},
				ScheduledActions:  &action.PGScheduledActionStore{DB: pool},
				SchedulingRefused: schedulingRefused,
				Notify:            notifySvc,
				RequesterToken: func(ctx context.Context, approvalID string) (string, error) {
					return requesterTokens.Header(ctx, auth.ApprovalOfAction, approvalID)
				},
				ApproverGroups: approverGroups,
				Webhooks:       webhookExec,
				CodeGen:        codeGen},
			Committer:         committer,
			Ontology:          ontology,
			AllowedOntologies: reg.AllowedMap(),
			AllowAnyOntology:  reg.AllowAny(),
			Identity:          action.IdentityFrom(authn),
			MaxBatch:          action.MaxBatchRequests,
			Audit:             committer,
			Limiter:           mustLimiter(pool),
			JobStore:          jobStore,
			CartStore:         &action.PGWorkshopCartStore{Pool: pool},
			Eraser: &action.PGObjectEraser{
				Pool:        pool,
				Ontologies:  reg,
				Store:       store,
				Attachments: attMgr,
				OpenSearch:  osClient,
				Authz:       az,
			},
			Merger: &action.PGEntityMerger{
				Pool:        pool,
				Ontologies:  reg,
				Store:       store,
				Authz:       az,
				Visible:     visible,
				Clearances:  clearances,
				AuditGroups: auditGroups,
			},
		}
		h.JobWorker = action.NewActionJobWorker(h.Engine, jobStore)
		go h.JobWorker.Run(ctx)
		usageRec := usage.NewRecorder(pool)
		go usageRec.Run(ctx)
		defer func() {
			flushCtx, flushCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer flushCancel()
			if err := usageRec.Flush(flushCtx); err != nil {
				slog.Warn("action-service final usage flush failed", "err", err)
			}
		}()

		h.AuditGroups = auditGroups
		h.Usage = usageRec
		routes := http.NewServeMux()
		routes.Handle("/", h.Routes())
		// Read/OSDK callbacks for pluggable function runtimes. Each path carries a random per-invocation
		// token. With ONTO_FUNCTION_CALLBACK_ADDR they get a listener of their own; otherwise they share the API port.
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
		srv := &http.Server{Addr: addr, Handler: obs.Handler(httpx.CORS(routes)), ReadHeaderTimeout: 10 * time.Second}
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
func mustNotifier(pool *pgxpool.Pool, notifySvc *notify.Service) workflow.Notifier {
	url := os.Getenv("ONTO_NOTIFY_URL")
	var fallback workflow.Notifier = action.LogNotifier{}
	if url != "" {
		n := &webhook.WebhookNotifier{
			URL:       url,
			SecretRef: os.Getenv("ONTO_NOTIFY_SECRET"),
			Secrets:   mustSecrets(pool),
			Client:    &http.Client{Transport: obs.Transport(nil)},
			TimeoutMs: int(envDuration("ONTO_NOTIFY_TIMEOUT", 5*time.Second).Milliseconds()),
		}
		slog.Info("notifications delivered by platform notification center + webhook", "url", url, "signed", n.SecretRef != "")
		fallback = n
	}
	return &action.ServiceNotifier{Service: notifySvc, Fallback: fallback}
}

// mustSecrets resolves vault:// via built-in tenant AES-256-GCM vault (and optional HashiCorp Vault)
// and env:// from process environment.
func mustSecrets(pool *pgxpool.Pool) webhook.SecretProvider {
	p, err := secrets.ProviderFromEnv(pool, service)
	if err != nil {
		slog.Error("secrets configuration", "err", err)
		os.Exit(1)
	}
	return p
}

func defaultCallbackURL(listenAddr string) string {
	if cbAddr := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_CALLBACK_ADDR")); cbAddr != "" {
		listenAddr = cbAddr
	}
	if strings.HasPrefix(listenAddr, ":") {
		return "http://127.0.0.1" + listenAddr
	}
	if strings.HasPrefix(listenAddr, "0.0.0.0:") {
		return "http://127.0.0.1:" + strings.TrimPrefix(listenAddr, "0.0.0.0:")
	}
	return "http://" + listenAddr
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
