// Command fga-sync keeps OpenFGA relationship tuples in line with object data (Spec §8.3).
//
//	fga-sync               run continuously: outbox every ONTO_FGA_SYNC_INTERVAL (default 5s),
//	                       full reconcile every ONTO_FGA_FULL_INTERVAL (default 10m)
//	fga-sync --once        one full reconcile of every authz-bound type, then exit
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const service = "fga-sync"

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
	pool, err := obs.NewPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		slog.Error("database roles", "err", err)
		os.Exit(1)
	}
	omsURL := envOr("ONTO_OMS_URL", "http://localhost:8080")
	omsToken := os.Getenv("ONTO_OMS_TOKEN")
	omsActor := envOr("ONTO_OMS_ACTOR", "fga-sync")
	defaultOnt := envOr("ONTO_ONTOLOGY", "mro")
	allowedOnts, _ := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), defaultOnt)
	if len(allowedOnts) == 0 {
		allowedOnts = []string{defaultOnt}
	}
	writer := authz.NewOpenFGA(fgaURL, store, os.Getenv("ONTO_FGA_MODEL_ID"))
	objStore := objstore.New(pool)

	if once {
		for _, ontName := range allowedOnts {
			loader := omsclient.NewHTTPLoader(omsURL, ontName)
			loader.Token = omsToken
			loader.Actor = omsActor
			cache := omsclient.New(loader, 2)
			s := &authz.FGASync{DB: pool, Store: objStore, Writer: writer}
			ont, err := cache.Active(ctx)
			if err != nil {
				return fmt.Errorf("%s: %w", ontName, err)
			}
			types := make([]string, 0, len(ont.ObjectTypes))
			for name, ot := range ont.ObjectTypes {
				if ot.Authz != nil {
					types = append(types, name)
				}
			}
			sort.Strings(types)
			for _, typ := range types {
				w, d, err := s.FullSync(ctx, ont, typ, 0)
				if err != nil {
					return fmt.Errorf("%s.%s: %w", ontName, typ, err)
				}
				fmt.Printf("%s.%s: %d written, %d deleted\n", ontName, typ, w, d)
			}
		}
		return nil
	}

	var wg sync.WaitGroup
	for _, ontName := range allowedOnts {
		loader := omsclient.NewHTTPLoader(omsURL, ontName)
		loader.Token = omsToken
		loader.Actor = omsActor
		cache := omsclient.New(loader, 2)
		s := &authz.FGASync{DB: pool, Store: objStore, Writer: writer}
		slog.Info("fga-sync runner started", "ontology", ontName)
		wg.Add(1)
		go func(syncer *authz.FGASync, c *omsclient.Cache) {
			defer wg.Done()
			syncer.Run(ctx, envDuration("ONTO_FGA_SYNC_INTERVAL", 5*time.Second), envDuration("ONTO_FGA_FULL_INTERVAL", 10*time.Minute),
				func(ctx context.Context) (*spec.CompiledOntology, error) { return c.Active(ctx) })
		}(s, cache)
	}
	wg.Wait()
	return nil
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
