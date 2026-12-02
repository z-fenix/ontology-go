// Command graphql-gateway serves a GraphQL API (POST /graphql, GET for queries) generated from the
// active ontology. It holds no data access of its own: resolvers call query-service and
// action-service with the caller's credentials, which enforce permissions as for any other client.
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

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/graphqlgw"
	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
)

var version = "dev"

const service = "graphql-gateway"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	obs.Version = version

	addr := envOr("ONTO_SERVER_ADDR", ":8084")
	ontology := envOr("ONTO_ONTOLOGY", "mro")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, service))
	obs.StartMetricsServer(ctx)

	// The gateway authenticates too, to reject anonymous requests before any backend call; the
	// backends verify the forwarded token again (same audience, or ONTO_OIDC_AUDIENCE lists both).
	authn, _, err := auth.FromEnv(ctx)
	if err != nil {
		slog.Error("authentication setup", "err", err)
		os.Exit(1)
	}
	loader := omsclient.NewHTTPLoader(envOr("ONTO_OMS_URL", "http://localhost:8080"), ontology)
	loader.Token = os.Getenv("ONTO_OMS_TOKEN")
	loader.Actor = envOr("ONTO_OMS_ACTOR", service)

	g := &graphqlgw.Gateway{
		Ontologies: omsclient.New(loader, 2),
		Backend: &mcp.Backend{
			QueryURL:  envOr("ONTO_QUERY_URL", "http://localhost:8082"),
			ActionURL: envOr("ONTO_ACTION_URL", "http://localhost:8081"),
			Ontology:  ontology,
		},
		Auth: authn,
		Limits: graphqlgw.Limits{
			MaxDepth:             envInt("ONTO_GRAPHQL_MAX_DEPTH", 10),
			MaxComplexity:        envInt("ONTO_GRAPHQL_MAX_COMPLEXITY", 5000),
			DefaultPageSize:      envInt("ONTO_GRAPHQL_DEFAULT_PAGE_SIZE", 20),
			DisableIntrospection: os.Getenv("ONTO_GRAPHQL_INTROSPECTION") == "false",
		},
	}
	srv := &http.Server{Addr: addr, Handler: obs.Handler(g.Routes()), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		slog.Info("graphql-gateway listening", "addr", addr, "endpoint", "/graphql", "ontology", ontology)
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

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envInt(k string, d int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return d
}
