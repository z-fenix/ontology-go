// Command fga-sync keeps OpenFGA relationship tuples in line with object data (Spec §8.3).
//
//	fga-sync               run continuously: outbox every ONTO_FGA_SYNC_INTERVAL (default 5s),
//	                       full reconcile every ONTO_FGA_FULL_INTERVAL (default 10m)
//	fga-sync --once        one full reconcile of every authz-bound type, then exit
//
// It serves every active organization, each with its own ontologies and the shared ones.
//
// Any number of replicas may run. One of them works on an ontology; another takes over when it stops, at once, or when
// nothing was heard of it for ONTO_LEASE_TTL (default 30s). --once waits for the round under way to end.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/lease"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/tenant"
)

const service = "fga-sync"

// organizationRefresh is how long it takes until a new organization is served, or a disabled one no longer is.
const organizationRefresh = 30 * time.Second

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	once := flag.Bool("once", false, "run one full reconcile and exit")
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	if err := run(*once); err != nil {
		slog.Error("fga-sync", "err", err)
		os.Exit(1)
	}
}

func run(once bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdown, err := obs.Setup(ctx, service)
	if err != nil {
		return err
	}
	defer obs.Flush(shutdown)
	if !once {
		obs.StartMetricsServer(ctx)
	}
	dsn, fgaURL, store := os.Getenv("ONTO_DB_DSN"), os.Getenv("ONTO_FGA_URL"), os.Getenv("ONTO_FGA_STORE_ID")
	if dsn == "" || fgaURL == "" || store == "" {
		return fmt.Errorf("ONTO_DB_DSN, ONTO_FGA_URL and ONTO_FGA_STORE_ID are required")
	}
	pool, err := obs.NewWorkerPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		slog.Error("database roles", "err", err)
		os.Exit(1)
	}
	leasePool, err := obs.NewWorkerPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer leasePool.Close()
	leases := lease.New(leasePool, service, envDuration("ONTO_LEASE_TTL", lease.DefaultTTL))
	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", "fga-sync")
	defaultOnt := envOr("ONTO_ONTOLOGY", "mro")
	allowedOnts, _ := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), defaultOnt)
	if len(allowedOnts) == 0 {
		allowedOnts = []string{defaultOnt}
	}
	// Every organization has its own cache: its own and a shared ontology may have the same name.
	cacheFor := func(ontology string) *omsclient.Cache {
		loader := omsclient.NewHTTPLoader(omsURL, ontology)
		loader.Token, loader.Actor = omsToken, omsActor
		return omsclient.New(loader, 2)
	}
	syncer := &authz.FGASync{DB: pool, Store: objstore.New(pool), Writer: authz.NewOpenFGA(fgaURL, store, os.Getenv("ONTO_FGA_MODEL_ID"))}
	scopes := func(ctx context.Context) ([]tenant.Scope, error) { return tenant.Scopes(ctx, pool, allowedOnts) }

	if once {
		all, err := scopes(ctx)
		if err != nil {
			return err
		}
		for _, sc := range all {
			if err := leases.Once(sc.Context(ctx), sc.Ontology, func(ctx context.Context) error {
				return fullSync(ctx, syncer, cacheFor(sc.Ontology), sc)
			}); err != nil {
				return fmt.Errorf("%s: %w", scopeName(sc), err)
			}
		}
		return nil
	}

	tenant.RunScopes(ctx, organizationRefresh, scopes, func(ctx context.Context, sc tenant.Scope) {
		leases.Run(ctx, sc.Ontology, func(ctx context.Context) {
			syncer.Run(ctx, envDuration("ONTO_FGA_SYNC_INTERVAL", 5*time.Second), envDuration("ONTO_FGA_FULL_INTERVAL", 10*time.Minute),
				cacheFor(sc.Ontology).Active)
		})
	})
	return nil
}

// fullSync reconciles every authz-bound type of one scope once.
func fullSync(ctx context.Context, s *authz.FGASync, cache *omsclient.Cache, sc tenant.Scope) error {
	ont, err := cache.Active(ctx)
	if err != nil {
		return err
	}
	for _, typ := range slices.Sorted(maps.Keys(ont.ObjectTypes)) {
		if ont.ObjectTypes[typ].Authz == nil {
			continue
		}
		w, d, err := s.FullSync(ctx, ont, typ, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", typ, err)
		}
		fmt.Printf("%s.%s: %d written, %d deleted\n", scopeName(sc), typ, w, d)
	}
	return nil
}

// scopeName names an ontology, with its organization unless that is the default one.
func scopeName(sc tenant.Scope) string {
	if sc.Org == tenant.DefaultOrgID {
		return sc.Ontology
	}
	return sc.Org + "/" + sc.Ontology
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envDuration(k string, d time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if p, err := time.ParseDuration(v); err == nil {
			return p
		}
	}
	return d
}
