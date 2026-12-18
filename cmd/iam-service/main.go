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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
)

const serviceName = "iam-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	var (
		addr       = flag.String("addr", envDefault("ONTO_IAM_ADDR", "127.0.0.1:8087"), "listen address")
		dsn        = flag.String("dsn", os.Getenv("ONTO_DB_DSN"), "PostgreSQL DSN")
		issuer     = flag.String("issuer", envDefault("ONTO_IAM_ISSUER", "http://127.0.0.1:8087"), "OIDC issuer URL")
		devAutoKey = flag.Bool("dev-auto-key", os.Getenv("ONTO_IAM_DEV_AUTO_KEY") == "true", "auto-generate 0600 local master key when ONTO_IAM_MASTER_KEY is unset (development only)")
		devKeyPath = flag.String("dev-key-path", os.Getenv("ONTO_IAM_DEV_KEY_PATH"), "path for dev auto-generated master key")
		seedDemo   = flag.Bool("seed", envDefault("ONTO_IAM_SEED_DEFAULTS", "true") == "true", "idempotently seed default organization, users, roles, applications, and OpenFGA tuples")
		demoPass   = flag.String("demo-password", envDefault("ONTO_IAM_DEMO_PASSWORD", "Ontology@2026"), "default password for seeded accounts")
		demoLogin  = flag.Bool("demo-login", envDefault("ONTO_IAM_DEMO_LOGIN", "true") == "true", "enable policy-gated demo quick-login")
	)
	flag.Parse()
	config.MustLoad(serviceName, *cfgPath)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, serviceName))

	if strings.TrimSpace(*dsn) == "" {
		slog.Error("ONTO_DB_DSN is required")
		os.Exit(1)
	}
	masterKey, err := iam.LoadOrInitMasterKey(os.Getenv("ONTO_IAM_MASTER_KEY"), *devAutoKey, *devKeyPath)
	if err != nil {
		slog.Error("IAM master key initialization failed", "err", err)
		os.Exit(1)
	}
	box, err := iam.NewSecretBox(masterKey)
	if err != nil {
		slog.Error("IAM secret box init failed", "err", err)
		os.Exit(1)
	}

	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		slog.Error("postgres connect failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	store := iam.NewPGStore(pool)

	var fgaBridge *iam.FGABridge
	if fgaURL := strings.TrimSpace(os.Getenv("ONTO_FGA_URL")); fgaURL != "" {
		fgaClient := authz.NewOpenFGA(fgaURL, strings.TrimSpace(os.Getenv("ONTO_FGA_STORE_ID")), strings.TrimSpace(os.Getenv("ONTO_FGA_MODEL_ID")))
		fgaBridge = &iam.FGABridge{
			Client: fgaClient,
			NotifyTuples: func(nctx context.Context, payload string) {
				_ = store.Notify(nctx, authz.TuplesChannel, payload)
			},
		}
	}

	var audiences []string
	if rawAud := strings.TrimSpace(os.Getenv("ONTO_IAM_AUDIENCES")); rawAud != "" {
		for _, a := range strings.Split(rawAud, ",") {
			if a = strings.TrimSpace(a); a != "" {
				audiences = append(audiences, a)
			}
		}
	}

	svc, err := iam.NewService(ctx, store, box, fgaBridge, *issuer, audiences)
	if err != nil {
		slog.Error("iam service init failed", "err", err)
		os.Exit(1)
	}
	svc.DemoEnabled = *demoLogin

	if *seedDemo {
		if err := svc.SeedDefaults(ctx, *demoPass); err != nil {
			slog.Error("iam seed failed", "err", err)
			os.Exit(1)
		}
	}
	go svc.StartJITExpirySweeper(ctx, 15*time.Second)

	h := iam.NewHandler(svc)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           httpx.CORS(h.Routes()),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	slog.Info("iam-service listening", "addr", *addr, "issuer", svc.Issuer, "fgaEnabled", fgaBridge != nil, "demoLogin", svc.DemoEnabled)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("iam-service exited", "err", err)
		os.Exit(1)
	}
}

func envDefault(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}
