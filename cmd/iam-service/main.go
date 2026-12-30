package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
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
		seedDemo   = flag.Bool("seed", os.Getenv("ONTO_IAM_SEED_DEFAULTS") == "true", "idempotently seed the demonstration organization, users, roles, applications, and OpenFGA tuples (development only)")
		demoPass   = flag.String("demo-password", os.Getenv("ONTO_IAM_DEMO_PASSWORD"), "password of the seeded demo accounts; required with -seed")
		demoLogin  = flag.Bool("demo-login", os.Getenv("ONTO_IAM_DEMO_LOGIN") == "true", "allow password-free demo login for organizations that also enable it (development only)")
		adminName  = flag.String("bootstrap-admin", os.Getenv("ONTO_IAM_BOOTSTRAP_ADMIN"), "username of the first administrator, created when no administrator exists")
		consoleURL = flag.String("console-url", os.Getenv("ONTO_IAM_CONSOLE_URL"), "browser URL of the platform console, registered as its OAuth redirect")
	)
	flag.Parse()
	config.MustLoad(serviceName, *cfgPath)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, serviceName))
	obs.StartMetricsServer(ctx)

	if strings.TrimSpace(*dsn) == "" {
		slog.Error("ONTO_DB_DSN is required")
		os.Exit(1)
	}
	masterKey, err := iam.LoadOrInitMasterKey(os.Getenv("ONTO_IAM_MASTER_KEY"), *devAutoKey, *devKeyPath)
	if err != nil {
		slog.Error("IAM master key initialization failed", "err", err)
		os.Exit(1)
	}
	prevKeys, err := iam.ParsePreviousKeys(os.Getenv("ONTO_IAM_MASTER_KEY_PREVIOUS"))
	if err != nil {
		slog.Error("IAM previous master key parsing failed", "err", err)
		os.Exit(1)
	}
	kmsWrapper, err := crypto.NewKMSFromEnv()
	if err != nil {
		slog.Error("KMS envelope provider initialization failed", "err", err)
		os.Exit(1)
	}
	fallbackKMS, err := crypto.NewFallbackKMSFromEnv()
	if err != nil {
		slog.Error("fallback KMS provider initialization failed", "err", err)
		os.Exit(1)
	}
	box, err := iam.NewSecretBoxWithPrevious(masterKey, prevKeys)
	if err != nil {
		slog.Error("IAM secret box init failed", "err", err)
		os.Exit(1)
	}
	box.SetKMS(kmsWrapper)
	box.SetFallbackKMS(fallbackKMS)
	if kmsWrapper != nil {
		slog.Info("IAM envelope KMS active", "provider", kmsWrapper.Provider(), "keyId", kmsWrapper.KeyID())
	}
	if len(prevKeys) > 0 {
		slog.Info("IAM master key rotation keyring active", "previousKeys", len(prevKeys))
	}

	pool, err := obs.NewPool(ctx, *dsn)
	if err != nil {
		slog.Error("postgres connect failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		slog.Error("database roles", "err", err)
		os.Exit(1)
	}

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
	svc.Notify = notify.NewService(notify.NewPGStore(pool), notify.NewPGIAMRecipientResolver(pool), nil, nil)
	if archiveBlobs := audit.ArchiveBlobsFromEnv(); archiveBlobs != nil {
		svc.Archiver = &audit.Archiver{
			Pool:     pool,
			Blobs:    archiveBlobs,
			OnMetric: metrics.ObserveAuditArchive,
		}
		slog.Info("audit cold-archive storage enabled", "bucket", archiveBlobs.Bucket, "endpoint", archiveBlobs.Endpoint)
	} else {
		svc.Archiver = &audit.Archiver{Pool: pool, OnMetric: metrics.ObserveAuditArchive}
	}
	secretProv, err := secrets.ProviderFromEnv(pool, serviceName)
	if err != nil {
		slog.Error("secrets provider init failed", "err", err)
		os.Exit(1)
	}
	egressStore := secrets.EgressStoreFromEnv(pool)
	svc.SIEM = &audit.SIEMManager{
		Pool:       pool,
		Secrets:    secretProv,
		Egress:     egressStore,
		OnDelivery: metrics.ObserveAuditSIEMDelivery,
		OnLag:      metrics.SetAuditSIEMLag,
	}
	svc.DemoEnabled = *demoLogin
	if svc.TrustedProxies, err = iam.ParseTrustedProxies(os.Getenv("ONTO_IAM_TRUSTED_PROXIES")); err != nil {
		slog.Error("ONTO_IAM_TRUSTED_PROXIES", "err", err)
		os.Exit(1)
	}
	svc.ServiceToken = strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN"))
	if n := len(svc.ServiceToken); n == 0 {
		slog.Error("ONTO_IAM_SERVICE_TOKEN is not set: platform services cannot read revocations and clearances and will refuse to start")
	} else if n < 32 {
		slog.Error("ONTO_IAM_SERVICE_TOKEN must have at least 32 characters")
		os.Exit(1)
	}

	if svc.DemoEnabled {
		slog.Warn("password-free demo login is enabled; anyone who can reach this service can sign in as any account of a demo organization")
	}

	if *seedDemo {
		if err := svc.SeedDefaults(ctx, *demoPass); err != nil {
			slog.Error("iam seed failed", "err", err)
			os.Exit(1)
		}
	} else {
		// The password is read from the environment only, so it never shows in the process list.
		created, err := svc.BootstrapAdmin(ctx, iam.BootstrapOptions{
			Username:   *adminName,
			Password:   os.Getenv("ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD"),
			ConsoleURL: *consoleURL,
		})
		switch {
		case errors.Is(err, iam.ErrNoAdministrator):
			slog.Error("no administrator exists, so nobody can sign in: set ONTO_IAM_BOOTSTRAP_ADMIN and ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD and restart")
		case err != nil:
			slog.Error("administrator bootstrap failed", "err", err)
			os.Exit(1)
		case created:
			slog.Info("first administrator created; remove ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD from the deployment after changing the password", "username", *adminName)
		}
		if leaked, err := svc.PublishedCredentialsInUse(ctx); err != nil {
			slog.Error("check for published demo credentials", "err", err)
		} else if len(leaked) > 0 {
			slog.Error("these accounts and clients still use credentials published with the demo data; reset or disable them", "ids", leaked)
		}
	}
	if added, err := svc.RegisterConsole(ctx, *consoleURL); err != nil {
		slog.Error("registration of the console's address failed", "err", err)
		os.Exit(1)
	} else if added {
		slog.Info("users can sign in to the console at its configured address", "consoleUrl", *consoleURL)
	}
	rollout, err := iam.ParseConsoleRolloutFromEnv()
	if err != nil {
		slog.Error("console rollout configuration invalid", "err", err)
		os.Exit(1)
	}
	go svc.StartJITExpirySweeper(ctx, 15*time.Second)
	go svc.StartExpiringGrantsSweeper(ctx, 30*time.Second)
	go svc.KeepOpenFGAUpdated(ctx, 5*time.Second, time.Minute)
	go func() {
		svc.KeepSeparatingOrganizationNames(ctx, 30*time.Second)
		go func() {
			// During the upgrade an iam-service of a former version may have been running until now.
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Minute):
				svc.KeepSeparatingOrganizationNames(ctx, 30*time.Second)
			}
		}()
		svc.KeepReplacingServiceAccountTuples(ctx, 30*time.Second)
		svc.LogUnrecordedTuples(ctx) // the former tuples of service accounts would be among them
	}()

	h := iam.NewHandler(svc)
	h.Rollout = rollout
	srv := &http.Server{
		Addr:              *addr,
		Handler:           obs.Handler(httpx.CORS(h.Routes())),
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
