// Command mcp-server exposes the ontology to AI agents over MCP (revision 2026-07-28,
// stateless Streamable HTTP at /mcp). It holds no data access of its own: every tool call is
// forwarded to query-service / action-service with the caller's credentials.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
)

var version = "dev"

const service = "mcp-server"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	obs.Version = version

	addr := envOr("ONTO_SERVER_ADDR", "127.0.0.1:8083") // spec: bind to localhost when run locally
	ontology := envOr("ONTO_ONTOLOGY", "mro")
	allowedOnts, allowAnyOnt := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), ontology)
	if len(allowedOnts) > 0 && os.Getenv("ONTO_ONTOLOGY") == "" {
		ontology = allowedOnts[0]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, service))
	obs.StartMetricsServer(ctx)

	authn, oauthCfg, exchange, err := authSetup(ctx)
	if err != nil {
		fatal("authentication setup", err)
	}
	secret, err := hex.DecodeString(os.Getenv("ONTO_MCP_CONFIRM_SECRET"))
	if err != nil || len(secret) < 16 {
		slog.Warn("ONTO_MCP_CONFIRM_SECRET is not a hex string of at least 16 bytes; actions that need human confirmation will be refused")
		secret = nil
	}
	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", "mcp-server")
	queryURL := envOr("ONTO_QUERY_URL", "http://localhost:8082")
	actionURL := envOr("ONTO_ACTION_URL", "http://localhost:8081")
	reg := omsclient.NewRegistry(ontology, allowedOnts, allowAnyOnt, 2, func(ont string) omsclient.Loader {
		loader := omsclient.NewHTTPLoader(omsURL, ont)
		loader.Token = omsToken
		loader.Actor = omsActor
		return loader
	}, nil)

	s := &mcp.Server{
		Ontologies: reg,
		Backend: &mcp.Backend{
			QueryURL:  queryURL,
			ActionURL: actionURL,
			Ontology:  ontology,
			Exchange:  exchange,
		},
		BackendFor: func(ont string) *mcp.Backend {
			return &mcp.Backend{
				QueryURL:  queryURL,
				ActionURL: actionURL,
				Ontology:  ont,
				Exchange:  exchange,
			}
		},
		Auth:           authn,
		AllowedOrigins: auth.SplitList(os.Getenv("ONTO_MCP_ALLOWED_ORIGINS")),
		ConfirmSecret:  secret,
		Name:           "ontology-mcp",
		Version:        version,
		OAuth:          oauthCfg,
		Listen: mcp.ListenConfig{
			PollInterval: envDuration("ONTO_MCP_POLL_INTERVAL", 10*time.Second),
			MaxDuration:  envDuration("ONTO_MCP_LISTEN_MAX", 30*time.Minute),
			MaxResources: envInt("ONTO_MCP_MAX_SUBSCRIPTIONS", 100),
		},
	}
	if dsn := os.Getenv("ONTO_DB_DSN"); dsn != "" {
		if pool, perr := pgxpool.New(ctx, dsn); perr != nil {
			slog.Warn("mcp-server: failed to initialize subscription pool; using in-memory fallback", "err", perr)
		} else {
			defer pool.Close()
			s.Subscriptions = mcp.NewPGSubscriptionStore(pool)
		}
		connectPG := func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }
		go oms.ListenAllVersions(ctx, connectPG, func(ontName string, ver int64) {
			reg.OnVersionChange(ontName, ver)
			s.NotifyVersionChange(ontName, ver)
		})
		go mcp.ListenOutbox(ctx, connectPG, s.NotifyObjectChange)
		go mcp.ListenSubscriptions(ctx, connectPG, s.NotifySubscriptionChange)
	}
	srv := &http.Server{Addr: addr, Handler: obs.Handler(httpx.CORS(s.Routes())), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		slog.Info("mcp-server listening", "addr", addr, "endpoint", "/mcp", "multiOntology", "/api/v1/ontologies/{ont}/mcp", "protocol", mcp.ProtocolVersion)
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

// authSetup builds the authenticator and, when ONTO_MCP_RESOURCE_URL is set, the OAuth protected
// resource configuration (MCP authorization):
//
//	ONTO_MCP_RESOURCE_URL            canonical URI of this server, e.g. https://mcp.example.com/mcp; tokens
//	                                 must be issued for it (aud), instead of ONTO_OIDC_AUDIENCE
//	ONTO_MCP_AUDIENCE                extra accepted audiences (comma-separated)
//	ONTO_MCP_AUTHORIZATION_SERVERS   issuers published in the metadata (default ONTO_OIDC_ISSUER)
//	ONTO_MCP_SCOPES_SUPPORTED        published scopes
//	ONTO_MCP_READ_SCOPES             required for every request
//	ONTO_MCP_WRITE_SCOPES            additionally required for action tools
//	ONTO_MCP_RESOURCE_NAME, ONTO_MCP_RESOURCE_DOCUMENTATION
//
// Backends never receive a token issued for the MCP server unless ONTO_MCP_FORWARD_TOKENS=true:
//
//	ONTO_MCP_TOKEN_EXCHANGE_URL      token endpoint for RFC 8693 token exchange
//	ONTO_MCP_CLIENT_ID, ONTO_MCP_CLIENT_SECRET
//	ONTO_MCP_BACKEND_AUDIENCE        audience requested for the backends (their ONTO_OIDC_AUDIENCE)
//	ONTO_MCP_BACKEND_SCOPE           optional scope requested for the backends
func authSetup(ctx context.Context) (auth.Authenticator, *mcp.OAuthConfig, *mcp.TokenExchange, error) {
	var exchange *mcp.TokenExchange
	if u := os.Getenv("ONTO_MCP_TOKEN_EXCHANGE_URL"); u != "" {
		id := os.Getenv("ONTO_MCP_CLIENT_ID")
		if id == "" {
			return nil, nil, nil, errors.New("ONTO_MCP_TOKEN_EXCHANGE_URL needs ONTO_MCP_CLIENT_ID (and ONTO_MCP_CLIENT_SECRET)")
		}
		exchange = &mcp.TokenExchange{TokenURL: u, ClientID: id, ClientSecret: os.Getenv("ONTO_MCP_CLIENT_SECRET"),
			Audience: os.Getenv("ONTO_MCP_BACKEND_AUDIENCE"), Scope: os.Getenv("ONTO_MCP_BACKEND_SCOPE")}
	}
	resource := os.Getenv("ONTO_MCP_RESOURCE_URL")
	if resource == "" {
		authn, _, err := auth.FromEnv(ctx)
		return authn, nil, exchange, err
	}
	if _, err := mcp.CanonicalResource(resource); err != nil {
		return nil, nil, nil, fmt.Errorf("ONTO_MCP_RESOURCE_URL: %w", err)
	}
	audiences := append(mcp.ResourceAudiences(resource), auth.SplitList(os.Getenv("ONTO_MCP_AUDIENCE"))...)
	authn, dev, err := auth.FromEnvAudiences(ctx, audiences)
	if err != nil {
		return nil, nil, nil, err
	}
	servers := auth.SplitList(os.Getenv("ONTO_MCP_AUTHORIZATION_SERVERS"))
	if len(servers) == 0 && os.Getenv("ONTO_OIDC_ISSUER") != "" {
		servers = []string{os.Getenv("ONTO_OIDC_ISSUER")}
	}
	if len(servers) == 0 {
		if dev {
			slog.Warn("ONTO_MCP_RESOURCE_URL is set but no authorization server is known; protected resource metadata is disabled")
			return authn, nil, exchange, nil
		}
		return nil, nil, nil, errors.New("set ONTO_MCP_AUTHORIZATION_SERVERS (or ONTO_OIDC_ISSUER)")
	}
	cfg := &mcp.OAuthConfig{
		Resource:             resource,
		AuthorizationServers: servers,
		ScopesSupported:      auth.SplitList(os.Getenv("ONTO_MCP_SCOPES_SUPPORTED")),
		ReadScopes:           auth.SplitList(os.Getenv("ONTO_MCP_READ_SCOPES")),
		WriteScopes:          auth.SplitList(os.Getenv("ONTO_MCP_WRITE_SCOPES")),
		ResourceName:         os.Getenv("ONTO_MCP_RESOURCE_NAME"),
		Documentation:        os.Getenv("ONTO_MCP_RESOURCE_DOCUMENTATION"),
	}
	if dev {
		// Development headers carry no scopes.
		cfg.ReadScopes, cfg.WriteScopes = nil, nil
	} else if exchange == nil && os.Getenv("ONTO_MCP_FORWARD_TOKENS") != "true" {
		return nil, nil, nil, errors.New("tokens issued for the MCP server must not be passed to the backends: set " +
			"ONTO_MCP_TOKEN_EXCHANGE_URL (RFC 8693), or ONTO_MCP_FORWARD_TOKENS=true when the backends accept the MCP audience")
	}
	slog.Info("MCP OAuth protected resource", "resource", resource, "metadata", cfg.MetadataURL(), "tokenExchange", exchange != nil)
	return authn, cfg, exchange, nil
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
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return d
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
