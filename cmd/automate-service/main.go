// Command automate-service runs AutomationType rules (Spec 7.2's Automate): it polls edits.outbox
// for event triggers, evaluates object set thresholds and time series every
// ONTO_AUTOMATE_WATCH_INTERVAL (default 1m; a trigger's pollIntervalSeconds wins), and has a
// cron-driven scheduler for schedule triggers. All invoke their target action as a SERVICE actor
// through the same action.Engine action-service uses.
//
// It does so for every active organization: the ontologies of ONTO_ONTOLOGIES for the default
// organization, and for the others those of them that they own or that are shared. For the others
// the identity of ONTO_OMS_TOKEN must be a platform administrator.
//
// Write-back actions: when ONTO_TEMPORAL_HOSTPORT is set, the engine dispatches them to Temporal
// on the same task queue action-service uses. This process registers no worker: the workflows
// run on action-service's worker (--role=worker or --role=all), which must be running. The engine
// waits up to ONTO_AUTOMATE_SYNC_WAIT (default 5s) for the outcome; a write-back still in flight
// after that is recorded as a PENDING run, whose final status is in edits.action_run. Without
// ONTO_TEMPORAL_HOSTPORT, write-back actions fail (recorded as FAILED runs, not a crash).
//
// An action that needs approval opens an approval request in the name of the automation. Approvers decide it in
// action-service, which then carries it out; the automation's run stays recorded as PENDING_APPROVAL.
//
// It also delivers object changes to the write-back sinks of the same ontologies (internal/writeback), every
// ONTO_WRITEBACK_INTERVAL (default 2s). The addresses come from ONTO_SOURCE_<CONNECTOR>_DSN or the connector's
// dsnRef, for organizations other than the default one from their own secrets only (internal/connector); webhook
// sinks and time series sources need their host in ONTO_WEBHOOK_ALLOWED_HOSTS or the console's egress allowlist.
// And it runs the active pipelines of these ontologies at the times of their scheduleCron (UTC).
//
// There is no HTTP business API; /healthz and /metrics come from the shared metrics server
// (ONTO_METRICS_ADDR), same as the indexer and fga-sync.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"go.temporal.io/sdk/client"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/action/workflow"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/eventsub"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/obs/obstemporal"
	"github.com/acme/ontology/internal/runtimeclient"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
	"github.com/acme/ontology/internal/writeback"
)

const service = "automate-service"

