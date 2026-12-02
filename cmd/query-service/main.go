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
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/search"
)

const service = "query-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)

	addr := envOr("ONTO_SERVER_ADDR", ":8082")
	dsn := mustEnv("ONTO_DB_DSN")
	ontology := envOr("ONTO_ONTOLOGY", "mro")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, service))
	obs.StartMetricsServer(ctx)

	pool, err := obs.NewPool(ctx, dsn)
	if err != nil {
		fatal("connect db", err)
	}
	defer pool.Close()

	loader := omsclient.NewHTTPLoader(envOr("ONTO_OMS_URL", "http://localhost:8080"), ontology)
	loader.Token = os.Getenv("ONTO_OMS_TOKEN")
	loader.Actor = envOr("ONTO_OMS_ACTOR", "query-service")
	cache := omsclient.New(loader, 3)
	go oms.ListenVersions(ctx, func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }, ontology, cache)

	authn, _, err := auth.FromEnv(ctx)
	if err != nil {
		fatal("authentication setup", err)
	}
	clearances, err := authz.ParseClearances(os.Getenv("ONTO_CLEARANCE_GROUPS"))
	if err != nil {
		fatal("ONTO_CLEARANCE_GROUPS", err)
	}
	var az authz.Authorizer
	switch {
	case os.Getenv("ONTO_FGA_URL") != "":
		az = authz.NewOpenFGA(os.Getenv("ONTO_FGA_URL"), mustEnv("ONTO_FGA_STORE_ID"), os.Getenv("ONTO_FGA_MODEL_ID"))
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
		slog.Info("permission push-down enabled", "maxIds", visible.MaxIDs, "cacheTtl", visible.TTL)
	}

	h := &query.Handler{
		Service: &query.Service{Ontologies: cache, Store: objstore.New(pool), Authz: az, Clearances: clearances,
			Visible: visible, OpenSearch: searchClient(), Embedder: searchEmbedder()},
		Ontology: ontology,
		Auth:     authn,
	}
	srv := &http.Server{Addr: addr, Handler: obs.Handler(h.Routes()), ReadHeaderTimeout: 10 * time.Second}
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
