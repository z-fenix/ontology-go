// Command query-service serves object reads (Spec §8.3) with permissions and redaction.
package main

import (
	"cmp"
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

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/runtimeclient"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

const service = "query-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)

	addr := envOr("ONTO_SERVER_ADDR", ":8082")
	dsn := mustEnv("ONTO_DB_DSN")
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
		fatal("connect db", err)
	}
	defer pool.Close()
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		slog.Error("database roles", "err", err)
		os.Exit(1)
	}

	pageTokens, err := query.LoadPageTokens(ctx, pool)
	if err != nil {
		fatal("page tokens", err)
	}

	pgConnect := func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }
	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", "query-service")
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

	authn, _, err := auth.FromEnv(ctx)
	if err != nil {
		fatal("authentication setup", err)
	}
	clearances, err := authz.ParseClearances(os.Getenv("ONTO_CLEARANCE_GROUPS"))
	if err != nil {
		fatal("ONTO_CLEARANCE_GROUPS", err)
	}
	var az authz.Authorizer
	var fgaModel *authz.Model
	var directTuples authz.DirectTupleReader
	switch {
	case os.Getenv("ONTO_FGA_URL") != "":
		fga := authz.NewOpenFGA(os.Getenv("ONTO_FGA_URL"), mustEnv("ONTO_FGA_STORE_ID"), os.Getenv("ONTO_FGA_MODEL_ID"))
		if m, err := fga.LoadModel(ctx); err != nil {
			slog.Warn("cannot load OpenFGA model for 2-phase SQL scope push-down; using 1-phase ListObjects", "err", err)
		} else {
			fgaModel = m
			directTuples = fga
		}
		az = fga
	case os.Getenv("ONTO_AUTHZ_ALLOW_ALL") == "true":
		slog.Warn("authorization disabled (ONTO_AUTHZ_ALLOW_ALL=true); development only")
		az = authz.AllowAll{}
	default:
		slog.Error("set ONTO_FGA_URL (or ONTO_AUTHZ_ALLOW_ALL=true for local dev)")
		os.Exit(1)
	}

	visible, err := authz.VisibleSetsFromEnv(az)
	if err != nil {
		fatal("permission push-down", err)
	}
	if visible != nil {
		go authz.ListenInvalidations(ctx, pgConnect, visible)
		slog.Info("permission push-down enabled", "maxIds", visible.MaxIDs, "cacheTtl", visible.TTL, "twoPhaseScope", fgaModel != nil)
	}

	var auditGroups []string
	for _, g := range strings.Split(os.Getenv("ONTO_AUDIT_GROUPS"), ",") {
		if g = strings.TrimSpace(g); g != "" {
			auditGroups = append(auditGroups, g)
		}
	}

	store := objstore.New(pool)
	approverGroups := config.ScenarioApproverGroups()
	attMgr := attachment.FromEnv(pool)
	if attMgr != nil {
		go func() {
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					_, _ = attMgr.SweepOrphans(ctx, 200)
					if s3c, ok := attMgr.Blobs.(*attachment.S3Client); ok && s3c != nil {
						if n, serr := query.SweepOrphanReportObjects(ctx, s3c, pool, time.Time{}, query.DefaultOrphanReportGracePeriod, 200); serr != nil {
							slog.Warn("orphan report pdf gc failed", "err", serr)
						} else if n > 0 {
							slog.Info("swept orphan report pdf objects", "deleted", n)
						}
					}
				}
			}
		}()
	}

	secProvider := mustSecrets(pool)
	egress := secrets.EgressStoreFromEnv(pool)
	webhookExec := webhook.NewExecutor(secProvider, nil)
	webhookExec.Egress = egress
	virtualExec := query.NewVirtualTableExecutor(secProvider, pool)
	virtualExec.HTTPClient = egress.Client(20 * time.Second)
	virtualExec.Egress = egress
	virtualExec.Runner = pipeline.NewRunnerClientFromEnv()
	defer virtualExec.Close()
	callbacks := action.NewFunctionCallbacks()
	callbacks.Webhooks = webhookExec
	cbAddr := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_CALLBACK_ADDR"))
	rtReg := runtimeclient.New(runtimeclient.OptionsFromEnv(omsURL, omsToken, omsActor, defaultCallbackURL(cmp.Or(cbAddr, addr)), callbacks))
	go rtReg.Watch(ctx, pgConnect)

	outboxWatcher := query.NewPGOutboxWatcher(pool, pgConnect)
	go outboxWatcher.Run(ctx)

	var logicExec query.LogicExecutor
	if agentURL := strings.TrimSpace(os.Getenv("ONTO_AGENT_URL")); agentURL != "" {
		logicExec = &query.HTTPLogicExecutor{BaseURL: agentURL}
	}

	embedRouter := media.NewEmbedderRouterFromEnv(secProvider)
	mediaStore := media.NewStore(pool, embedRouter)
	mediaStore.Transcriber = media.NewTranscriberFromEnv(secProvider, egress)
	mediaStore.Secrets = secProvider
	mediaStore.Egress = egress
	mediaStore.OntologyProvider = func(ctx context.Context, ontName string) (*spec.CompiledOntology, error) {
		return reg.Active(omsclient.WithOntology(ctx, ontName))
	}
	visionExtractor := media.NewVisionExtractorFromEnv(secProvider)
	pgVecSink := search.NewPgVectorSink(pool, embedRouter.Dimensions())
	notifySvc := notify.NewService(notify.NewPGStore(pool), notify.NewPGIAMRecipientResolver(pool), secProvider, egress)

	usageRec := usage.NewRecorder(pool)
	go usageRec.Run(ctx)
	fedResolver := query.NewPGFederationResolver(pool)

	h := &query.Handler{
		Service: &query.Service{
			Ontologies:        reg,
			Store:             store,
			Authz:             az,
			Clearances:        clearances,
			Federation:        fedResolver,
			BranchAccess:      fedResolver,
			CipherStore:       secProvider.BuiltIn,
			CipherLicenses:    &query.PGCipherLicenseResolver{Pool: pool},
			WritebackStatus:   query.NewPGWritebackStatusStore(pool),
			Visible:           visible,
			FGAModel:          fgaModel,
			DirectTuples:      directTuples,
			AuditGroups:       auditGroups,
			ApproverGroups:    approverGroups,
			ObjectSets:        &query.PGObjectSetStore{DB: pool},
			Exports:           query.NewPGExportStore(pool),
			Outbox:            outboxWatcher,
			EventStreamPool:   pool,
			ServicePrincipals: serviceprincipal.NewPGResolver(pool),
			OpenSearch:        searchClient(),
			PgVector:          pgVecSink,
			Reranker:          search.NewHTTPRerankerFromEnv(),
			EmbedderRouter:    embedRouter,
			Media:             mediaStore,
			Vision:            visionExtractor,
			ActionServiceURL:  strings.TrimRight(strings.TrimSpace(os.Getenv("ONTO_ACTION_URL")), "/"),
			Embedder:          searchEmbedder(),
			Attachments:       attMgr,
			RecipientAuth:     query.NewPGIAMRecipientAuthResolver(pool),
			TenantPolicy:      auth.RuntimePolicyOf(authn),
			Notify:            notifySvc,
			Comments:          query.NewPGCommentStore(pool),
			Compass:           compassguard.New(pool),
			ReadAudit:         audit.NewPGReadAuditStore(pool),
			PageTokens:        pageTokens,
			Scenarios:         &objstore.PGScenarioStore{DB: pool},
			RuntimeResolver:   rtReg.Resolve,
			RuntimeSelector:   rtReg.Select,
			Logic:             logicExec,
			Virtual:           virtualExec,
			Webhooks:          webhookExec,
		},
		Ontology:          ontology,
		AllowedOntologies: reg.AllowedMap(),
		AllowAnyOntology:  reg.AllowAny(),
		Auth:              authn,
		ServiceToken:      strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN")),
		Usage:             usageRec,
	}
	h.ConfigureOSDKCallbacks(callbacks)
	go h.StartMediaS3WatchPoller(ctx)
	routes := http.NewServeMux()
	routes.Handle("/", h.Routes())
	// Read/OSDK callbacks for pluggable function runtimes. Each path carries a random per-invocation
	// token. With ONTO_FUNCTION_CALLBACK_ADDR they get a listener of their own; otherwise they share the API port.
	cbRoutes := http.NewServeMux()
	cbRoutes.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", callbacks.Handler()))
	cbSrv := &http.Server{Addr: cbAddr, Handler: obs.Middleware(cbRoutes), ReadHeaderTimeout: 10 * time.Second}
	if cbAddr != "" {
		go func() {
			slog.Info("function read callbacks listening", "addr", cbAddr)
			if err := cbSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("callback server error", "err", err)
				stop()
			}
		}()
	} else {
		routes.Handle("/internal/function-reads/", cbRoutes)
	}
	srv := &http.Server{Addr: addr, Handler: obs.Handler(httpx.CORS(routes)), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		slog.Info("query-service listening", "addr", addr, "ontology", ontology)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	_ = cbSrv.Shutdown(shut) // after the API: requests that are still running may call functions
	flushCtx, flushCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer flushCancel()
	if err := usageRec.Flush(flushCtx); err != nil {
		slog.Warn("query-service final usage flush failed", "err", err)
	}
}

