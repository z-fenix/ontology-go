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
	"github.com/acme/ontology/internal/platform/httpx"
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
	allowedOnts, allowAnyOnt := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), ontology)
	if len(allowedOnts) > 0 && os.Getenv("ONTO_ONTOLOGY") == "" {
		ontology = allowedOnts[0]
	}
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
	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", service)
	queryURL := envOr("ONTO_QUERY_URL", "http://localhost:8082")
	actionURL := envOr("ONTO_ACTION_URL", "http://localhost:8081")
	agentURL := envOr("ONTO_AGENT_URL", "")
	reg := omsclient.NewRegistry(ontology, allowedOnts, allowAnyOnt, 2, func(ont string) omsclient.Loader {
		loader := omsclient.NewHTTPLoader(omsURL, ont)
		loader.Token = omsToken
		loader.Actor = omsActor
		return loader
	}, nil)

	g := &graphqlgw.Gateway{
		Ontologies: reg,
		Backend: &mcp.Backend{
			QueryURL:  queryURL,
			ActionURL: actionURL,
			AgentURL:  agentURL,
			Ontology:  ontology,
		},
		BackendFor: func(ont string) graphqlgw.Backend {
			return &mcp.Backend{
				QueryURL:  queryURL,
				ActionURL: actionURL,
				AgentURL:  agentURL,
				Ontology:  ont,
			}
		},
		Auth: authn,
		Limits: graphqlgw.Limits{
			MaxDepth:             envInt("ONTO_GRAPHQL_MAX_DEPTH", 10),
			MaxComplexity:        envInt("ONTO_GRAPHQL_MAX_COMPLEXITY", 5000),
			DefaultPageSize:      envInt("ONTO_GRAPHQL_DEFAULT_PAGE_SIZE", 20),
			DisableIntrospection: os.Getenv("ONTO_GRAPHQL_INTROSPECTION") == "false",
		},
	}
	srv := &http.Server{Addr: addr, Handler: obs.Handler(httpx.CORS(g.Routes())), ReadHeaderTimeout: 10 * time.Second}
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
