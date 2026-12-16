// Command query-service serves object reads (Spec §8.3) with permissions and redaction.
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

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/query"
	queryfuncs "github.com/acme/ontology/internal/query/functions"
	"github.com/acme/ontology/internal/search"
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

	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", "query-service")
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
		go authz.ListenInvalidations(ctx, func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }, visible)
		slog.Info("permission push-down enabled", "maxIds", visible.MaxIDs, "cacheTtl", visible.TTL, "twoPhaseScope", fgaModel != nil)
	}

	var auditGroups []string
	for _, g := range strings.Split(os.Getenv("ONTO_AUDIT_GROUPS"), ",") {
		if g = strings.TrimSpace(g); g != "" {
			auditGroups = append(auditGroups, g)
		}
	}

	store := objstore.New(pool)
	var approverGroups []string
	for _, g := range strings.Split(os.Getenv("ONTO_SCENARIO_APPROVER_GROUPS"), ",") {
		if g = strings.TrimSpace(g); g != "" {
			approverGroups = append(approverGroups, g)
		}
	}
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
				}
			}
		}()
	}

	var webhookHosts []string
	for _, h := range strings.Split(os.Getenv("ONTO_WEBHOOK_ALLOWED_HOSTS"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			webhookHosts = append(webhookHosts, h)
		}
	}
	webhookExec := webhook.NewExecutor(mustSecrets(), webhookHosts)
	runtimes, callbacks := mustRuntimes()

	qFuncs := query.NewQueryFunctionRegistry()
	queryfuncs.Register(qFuncs)

	h := &query.Handler{
		Service: &query.Service{
			Ontologies:     reg,
			Store:          store,
			Authz:          az,
			Clearances:     clearances,
			Visible:        visible,
			FGAModel:       fgaModel,
			DirectTuples:   directTuples,
			AuditGroups:    auditGroups,
			ApproverGroups: approverGroups,
			ObjectSets:     &query.PGObjectSetStore{DB: pool},
			OpenSearch:     searchClient(),
			Embedder:       searchEmbedder(),
			Attachments:    attMgr,
			Scenarios:      &objstore.PGScenarioStore{DB: pool},
			Functions:      qFuncs,
			Runtimes:       runtimes,
			Webhooks:       webhookExec,
		},
		Ontology:          ontology,
		AllowedOntologies: reg.AllowedMap(),
		AllowAnyOntology:  reg.AllowAny(),
		Auth:              authn,
	}
	routes := http.NewServeMux()
	routes.Handle("/", h.Routes())
	if callbacks != nil {
		callbacks.Webhooks = webhookExec
		h.ConfigureOSDKCallbacks(callbacks)
		routes.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", callbacks.Handler()))
	}
	srv := &http.Server{Addr: addr, Handler: obs.Handler(routes), ReadHeaderTimeout: 10 * time.Second}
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

func mustSecrets() webhook.SecretProvider {
	v, err := webhook.VaultFromEnv()
	if err != nil {
		fatal("vault configuration", err)
	}
	if v == nil {
		return webhook.Secrets{}
	}
	return webhook.Secrets{Vault: v}
}

func mustRuntimes() (map[string]*action.RemoteRuntime, *action.FunctionCallbacks) {
	urls, err := action.ParseRuntimes(os.Getenv("ONTO_FUNCTION_RUNTIMES"))
	if err != nil {
		fatal("ONTO_FUNCTION_RUNTIMES", err)
	}
	if len(urls) == 0 {
		return nil, nil
	}
	cb := action.NewFunctionCallbacks()
	out := map[string]*action.RemoteRuntime{}
	cbURL := os.Getenv("ONTO_FUNCTION_CALLBACK_URL")
	for name, u := range urls {
		out[name] = &action.RemoteRuntime{
			Name:        name,
			URL:         u,
			CallbackURL: cbURL,
			Token:       os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN"),
			Timeout:     10 * time.Second,
			Callbacks:   cb,
			Breaker:     &action.CircuitBreaker{Name: name},
		}
	}
	return out, cb
}
