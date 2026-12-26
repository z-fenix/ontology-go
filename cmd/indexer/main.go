// Command indexer syncs datasource rows into the ontology's object tables (Spec §5), for every active organization.
//
//	indexer                    run continuously (poll every ONTO_INDEXER_INTERVAL, default 30s)
//	indexer --once             one round, then exit (cron / CI)
//	indexer --once --full      force full snapshots (catches hard deletes)
//	indexer --org acme         only for one organization
//	indexer --force            allow a full sync to delete more than half of a type; for the default organization only,
//	                           unless --org names another one
//
// Any number of replicas may run. One of them synchronizes an ontology; another takes over when it stops, at once, or
// when nothing was heard of it for ONTO_LEASE_TTL (default 30s). --once waits for the round under way to end.
//
// The ontologies of ONTO_ONTOLOGIES (or ONTO_ONTOLOGY) are read from OMS: all of them for the default organization, for
// the others those that they own or that are shared with them.
//
// The default organization reads the sources of the deployment, ONTO_SOURCE_<CONNECTOR>_DSN (connector name upper-cased),
// e.g. ONTO_SOURCE_MRO_DB_DSN for connector "mro_db" (or sources.mro_db.dsn in the config file). Every other organization
// reads only what it has configured itself: the secret that the connector's dsnRef names, within its egress policy.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/lease"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const service = "indexer"

// organizationRefresh is how long it takes until a new organization is served, or a disabled one no longer is.
const organizationRefresh = 30 * time.Second

type options struct {
	once, full, force bool
	org               string
}

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	var opt options
	flag.BoolVar(&opt.once, "once", false, "run one sync round and exit")
	flag.BoolVar(&opt.full, "full", false, "force full snapshots in this run (with --once)")
	flag.BoolVar(&opt.force, "force", false, "disable the mass-delete guard, for the organization of --org or else the default one")
	flag.StringVar(&opt.org, "org", "", "serve this organization only")
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	if err := run(opt); err != nil {
		slog.Error("indexer", "err", err)
		os.Exit(1)
	}
}

func run(opt options) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdown, err := obs.Setup(ctx, service)
	if err != nil {
		return err
	}
	defer obs.Flush(shutdown)
	if !opt.once {
		obs.StartMetricsServer(ctx)
	}

	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		return fmt.Errorf("ONTO_DB_DSN is required")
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
	// The sources of other organizations are not the operator's. One that hangs keeps a connection busy, which must
	// not be one that the default organization needs.
	orgPool, err := obs.NewWorkerPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer orgPool.Close()
	leasePool, err := obs.NewWorkerPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer leasePool.Close()
	leases := lease.New(leasePool, service, envDuration("ONTO_LEASE_TTL", lease.DefaultTTL))
	vault, err := secrets.StoreFromEnv(orgPool)
	if err != nil {
		return fmt.Errorf("secrets vault: %w", err)
	}

	defaultOnt := envOr("ONTO_ONTOLOGY", "mro")
	ontologies, _ := omsclient.ParseOntologyList(os.Getenv("ONTO_ONTOLOGIES"), defaultOnt)
	if len(ontologies) == 0 {
		ontologies = []string{defaultOnt}
	}
	scopes := func(ctx context.Context) ([]tenant.Scope, error) {
		all, err := tenant.Scopes(ctx, pool, ontologies)
		if opt.org != "" {
			all = slices.DeleteFunc(all, func(sc tenant.Scope) bool { return sc.Org != opt.org })
		}
		return all, err
	}
	searchURL := os.Getenv("ONTO_SEARCH_URL")
	indexerFor := func(sc tenant.Scope) *indexer.Indexer {
		ix := &indexer.Indexer{DB: pool, Force: opt.force && sc.Org == cmp.Or(opt.org, tenant.DefaultOrgID),
			Connections:   &indexer.Connections{Addresses: indexer.OperatorAddresses{}},
			FullInterval:  envDuration("ONTO_INDEXER_FULL_INTERVAL", indexer.DefaultFullInterval),
			FullBatchSize: envInt("ONTO_INDEXER_FULL_BATCH_SIZE", indexer.DefaultFullBatchSize),

			WriteConcurrency:    envInt("ONTO_INDEXER_WRITE_CONCURRENCY", indexer.DefaultWriteConcurrency),
			MaxWriteConcurrency: envInt("ONTO_INDEXER_MAX_WRITE_CONCURRENCY", 0)}
		if sc.Org != tenant.DefaultOrgID {
			ix.DB = orgPool
			ix.Connections.Addresses = indexer.OrganizationAddresses{Secrets: vault, Egress: secrets.EgressStoreFromEnv(orgPool)}
		}
		ix.Store = objstore.New(ix.DB)
		if vault != nil {
			ix.Store.CipherSealer = vault.SealCipherEnvelopeOnly
		}
		if searchURL != "" {
			ix.Search = &searchAdapter{searchSink(searchURL, ix.DB)}
		}
		return ix
	}
	// Every organization has its own cache: its own and a shared ontology may have the same name.
	cacheFor := func(ontology string) *omsclient.Cache {
		loader := omsclient.NewHTTPLoader(envOr("ONTO_OMS_URL", "http://localhost:8080"), ontology)
		loader.Token = os.Getenv("ONTO_OMS_TOKEN")
		loader.Actor = envOr("ONTO_OMS_ACTOR", "indexer")
		return omsclient.New(loader, 2)
	}

	if opt.once {
		all, err := scopes(ctx)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return fmt.Errorf("organization %q has none of the ontologies %s, or is not active", opt.org, strings.Join(ontologies, ", "))
		}
		return syncOnce(ctx, leases, all, opt.full, indexerFor, func(sc tenant.Scope) omsclient.Provider { return cacheFor(sc.Ontology) })
	}

	interval := envDuration("ONTO_INDEXER_INTERVAL", 30*time.Second)
	slog.Info("indexer started", "interval", interval, "ontologies", ontologies, "replica", leases.Holder)
	tenant.RunScopes(ctx, organizationRefresh, scopes, func(ctx context.Context, sc tenant.Scope) {
		leases.Run(ctx, sc.Ontology, func(ctx context.Context) {
			ix := indexerFor(sc)
			defer metrics.ForgetIndexer(sc.Org, sc.Ontology)
			defer ix.Connections.Close()
			ix.Run(ctx, interval, cacheFor(sc.Ontology).Active)
		})
	})
	return nil
}