// organizationRefresh is how long it takes until a new organization is served, or a disabled one no longer is.
const organizationRefresh = 30 * time.Second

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
	allowedOnts, allowAnyOnt := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), defaultOnt)
	if !allowAnyOnt && len(allowedOnts) == 0 {
		allowedOnts = []string{defaultOnt}
	}

	store := objstore.New(pool)
	committer := action.NewPGCommitter(pool, store)
	az := mustAuthorizer()
	clearances, err := authz.ParseClearances(os.Getenv("ONTO_CLEARANCE_GROUPS"))
	if err != nil {
		return err
	}
	pgConnect := func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }

	secretProvider, err := secrets.ProviderFromEnv(pool, service)
	if err != nil {
		return err
	}
	egress := secrets.EgressStoreFromEnv(pool)
	// Ephemeral loopback callback listener so automations can invoke pluggable function runtimes too.
	callbacks := action.NewFunctionCallbacks()
	callbacks.Webhooks = webhook.NewExecutor(secretProvider, nil)
	callbacks.Webhooks.Egress = egress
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

	// Each organization has its own caches: a shared and an own ontology may have the same name.
	var regMu sync.Mutex
	registries := map[string]*omsclient.Registry{}
	registryFor := func(org string) *omsclient.Registry {
		regMu.Lock()
		defer regMu.Unlock()
		if registries[org] == nil {
			registries[org] = omsclient.NewRegistry(defaultOnt, allowedOnts, allowAnyOnt, 2, func(ont string) omsclient.Loader {
				loader := omsclient.NewHTTPLoader(omsURL, ont)
				loader.Token = omsToken
				loader.Actor = omsActor
				return loader
			}, nil)
		}
		return registries[org]
	}
	go oms.ListenAllVersions(ctx, pgConnect, func(ont string, version int64) {
		regMu.Lock()
		defer regMu.Unlock()
		for _, reg := range registries {
			reg.OnVersionChange(ont, version)
		}
	})
	var dispatcher action.Dispatcher
	if hostport := os.Getenv("ONTO_TEMPORAL_HOSTPORT"); hostport != "" {
		interceptors, err := obstemporal.ClientInterceptors()
		if err != nil {
			return err
		}
		tc, err := client.Dial(client.Options{
			HostPort:           hostport,
			Namespace:          envOr("ONTO_TEMPORAL_NAMESPACE", "default"),
			Interceptors:       interceptors,
			ContextPropagators: workflow.ContextPropagators(),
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

	deliveries := writeback.NewEngine(pool, egress, secretProvider)
	eventSubEngine := eventsub.NewEngine(pool, az, clearances, egress, secretProvider, compassguard.New(pool), audit.NewPGReadAuditStore(pool))
	pipelines := pipeline.NewExecutor(pool, pipeline.NewPGStore(pool))
	if secretProvider != nil && secretProvider.BuiltIn != nil && pipelines.Objects != nil {
		pipelines.Objects.CipherSealer = secretProvider.BuiltIn.SealCipherUpdate
	}
	pipelines.RequireRunner = true
	pipelines.Runner = pipeline.NewRunnerClientFromEnv()
	materializations := pipeline.NewMaterializationExecutor(pool, pipelines.Runner)
	orchestrator := pipeline.NewOrchestrator(pool, pipelines, materializations)
	onSnap := func(c context.Context, ont, dataset string, snapID int64) {
		_, _ = orchestrator.OnDatasetSnapshotCommitted(c, ont, dataset, snapID, 0)
	}
	pipelines.OnDatasetSnapshot = onSnap
	materializations.OnDatasetSnapshot = onSnap
	pipelines.Connectors = pipeline.NewConnectorResolver(connector.Addresses{Secrets: secretProvider, Egress: egress})
	pipelines.CallbackBaseURL = envOr("ONTO_OMS_INTERNAL_URL", omsURL)
	pipelines.CallbackToken = strings.TrimSpace(os.Getenv("ONTO_PIPELINE_RUNNER_TOKEN"))
	pipelines.AgentBaseURL = envOr("ONTO_AGENT_URL", "")
	pipelines.AgentServiceToken = omsToken
	omsStore := oms.NewStore(pool)
	staticPy := pipeline.ParseStaticPythonTargets(os.Getenv("ONTO_FUNCTION_RUNTIMES"), strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")))
	pipelines.PythonTargets = func(ctx context.Context, ontology, runtimeName string) (pipeline.RunnerPythonTarget, error) {
		if rts, err := omsStore.ListRuntimes(ctx, ontology); err == nil {
			for _, rt := range rts {
				if rt.RuntimeName == runtimeName && strings.EqualFold(rt.Status, "ACTIVE") {
					tok := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN"))
					if rt.AuthTokenRef != "" && secretProvider != nil {
						if resolved, serr := secretProvider.Secret(ctx, rt.AuthTokenRef); serr == nil && resolved != "" {
							tok = resolved
						}
					}
					return pipeline.RunnerPythonTarget{RuntimeName: rt.RuntimeName, BaseURL: rt.BaseURL, Token: tok}, nil
				}
			}
		}
		if t, ok := staticPy[ontology+":"+runtimeName]; ok {
			return t, nil
		}
		if t, ok := staticPy[runtimeName]; ok {
			return t, nil
		}
		return pipeline.RunnerPythonTarget{}, fmt.Errorf("python runtime %q is not registered for ontology %q", runtimeName, ontology)
	}

	as := &automate.Store{Pool: pool}
	var agentDisp *automate.AgentTaskDispatcher
	if agentURL := envOr("ONTO_AGENT_URL", ""); agentURL != "" {
		agentDisp = &automate.AgentTaskDispatcher{BaseURL: agentURL, Token: omsToken}
	}
	notifySvc := notify.NewService(notify.NewPGStore(pool), notify.NewPGIAMRecipientResolver(pool), secretProvider, egress)
	notifyWorker := notify.NewWorker(notifySvc)
	notifyWorker.Interval = envDuration("ONTO_NOTIFY_POLL_INTERVAL", 2*time.Second)
	notifyWorker.OnMetric = func(orgID, channelKind, outcome string, deadLetters int64) {
		metrics.RecordNotifyDelivery(channelKind, outcome)
		metrics.SetNotifyDeadLetters(orgID, deadLetters)
	}
	scopes := func(ctx context.Context) ([]tenant.Scope, error) {
		if allowAnyOnt {
			return tenant.AllScopes(ctx, pool)
		}
		return tenant.Scopes(ctx, pool, allowedOnts)
	}
	activeOrgs := func(ctx context.Context) ([]string, error) {
		sc, err := scopes(ctx)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		var orgs []string
		for _, s := range sc {
			if !seen[s.Org] {
				seen[s.Org] = true
				orgs = append(orgs, s.Org)
			}
		}
		if len(orgs) == 0 {
			orgs = []string{tenant.DefaultOrgID}
		}
		return orgs, nil
	}
	go notifyWorker.Run(ctx, activeOrgs)
	slog.Info("notification delivery worker started", "interval", notifyWorker.Interval)
	if queryURL := strings.TrimSpace(os.Getenv("ONTO_QUERY_URL")); queryURL != "" && strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN")) != "" {
		reportSubPoller := &automate.ReportSubscriptionPoller{
			QueryBaseURL: queryURL,
			ServiceToken: strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN")),
			Interval:     envDuration("ONTO_REPORT_SUBSCRIPTION_POLL_INTERVAL", 30*time.Second),
			Orgs:         activeOrgs,
		}
		go reportSubPoller.Run(ctx)
		slog.Info("live report subscription scheduler started", "interval", reportSubPoller.Interval)
	}
	siemWorker := &audit.SIEMWorker{
		Manager: &audit.SIEMManager{
			Pool:       pool,
			Secrets:    secretProvider,
			Egress:     egress,
			OnDelivery: metrics.ObserveAuditSIEMDelivery,
			OnLag:      metrics.SetAuditSIEMLag,
		},
		Interval: audit.SIEMIntervalFromEnv(),
	}
	go siemWorker.Run(ctx)
	slog.Info("audit SIEM streaming worker started", "interval", siemWorker.Interval)
	trashPurgeInterval := envDuration("ONTO_COMPASS_TRASH_PURGE_INTERVAL", 10*time.Minute)
	go func() {
		purgeOnce := func() {
			orgs, err := activeOrgs(ctx)
			if err != nil {
				slog.Warn("compass trash purge: failed to list orgs", "err", err)
				return
			}
			for _, orgID := range orgs {
				orgCtx := tenant.WithOrg(ctx, orgID)
				if n, err := oms.PurgeExpiredTrash(orgCtx, pool); err != nil {
					slog.Warn("compass trash purge failed", "org", orgID, "err", err)
				} else if n > 0 {
					slog.Info("compass expired trash purged", "org", orgID, "deleted", n)
				}
			}
		}
		purgeOnce()
		ticker := time.NewTicker(trashPurgeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				purgeOnce()
			}
		}
	}()
	slog.Info("compass trash retention sweeper started", "interval", trashPurgeInterval)
	finopsBudgetInterval := envDuration("ONTO_FINOPS_BUDGET_EVAL_INTERVAL", 5*time.Minute)
	go func() {
		evalOnce := func() {
			orgs, err := activeOrgs(ctx)
			if err != nil {
				slog.Warn("finops budget evaluator: failed to list orgs", "err", err)
				return
			}
			for _, orgID := range orgs {
				orgCtx := tenant.WithOrg(ctx, orgID)
				if res, err := oms.EvaluateFinOpsBudgetsForPool(orgCtx, pool, notifySvc); err != nil {
					slog.Warn("finops budget evaluation failed", "org", orgID, "err", err)
				} else if res != nil && res.NewAlerts > 0 {
					slog.Info("finops budget alerts emitted", "org", orgID, "evaluated", res.Evaluated, "newAlerts", res.NewAlerts)
				}
			}
		}
		evalOnce()
		ticker := time.NewTicker(finopsBudgetInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				evalOnce()
			}
		}
	}()
	slog.Info("finops budget evaluator started", "interval", finopsBudgetInterval)
	if archiveBlobs := audit.ArchiveBlobsFromEnv(); archiveBlobs != nil {
		archiveSched := &audit.ArchiveScheduler{
			Archiver: &audit.Archiver{
				Pool:     pool,
				Blobs:    archiveBlobs,
				OnMetric: metrics.ObserveAuditArchive,
			},
			Interval: audit.ArchiveIntervalFromEnv(),
		}
		go archiveSched.Run(ctx)
		slog.Info("audit cold-archive scheduler started", "bucket", archiveBlobs.Bucket, "interval", archiveSched.Interval)
	} else {
		slog.Info("audit cold-archive scheduler idle: ONTO_S3_ENDPOINT / ONTO_S3_BUCKET not set")
	}
	scopeRefresh := organizationRefresh
	if allowAnyOnt {
		scopeRefresh = 2 * time.Second
	}
	tenant.RunScopes(ctx, scopeRefresh, scopes, func(ctx context.Context, sc tenant.Scope) {
		orgReg := registryFor(sc.Org)
		cache, err := orgReg.CacheFor(sc.Ontology)
		if err != nil {
			slog.ErrorContext(ctx, "automate-service: cannot serve ontology", "org", sc.Org, "ontology", sc.Ontology, "err", err)
			return
		}
		engine := &action.Engine{
			Ontologies: cache,
			OntologyResolver: func(rctx context.Context, ontName string) (*spec.CompiledOntology, error) {
				orgReg.Allow(ontName)
				return orgReg.Active(omsclient.WithOntology(rctx, ontName))
			},
			Compass:          compassguard.New(pool),
			Objects:          store,
			Authz:            az,
			Clearances:       clearances,
			CipherStore:      secretProvider.BuiltIn,
			CipherLicenses:   &action.PGCipherLicenseChecker{Pool: pool},
			Committer:        committer,
			RuntimeResolver:  rtReg.Resolve,
			RuntimeSelector:  rtReg.Select,
			Dispatcher:       dispatcher,
			Approvals:        &action.PGApprovalStore{DB: pool},
			SystemAccounts:   serviceprincipal.NewPGResolver(pool),
			ReadAudit:        audit.NewPGReadAuditStore(pool),
			ScheduledActions: &action.PGScheduledActionStore{DB: pool},
			Notify:           notifySvc,
			SyncWait:         envDuration("ONTO_AUTOMATE_SYNC_WAIT", 5*time.Second),
		}
		fnInvoker := &automate.HTTPFunctionInvoker{
			BaseURL: os.Getenv("ONTO_QUERY_URL"),
			Tokens:  auth.RequesterTokensFromEnv(),
		}
		stepNotifier := &automate.ServiceStepNotifier{Service: notifySvc}
		tick := envDuration("ONTO_AUTOMATE_SCHEDULE_TICK", time.Minute)
		seriesCache := automate.NewSQLSeriesCache()
		defer seriesCache.Close()
		workers := []interface{ Run(context.Context) }{
			&writeback.Worker{Engine: deliveries, Ontologies: cache, Interval: envDuration("ONTO_WRITEBACK_INTERVAL", 2*time.Second)},
			&eventsub.Worker{Engine: eventSubEngine, Load: cache.Active, Interval: envDuration("ONTO_EVENTSUB_INTERVAL", time.Second), PGConnect: pgConnect},
			&automate.Poller{
				Store:           as,
				Objects:         store,
				Ontologies:      cache,
				Applier:         engine,
				AgentDispatcher: agentDisp,
				Functions:       fnInvoker,
				Notifier:        stepNotifier,
				Interval:        envDuration("ONTO_AUTOMATE_POLL_INTERVAL", 2*time.Second),
				Partitions:      envInt("ONTO_AUTOMATE_PARTITIONS", automate.DefaultPartitions),
				MaxDepth:        envInt("ONTO_AUTOMATE_MAX_DEPTH", automate.DefaultMaxCausalDepth),
			},
			&automate.Watcher{
				Store:           as,
				Objects:         store,
				Ontologies:      cache,
				Applier:         engine,
				AgentDispatcher: agentDisp,
				Functions:       fnInvoker,
				Notifier:        stepNotifier,
				Series:          automate.SeriesReader{HTTP: egress.Client(10 * time.Second), Egress: egress, Secrets: secretProvider, SQLCache: seriesCache},
				Interval:        envDuration("ONTO_AUTOMATE_WATCH_INTERVAL", time.Minute),
			},
			&automate.RetryWorker{
				Store:           as,
				Ontologies:      cache,
				Applier:         engine,
				AgentDispatcher: agentDisp,
				Functions:       fnInvoker,
				Notifier:        stepNotifier,
				Interval:        envDuration("ONTO_AUTOMATE_RETRY_INTERVAL", 5*time.Second),
			},
			&automate.DigestFlusher{
				Store:      as,
				Ontologies: cache,
				Notifier:   stepNotifier,
				Interval:   envDuration("ONTO_AUTOMATE_RETRY_INTERVAL", 5*time.Second),
			},
			&action.ScheduledActionWorker{
				Engine:    engine,
				Requester: action.PresentRequester(auth.RequesterTokensFromEnv()),
				Ontology:  sc.Ontology,
				Interval:  envDuration("ONTO_AUTOMATE_POLL_INTERVAL", 2*time.Second),
			},
			&automate.Scheduler{Store: as, Objects: store, Ontologies: cache, Applier: engine, AgentDispatcher: agentDisp, Functions: fnInvoker, Notifier: stepNotifier, Tick: tick},
			&automate.PlatformEventWatcher{Store: as, Ontologies: cache, Applier: engine, AgentDispatcher: agentDisp, Functions: fnInvoker, Notifier: stepNotifier, Interval: envDuration("ONTO_AUTOMATE_PLATFORM_EVENT_INTERVAL", 15*time.Second)},
			&automate.PipelineScheduler{Store: as, Ontologies: cache, Pipelines: pipelines, Tick: tick},
			&automate.MaterializationScheduler{Store: as, Ontologies: cache, Materializations: materializations, Tick: tick},
			&automate.DatasetOrchestrationWorker{Ontologies: cache, Orchestrator: orchestrator, Interval: envDuration("ONTO_ORCHESTRATION_INTERVAL", 5*time.Second)},
		}
		slog.InfoContext(ctx, "automate-service runner started", "org", sc.Org, "ontology", sc.Ontology)
		var wg sync.WaitGroup
		for _, w := range workers {
			wg.Go(func() { w.Run(ctx) })
		}
		wg.Wait()
	})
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
