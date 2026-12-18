// Command indexer syncs datasource rows into the ontology's object tables (Spec §5).
//
//	indexer                    run continuously (poll every ONTO_INDEXER_INTERVAL, default 30s)
//	indexer --once             one round, then exit (cron / CI)
//	indexer --once --full      force full snapshots (catches hard deletes)
//	indexer --force            allow a full sync to delete more than half of a type
//
// Source connections come from ONTO_SOURCE_<CONNECTOR>_DSN (connector name upper-cased),
// e.g. ONTO_SOURCE_MRO_DB_DSN for connector "mro_db" (or sources.mro_db.dsn in the config file).
// The ontology is read from OMS.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const service = "indexer"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	once := flag.Bool("once", false, "run one sync round and exit")
	full := flag.Bool("full", false, "force full snapshots in this run")
	force := flag.Bool("force", false, "disable the mass-delete guard")
	flag.Parse()
	config.MustLoad(service, *cfgPath)
	if err := run(*once, *full, *force); err != nil {
		slog.Error("indexer", "err", err)
		os.Exit(1)
	}
}

func run(once, full, force bool) error {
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

	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		return fmt.Errorf("ONTO_DB_DSN is required")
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

	loader := omsclient.NewHTTPLoader(envOr("ONTO_OMS_URL", "http://localhost:8080"), envOr("ONTO_ONTOLOGY", "mro"))
	loader.Token = os.Getenv("ONTO_OMS_TOKEN")
	loader.Actor = envOr("ONTO_OMS_ACTOR", "indexer")
	cache := omsclient.New(loader, 2)

	ont, err := cache.Active(ctx)
	if err != nil {
		return fmt.Errorf("load ontology from OMS: %w", err)
	}
	sources, rowSources, kafkaSources, closeSources, err := openSources(ctx, ont)
	if err != nil {
		return err
	}
	defer closeSources()

	ix := &indexer.Indexer{DB: pool, Store: objstore.New(pool), Sources: sources, RowSources: rowSources, Kafka: kafkaSources, Force: force,
		FullInterval: envDuration("ONTO_INDEXER_FULL_INTERVAL", indexer.DefaultFullInterval)}
	if sink := mustSearchSink(pool); sink != nil {
		ix.Search = &searchAdapter{sink}
	}

	if once {
		results := ix.SyncAll(ctx, ont, full)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
		for _, r := range results {
			if r.Error != "" {
				return fmt.Errorf("%s failed: %s", r.Source, r.Error)
			}
		}
		return nil
	}
	interval := envDuration("ONTO_INDEXER_INTERVAL", 30*time.Second)
	slog.Info("indexer started", "interval", interval, "ontology", ont.APIName)
	ix.Run(ctx, interval, func(ctx context.Context) (*spec.CompiledOntology, error) { return cache.Active(ctx) })
	return nil
}

func openSources(ctx context.Context, ont *spec.CompiledOntology) (map[string]indexer.Querier, map[string]indexer.RowSource, map[string]*indexer.KafkaSource, func(), error) {
	pgOut := map[string]indexer.Querier{}
	rowOut := map[string]indexer.RowSource{}
	kafkaOut := map[string]*indexer.KafkaSource{}
	var pools []*pgxpool.Pool
	var closers []func() error
	closeAll := func() {
		for _, p := range pools {
			p.Close()
		}
		for _, fn := range closers {
			_ = fn()
		}
	}
	for name, c := range ont.Connectors {
		envPrefix := "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		dsn := os.Getenv(envPrefix + "_DSN")
		kind := c.Kind
		if kind == "" {
			kind = "postgres"
		}
		switch kind {
		case "postgres":
			if dsn == "" {
				slog.Warn("connector has no source DSN; its object types are skipped", "connector", name, "env", envPrefix+"_DSN")
				continue
			}
			p, err := obs.NewSourcePool(ctx, dsn)
			if err != nil {
				closeAll()
				return nil, nil, nil, nil, fmt.Errorf("connector %s: %w", name, err)
			}
			pools = append(pools, p)
			pgOut[name] = p
			rowOut[name] = indexer.PostgresSource{Q: p}

		case "mysql":
			if dsn == "" {
				slog.Warn("mysql connector has no source DSN; its object types are skipped", "connector", name, "env", envPrefix+"_DSN")
				continue
			}
			ms, err := indexer.NewMySQLSource(dsn)
			if err != nil {
				closeAll()
				return nil, nil, nil, nil, fmt.Errorf("connector %s: %w", name, err)
			}
			closers = append(closers, ms.Close)
			rowOut[name] = ms

		case "kafka":
			if dsn == "" {
				slog.Warn("kafka connector has no broker DSN; skipped", "connector", name, "env", envPrefix+"_DSN")
				continue
			}
			brokers := indexer.ParseKafkaBrokers(dsn)
			if len(brokers) == 0 {
				closeAll()
				return nil, nil, nil, nil, fmt.Errorf("connector %s: no kafka brokers in %q", name, dsn)
			}
			topic := c.Topic
			if t := os.Getenv(envPrefix + "_TOPIC"); t != "" {
				topic = t
			}
			kafkaOut[name] = &indexer.KafkaSource{Brokers: brokers, Topic: topic, ClientID: "ontology-indexer-" + name}

		case "s3_parquet":
			endpoint := envOr(envPrefix+"_ENDPOINT", os.Getenv("ONTO_S3_ENDPOINT"))
			bucket := c.Bucket
			if b := os.Getenv(envPrefix + "_BUCKET"); b != "" {
				bucket = b
			}
			if endpoint == "" || bucket == "" {
				slog.Warn("s3_parquet connector missing endpoint or bucket; skipped", "connector", name)
				continue
			}
			region := c.Region
			if r := os.Getenv(envPrefix + "_REGION"); r != "" {
				region = r
			}
			s3 := &attachment.S3Client{
				Endpoint:        endpoint,
				Region:          region,
				Bucket:          bucket,
				AccessKeyID:     envOr(envPrefix+"_ACCESS_KEY", os.Getenv("ONTO_S3_ACCESS_KEY")),
				SecretAccessKey: envOr(envPrefix+"_SECRET_KEY", os.Getenv("ONTO_S3_SECRET_KEY")),
				PathStyle:       os.Getenv(envPrefix+"_PATH_STYLE") != "false",
			}
			rowOut[name] = indexer.NewS3ParquetSource(s3, c.Prefix)

		case "rest", "timeseries_http", "timeseries_function":
			slog.Info("skipping query-time federated connector in batch indexer", "connector", name, "kind", kind)
			continue

		default:
			closeAll()
			return nil, nil, nil, nil, fmt.Errorf("connector %s: kind %q is not supported", name, c.Kind)
		}
	}
	return pgOut, rowOut, kafkaOut, closeAll, nil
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

// mustSearchSink builds the OpenSearch sink from ONTO_SEARCH_URL and the ONTO_EMBEDDER_* trio;
// nil (search disabled) when ONTO_SEARCH_URL is unset. See runtimes/README.md's sibling,
// internal/search's package doc, for what gets indexed (object types with search.enabled: true).
func mustSearchSink(pool *pgxpool.Pool) *search.Sink {
	url := os.Getenv("ONTO_SEARCH_URL")
	if url == "" {
		return nil
	}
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
