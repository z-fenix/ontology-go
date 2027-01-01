// Command oms runs the Ontology Metadata Service.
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
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/runtimeclient"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/tenant"
)

const service = "oms"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)

	addr := envOr("ONTO_SERVER_ADDR", ":8080")
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		slog.Error("ONTO_DB_DSN is required")
		os.Exit(1)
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
	obs.RegisterMetricsRefresh(func(rctx context.Context) {
		if rerr := indexer.RefreshSharedHealthMetrics(rctx, pool); rerr != nil {
			slog.Debug("refresh shared health metrics on scrape", "err", rerr)
		}
	})
	go func() {
		// Keep shared cross-object invariant & quarantine backlog gauges synchronized across all oms replicas.
		_ = indexer.RefreshSharedHealthMetrics(ctx, pool)
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if rerr := indexer.RefreshSharedHealthMetrics(rctx, pool); rerr != nil {
					slog.Debug("periodic shared health metrics refresh", "err", rerr)
				}
				cancel()
			}
		}
	}()

	authn, _, err := auth.FromEnv(ctx)
	if err != nil {
		slog.Error("authentication setup", "err", err)
		os.Exit(1)
	}
	owners := auth.SplitList(os.Getenv("ONTO_OMS_OWNER_GROUPS"))
	if len(owners) == 0 {
		slog.Info("ONTO_OMS_OWNER_GROUPS is empty: only platform administrators can publish and activate versions", "groups", oms.DefaultOwnerGroups)
	}

	codeEng := idgen.NewEngine(idgen.NewPGStore(pool))
	store := oms.NewStore(pool)
	svc := oms.NewService(store)
	spGrants := serviceprincipal.NewPGResolver(pool)
	svc.SetServicePrincipalChecker(store.MissingActiveServicePrincipals)
	svc.SetServicePrincipalGrants(spGrants.Ungranted)
	pkgPolicy, err := pkgbundle.VerifyPolicyFromEnv()
	if err != nil {
		slog.Error("package signature verification configuration", "err", err)
		os.Exit(1)
	}
	svc.SetPackageVerifyPolicy(pkgPolicy)
	svc.SetCodeEngine(codeEng)
	indexes := oms.NewIndexBuilder(pool)
	svc.SetIndexBuilder(indexes)
	backfillWorker := oms.NewMigrationBackfillWorker(svc, pool)
	svc.SetMigrationBackfillWorker(backfillWorker)
	secretProvider, err := secrets.ProviderFromEnv(pool, "oms")
	if err != nil {
		slog.Error("secrets configuration", "err", err)
		os.Exit(1)
	}
	embedRouter := media.NewEmbedderRouterFromEnv(secretProvider)
	pgVecSink := search.NewPgVectorSink(pool, embedRouter.Dimensions())
	vecBackfillWorker := oms.NewVectorBackfillWorker(svc, pool, embedRouter, pgVecSink)
	svc.SetVectorBackfillWorker(vecBackfillWorker)
	egressStore := secrets.EgressStoreFromEnv(pool)
	h := oms.NewHandler(svc, store, authn, owners)
	h.SetCodeEngine(codeEng)
	h.SetSecrets(secretProvider, egressStore)
	h.SetReadAuditStore(audit.NewPGReadAuditStore(pool))
	runnerToken := strings.TrimSpace(os.Getenv("ONTO_PIPELINE_RUNNER_TOKEN"))
	h.SetPipelineRunnerToken(runnerToken)
	serviceToken := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_ROUTING_TOKEN"))
	if serviceToken == "" {
		serviceToken = strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN"))
	}
	h.SetServiceToken(serviceToken)

	// Container function hosting (Docker/Rootless Podman + optional Kubernetes + External drivers).
	fnCipher, err := fnhost.TokenCipherFromEnv()
	if err != nil {
		slog.Error("function hosting token cipher configuration", "err", err)
		os.Exit(1)
	}
	dockerCfg := fnhost.DockerConfigFromEnv()
	var dockerDrv fnhost.HostDriver
	if dockerCfg.Host != "" || strings.EqualFold(strings.TrimSpace(os.Getenv("ONTO_FNHOST_DOCKER_ENABLED")), "true") {
		dd, derr := fnhost.NewDockerDriver(dockerCfg)
		if derr != nil {
			slog.Warn("docker function host driver unavailable; continuing without DOCKER driver", "err", derr)
		} else {
			dockerDrv = dd
			defer dd.Close()
			slog.Info("docker function host driver enabled", "host", dockerCfg.Host, "network", dockerCfg.Network, "internal", dockerCfg.InternalNetwork)
		}
	}
	k8sCfg := fnhost.KubernetesConfigFromEnv()
	var k8sDrv fnhost.HostDriver
	if k8sCfg.Enabled {
		kd, kerr := fnhost.NewKubernetesDriver(k8sCfg)
		if kerr != nil {
			slog.Warn("kubernetes function host driver unavailable; continuing without KUBERNETES driver", "err", kerr)
		} else {
			k8sDrv = kd
			slog.Info("kubernetes function host driver enabled", "namespace", k8sCfg.Namespace, "networkPolicy", k8sCfg.NetworkPolicy)
		}
	}
	reqTokens := auth.RequesterTokensFromEnv()
	fnHostSvc := fnhost.NewService(fnhost.ServiceOptions{
		Store:            fnhost.NewStore(pool),
		DockerDriver:     dockerDrv,
		KubernetesDriver: k8sDrv,
		ExternalDriver:   fnhost.NewExternalDriver(),
		Cipher:           fnCipher,
		CompiledLoader:   svc.GetBranchCompiled,
		SecretResolver:   secretProvider.Secret,
		AllowedPrefixes:  dockerCfg.AllowedImagePrefixes,
		ComputeTokenIssuer: func(ctx context.Context, ontology, principalID, moduleName string) (string, time.Time, bool, error) {
			return reqTokens.ComputeModuleToken(ctx, ontology, principalID, moduleName)
		},
		ComputeFinOpsChecker: func(ctx context.Context, ontology, moduleName string) error {
			return oms.CheckComputeFinOpsHardCap(ctx, pool, ontology, moduleName)
		},
		ComputePrincipalChecker: func(ctx context.Context, ontology, principalID string) error {
			missing, merr := store.MissingActiveServicePrincipals(ctx, []string{principalID})
			if merr != nil {
				return merr
			}
			if len(missing) > 0 {
				return apperr.New(http.StatusForbidden, "PRINCIPAL_INACTIVE", "principal %q is not an active SERVICE account", principalID)
			}
			ungranted, uerr := spGrants.Ungranted(ctx, ontology, []string{principalID})
			if uerr != nil {
				return uerr
			}
			if len(ungranted) > 0 {
				return apperr.New(http.StatusForbidden, "SERVICE_PRINCIPAL_NOT_GRANTED", "service principal %q is not granted to ontology %q", principalID, ontology)
			}
			return nil
		},
	})
	h.SetFunctionHost(fnHostSvc)

	pipeExec := pipeline.NewExecutor(pool, pipeline.NewPGStore(pool))
	if secretProvider != nil && secretProvider.BuiltIn != nil && pipeExec.Objects != nil {
		pipeExec.Objects.CipherSealer = secretProvider.BuiltIn.SealCipherUpdate
	}
	pipeExec.RequireRunner = true
	pipeExec.Runner = pipeline.NewRunnerClientFromEnv()
	pipeExec.Connectors = pipeline.NewConnectorResolver(connector.Addresses{Secrets: secretProvider, Egress: egressStore})
	staticPy := pipeline.ParseStaticPythonTargets(os.Getenv("ONTO_FUNCTION_RUNTIMES"), strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")))
	pipeExec.PythonTargets = func(ctx context.Context, ontology, runtimeName string) (pipeline.RunnerPythonTarget, error) {
		// Prefer hosted function releases (honoring branch pins and encrypted per-package bearer tokens).
		if entries, err := fnHostSvc.BuildRoutingSnapshot(ctx); err == nil {
			branch := tenant.BranchFrom(ctx)
			for _, e := range entries {
				if e.Ontology != ontology || e.RuntimeName != runtimeName || !strings.EqualFold(e.Status, "ACTIVE") {
					continue
				}
				ver := e.ActiveVersion
				if branch != "" && branch != tenant.DefaultBranch {
					if pinned, ok := e.BranchPins[branch]; ok && pinned != "" {
						ver = pinned
					}
				}
				if tgt, ok := e.Targets[ver]; ok && len(tgt.Endpoints) > 0 {
					return pipeline.RunnerPythonTarget{RuntimeName: e.RuntimeName, BaseURL: tgt.Endpoints[0], Token: e.BearerToken}, nil
				}
			}
		}
		if rts, err := store.ListRuntimes(ctx, ontology); err == nil {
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
	cbBase := strings.TrimSpace(os.Getenv("ONTO_OMS_INTERNAL_URL"))
	if cbBase == "" {
		if strings.HasPrefix(addr, ":") {
			cbBase = "http://127.0.0.1" + addr
		} else {
			cbBase = "http://" + addr
		}
	}
	// The contract tests of functions call the runtimes that action-service and query-service call.
	runtimeOpts := runtimeclient.OptionsFromEnv("", "", "", "", nil)
	testRuntimes := &oms.FunctionTestRuntimes{Store: store, Releases: fnHostSvc.BuildRoutingSnapshot, Secret: secretProvider.Secret,
		Static: map[string]string{}, Token: runtimeOpts.DefaultToken, Timeout: runtimeOpts.DefaultTimeout}
	for name, target := range staticPy {
		testRuntimes.Static[name] = target.BaseURL
	}
	// Only the process that runs a test can answer what its function reads, so with several replicas the address must be
	// that of this one. ONTO_FUNCTION_CALLBACK_* are not used here: a shared config file has those of action-service.
	testCallbackAddr := strings.TrimSpace(os.Getenv("ONTO_OMS_FUNCTION_CALLBACK_ADDR"))
	testRuntimes.CallbackURL = functionCallbackURL(os.Getenv("ONTO_OMS_FUNCTION_CALLBACK_URL"), testCallbackAddr, cbBase)
	svc.SetFunctionTestRuntimes(testRuntimes)
	pipeExec.CallbackBaseURL = cbBase
	pipeExec.CallbackToken = runnerToken
	pipeExec.AgentBaseURL = strings.TrimSpace(os.Getenv("ONTO_AGENT_URL"))
	svc.SetAgentURL(pipeExec.AgentBaseURL)
	matExec := pipeline.NewMaterializationExecutor(pool, pipeExec.Runner)
	orch := pipeline.NewOrchestrator(pool, pipeExec, matExec)
	onSnap := func(c context.Context, ont, dataset string, snapID int64) {
		_, _ = orch.OnDatasetSnapshotCommitted(c, ont, dataset, snapID, 0)
	}
	pipeExec.OnDatasetSnapshot = onSnap
	matExec.OnDatasetSnapshot = onSnap
	h.SetPipelineExecutor(pipeExec)
	h.SetMaterializations(matExec)
	h.SetOrchestrator(orch)
	h.SetCompassStore(oms.NewCompassStore(pool))
	h.SetPortalStore(oms.NewPortalStore(pool))
	h.SetDropEditsGroups(auth.SplitList(os.Getenv("ONTO_OMS_DROP_EDITS_GROUPS")))
	notifySvc := notify.NewService(notify.NewPGStore(pool), notify.NewPGIAMRecipientResolver(pool), secretProvider, egressStore)
	notifyHub := oms.NewNotifyHub()
	svc.SetNotifications(notifySvc)
	h.SetNotifications(notifySvc, notifyHub)
	go notifyHub.Listen(ctx, func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) })

	routes := h.Routes()
	// The reads of functions during contract tests. Each path carries a random token that is valid for one call.
	callbacks := http.StripPrefix("/internal/function-reads", testRuntimes.CallbackHandler())
	if testCallbackAddr == "" {
		api := routes
		routes = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/internal/function-reads/") {
				callbacks.ServeHTTP(w, r)
				return
			}
			api.ServeHTTP(w, r)
		})
	} else {
		cbRoutes := http.NewServeMux()
		cbRoutes.Handle("/internal/function-reads/", callbacks)
		cbSrv := &http.Server{Addr: testCallbackAddr, Handler: obs.Middleware(cbRoutes), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			slog.Info("function read callbacks listening", "addr", testCallbackAddr)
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
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           obs.Handler(httpx.CORS(routes)),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		slog.Info("oms listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
			stop()
		}
	}()
	builderStopped := make(chan struct{})
	go func() { indexes.Run(ctx); close(builderStopped) }()
	backfillStopped := make(chan struct{})
	go func() { backfillWorker.Run(ctx); close(backfillStopped) }()
	vecBackfillStopped := make(chan struct{})
	go func() { vecBackfillWorker.Run(ctx); close(vecBackfillStopped) }()
	computeReconcileStopped := make(chan struct{})
	go func() { fnHostSvc.RunComputeModuleReconciler(ctx, 30*time.Second); close(computeReconcileStopped) }()
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	select {
	case <-builderStopped:
	case <-shutCtx.Done():
	}
	select {
	case <-backfillStopped:
	case <-shutCtx.Done():
	}
	select {
	case <-vecBackfillStopped:
	case <-shutCtx.Done():
	}
	select {
	case <-computeReconcileStopped:
	case <-shutCtx.Done():
	}
	slog.Info("oms stopped")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// functionCallbackURL is where the function runtimes reach this process: the given URL, else the listener for callbacks
// on this machine, else the address of the API.
func functionCallbackURL(given, listener, api string) string {
	if given = strings.TrimSpace(given); given == "" {
		given = api
		if listener != "" {
			host, port, _ := net.SplitHostPort(listener)
			if host == "" || host == "0.0.0.0" || host == "::" {
				host = "127.0.0.1"
			}
			given = "http://" + net.JoinHostPort(host, port)
		}
	}
	return runtimeclient.CallbackURL(given)
}