func fatal(msg string, err error) {
	slog.Error(msg, "err", err)
	os.Exit(1)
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

// searchClient builds the OpenSearch client for TextSearch/SemanticSearch (Spec 4.2); nil
// (both return 501 SEARCH_UNAVAILABLE) when ONTO_SEARCH_URL is unset.
func searchClient() *search.Client {
	url := os.Getenv("ONTO_SEARCH_URL")
	if url == "" {
		return nil
	}
	return &search.Client{URL: url, Username: os.Getenv("ONTO_SEARCH_USERNAME"), Password: os.Getenv("ONTO_SEARCH_PASSWORD"),
		InsecureSkipVerify: os.Getenv("ONTO_SEARCH_INSECURE_SKIP_VERIFY") == "true"}
}

// searchEmbedder builds the Embedder for SemanticSearch; nil (SEARCH_UNAVAILABLE) when
// ONTO_EMBEDDER_URL is unset. Must match the indexer's embedder (same model, same dimension) or
// a query's vector will not be comparable to what was indexed.
func searchEmbedder() search.Embedder {
	url := os.Getenv("ONTO_EMBEDDER_URL")
	if url == "" {
		return nil
	}
	dim := 0
	if v := os.Getenv("ONTO_EMBEDDER_DIMENSIONS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			dim = n
		}
	}
	return &search.OpenAIEmbedder{URL: url, APIKey: os.Getenv("ONTO_EMBEDDER_API_KEY"), Model: os.Getenv("ONTO_EMBEDDER_MODEL"), Dim: dim}
}

func mustSecrets(pool *pgxpool.Pool) *secrets.Provider {
	vaultStore, err := secrets.StoreFromEnv(pool)
	if err != nil {
		fatal("secrets vault configuration", err)
	}
	ext, err := webhook.VaultFromEnv()
	if err != nil {
		fatal("external vault configuration", err)
	}
	var extProv webhook.SecretProvider
	if ext != nil {
		extProv = ext
	}
	return &secrets.Provider{BuiltIn: vaultStore, External: extProv, Consumer: service}
}

func defaultCallbackURL(listenAddr string) string {
	if strings.HasPrefix(listenAddr, ":") {
		return "http://127.0.0.1" + listenAddr
	}
	if strings.HasPrefix(listenAddr, "0.0.0.0:") {
		return "http://127.0.0.1:" + strings.TrimPrefix(listenAddr, "0.0.0.0:")
	}
	return "http://" + listenAddr
}
