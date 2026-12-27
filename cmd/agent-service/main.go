// Command agent-service runs the unified AI Agent Runtime HTTP & SSE API (:8086).
// It orchestrates persistent multi-turn agent sessions across web/enterprise-workbench,
// web/console, and cmd/onto-agent CLI, enforcing caller OpenFGA permissions, D01 L1-L4
// data classification guards, CoW Scenario staging, cross-role approvals, and subagents.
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
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	actionwf "github.com/acme/ontology/internal/action/workflow"
	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/agent/temporalwf"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/platform/obs/obstemporal"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

const service = "agent-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)

	addr := envOr("ONTO_AGENT_ADDR", envOr("ONTO_SERVER_ADDR", ":8086"))
	ontology := envOr("ONTO_ONTOLOGY", "enterprise_agent")
	allowedOnts, allowAnyOnt := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), ontology)
	if len(allowedOnts) > 0 && os.Getenv("ONTO_ONTOLOGY") == "" {
		ontology = allowedOnts[0]
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, service))
	obs.StartMetricsServer(ctx)

	authn, _, err := auth.FromEnv(ctx)
	if err != nil {
		slog.Error("authentication setup", "err", err)
		os.Exit(1)
	}

	var store agent.Store
	var secProv *secrets.Provider
	var notifySvc *notify.Service
	router := agent.NewProviderRouterFromEnv()
	egressStore := secrets.EgressStoreFromEnv(nil, router.ServiceURLs()...)
	dsn := strings.TrimSpace(os.Getenv("ONTO_DB_DSN"))
	if dsn != "" {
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
		store = agent.NewPGStore(pool)
		vaultStore, verr := secrets.StoreFromEnv(pool)
		if verr != nil {
			slog.Error("secrets vault configuration", "err", verr)
			os.Exit(1)
		}
		secProv = &secrets.Provider{BuiltIn: vaultStore, Consumer: service}
		egressStore.Pool = pool
		notifySvc = notify.NewService(notify.NewPGStore(pool), notify.NewPGIAMRecipientResolver(pool), secProv, egressStore)
	} else {
		slog.Warn("ONTO_DB_DSN is empty: agent-service running with ephemeral in-memory store")
		store = agent.NewMemoryStore()
	}

	omsURL := envOr("ONTO_OMS_URL", "http://127.0.0.1:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", service)
	reg := omsclient.NewRegistry(ontology, allowedOnts, allowAnyOnt, 3, func(ont string) omsclient.Loader {
		loader := omsclient.NewHTTPLoader(omsURL, ont)
		loader.Token = omsToken
		loader.Actor = omsActor
		return loader
	}, nil)
	if dsn != "" {
		go oms.ListenAllVersions(ctx, func(c context.Context) (*pgx.Conn, error) { return pgx.Connect(c, dsn) }, reg.OnVersionChange)
	}
	for _, ont := range allowedOnts {
		_, _ = reg.CacheFor(ont)
	}

	workspaceRoot := strings.TrimSpace(os.Getenv("ONTO_AGENT_WORKSPACE"))
	if workspaceRoot == "" {
		workspaceRoot, _ = os.Getwd()
	}

	if p := router.Anthropic; p != nil {
		p.EgressCheck, p.HTTPClient = egressStore.AllowURL, egressStore.Client(0)
		if secProv != nil {
			p.SecretResolver = secProv.ResolveValue
		}
	}
	if p := router.OpenAI; p != nil {
		p.EgressCheck, p.HTTPClient = egressStore.AllowURL, egressStore.Client(0)
		if secProv != nil {
			p.SecretResolver = secProv.ResolveValue
		}
	}
	rt := agent.NewRuntime(store, reg, router, agent.RuntimeConfig{
		QueryURL:          envOr("ONTO_QUERY_URL", "http://127.0.0.1:8082"),
		ActionURL:         envOr("ONTO_ACTION_URL", "http://127.0.0.1:8081"),
		WorkbenchURL:      envOr("ONTO_WORKBENCH_URL", "http://127.0.0.1:8085"),
		ServiceToken:      strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN")),
		WorkspaceRoot:     workspaceRoot,
		MaxTurns:          envInt("ONTO_AGENT_MAX_TURNS", 15),
		MaxCostCNY:        envFloat("ONTO_AGENT_MAX_COST_CNY", 20.0),
		AllowDevWorkspace: os.Getenv("ONTO_AGENT_DEV_ENABLED") == "true",
		RequireTemporal:   true,
		AdminGroups:       auth.SplitList(os.Getenv("ONTO_AGENT_ADMIN_GROUPS")),
	})

	rt.RequesterTokens = auth.RequesterTokensFromEnv()
	rt.TenantPolicy = auth.RuntimePolicyOf(authn)
	rt.Notify = notifySvc
	if secProv != nil {
		rt.Embedder = media.NewEmbedderRouterFromEnv(secProv)
	}

	if extraSkills := strings.TrimSpace(os.Getenv("ONTO_AGENT_SKILLS_DIRS")); extraSkills != "" {
		dirs := append([]string{".ontology/skills", "examples/*/skills"}, strings.Split(extraSkills, ",")...)
		rt.Skills = agent.NewSkillRegistry(dirs...)
	}
	if mcpRaw := strings.TrimSpace(os.Getenv("ONTO_AGENT_MCP_SERVERS")); mcpRaw != "" {
		servers := agent.ParseExternalMCPServers(mcpRaw)
		var resolve func(string) (string, error)
		if secProv != nil {
			resolve = func(raw string) (string, error) { return secProv.ResolveValue(ctx, raw) }
		}
		tokens, err := agent.ParseExternalMCPTokens(os.Getenv("ONTO_AGENT_MCP_TOKENS"), resolve)
		if err != nil {
			slog.Error("ONTO_AGENT_MCP_TOKENS", "err", err)
			os.Exit(1)
		}
		for i := range servers {
			servers[i].Token = tokens[servers[i].Name]
		}
		rt.ExternalMCP = agent.NewExternalMCPManager(servers)
		go rt.ExternalMCP.Discover(ctx)
	}

	// Connect Temporal client and host the durable "agent-workflows" worker inside agent-service.
	if temporalHP := strings.TrimSpace(os.Getenv("ONTO_TEMPORAL_HOSTPORT")); temporalHP != "" {
		interceptors, err := obstemporal.ClientInterceptors()
		if err != nil {
			slog.Error("temporal tracing interceptors", "err", err)
			os.Exit(1)
		}
		var tc client.Client
		for attempt := 1; attempt <= 15; attempt++ {
			tc, err = client.Dial(client.Options{
				HostPort:           temporalHP,
				Namespace:          envOr("ONTO_TEMPORAL_NAMESPACE", "default"),
				Interceptors:       interceptors,
				ContextPropagators: actionwf.ContextPropagators(),
			})
			if err == nil {
				break
			}
			slog.Warn("waiting for Temporal server", "hostPort", temporalHP, "attempt", attempt, "err", err)
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			slog.Error("connect temporal", "hostPort", temporalHP, "err", err)
			os.Exit(1)
		}
		defer tc.Close()

		rt.WorkflowRunner = temporalwf.NewDispatcher(tc)
		w := worker.New(tc, temporalwf.TaskQueue, worker.Options{})
		w.RegisterWorkflow(temporalwf.AgentDAGWorkflow)
		w.RegisterActivity(&temporalwf.Activities{Runtime: rt})
		if err := w.Start(); err != nil {
			slog.Error("start agent temporal worker", "err", err)
			os.Exit(1)
		}
		defer w.Stop()
		slog.Info("agent temporal worker started", "taskQueue", temporalwf.TaskQueue, "hostPort", temporalHP)
	} else {
		slog.Warn("ONTO_TEMPORAL_HOSTPORT is empty: durable Agent Workflows will return 503 TEMPORAL_NOT_CONFIGURED")
	}

	h := &agent.Handler{Runtime: rt, Auth: authn}
	srv := &http.Server{
		Addr:              addr,
		Handler:           obs.Handler(httpx.CORS(h.Routes())),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		slog.Info("agent-service listening", "addr", addr, "ontologies", allowedOnts, "devWorkspace", rt.Workspace != nil)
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
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return d
}

func envInt(k string, d int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return d
}

func envFloat(k string, d float64) float64 {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return f
		}
	}
	return d
}