// syncOnce runs one round for every scope and prints what it did. It returns the first error after the last round.
func syncOnce(ctx context.Context, leases *lease.Leases, scopes []tenant.Scope, full bool, indexerFor func(tenant.Scope) *indexer.Indexer, ontologyFor func(tenant.Scope) omsclient.Provider) error {
	results, failed := []indexer.Result{}, error(nil)
	for _, sc := range scopes {
		ix := indexerFor(sc)
		err := leases.Once(sc.Context(ctx), sc.Ontology, func(ctx context.Context) error {
			ont, err := ontologyFor(sc).Active(ctx)
			if err != nil {
				return fmt.Errorf("load it from OMS: %w", err)
			}
			results = append(results, ix.SyncAll(ctx, ont, full)...)
			return ctx.Err()
		})
		ix.Connections.Close()
		if err != nil {
			failed = cmp.Or(failed, fmt.Errorf("ontology %s of organization %s: %w", sc.Ontology, sc.Org, err))
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(results)
	for _, r := range results {
		if r.Error != "" {
			failed = cmp.Or(failed, fmt.Errorf("%s of %s failed: %s", r.Source, r.Ontology, r.Error))
		}
	}
	return failed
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

func envInt(k string, d int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return d
}

// searchAdapter satisfies indexer.SearchSyncer with a *search.Sink: kept here, not in
// internal/indexer, so that package does not need to import internal/search.
type searchAdapter struct{ sink *search.Sink }

func (a *searchAdapter) SyncAll(ctx context.Context, ont *spec.CompiledOntology) []indexer.SearchSyncResult {
	res := a.sink.SyncAll(ctx, ont)
	out := make([]indexer.SearchSyncResult, len(res))
	for i, r := range res {
		out[i] = indexer.SearchSyncResult{ObjectType: r.ObjectType, Indexed: r.Indexed, Deleted: r.Deleted, Error: r.Error}
	}
	return out
}

// searchSink builds the OpenSearch sink from ONTO_SEARCH_URL and the ONTO_EMBEDDER_* trio. See internal/search's
// package doc for what gets indexed (object types with search.enabled: true).
func searchSink(url string, pool *pgxpool.Pool) *search.Sink {
	client := &search.Client{URL: url, Username: os.Getenv("ONTO_SEARCH_USERNAME"), Password: os.Getenv("ONTO_SEARCH_PASSWORD"),
		InsecureSkipVerify: os.Getenv("ONTO_SEARCH_INSECURE_SKIP_VERIFY") == "true"}
	sink := &search.Sink{DB: pool, Client: client}
	if attMgr := attachment.FromEnv(pool); attMgr != nil {
		sink.Attachments = &attachment.TextExtractor{
			Store:        attMgr.Store,
			Blobs:        attMgr.Blobs,
			ExtractorURL: attMgr.ExtractorURL,
			APIKey:       attMgr.ExtractorKey,
		}
	}
	if embURL := os.Getenv("ONTO_EMBEDDER_URL"); embURL != "" {
		dim, _ := strconv.Atoi(os.Getenv("ONTO_EMBEDDER_DIMENSIONS"))
		sink.Embedder = &search.OpenAIEmbedder{URL: embURL, APIKey: os.Getenv("ONTO_EMBEDDER_API_KEY"),
			Model: os.Getenv("ONTO_EMBEDDER_MODEL"), Dim: dim}
		slog.Info("search indexing enabled", "url", url, "embedder", embURL)
	} else {
		slog.Info("search indexing enabled without an embedder; vector(N)+derivedFrom properties will not be indexed", "url", url)
	}
	return sink
}
