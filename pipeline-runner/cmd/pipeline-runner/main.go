// Command pipeline-runner serves the standalone CGO-enabled DuckDB + Apache Iceberg pipeline execution engine.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/acme/ontology/pipeline-runner/catalog"
	"github.com/acme/ontology/pipeline-runner/engine"
	"github.com/acme/ontology/pipeline-runner/server"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := envOr("ONTO_PIPELINE_RUNNER_ADDR", ":8092")
	pgDSN := os.Getenv("ONTO_DB_DSN")
	if pgDSN == "" {
		slog.Error("ONTO_DB_DSN is required for pipeline-runner")
		os.Exit(1)
	}
	strictRLS := slices.Contains([]string{"true", "1", "yes"}, strings.ToLower(envOr("ONTO_STRICT_RLS", "")))
	if err := engine.CheckStrictRLS(ctx, pgDSN, strictRLS); err != nil {
		slog.Error("pipeline-runner cannot read objects", "err", err)
		os.Exit(1)
	}
	s3Bucket := envOr("ONTO_ICEBERG_BUCKET", envOr("ONTO_S3_BUCKET", "ontology-attachments"))
	catCfg := catalog.Config{
		PGDSN:       pgDSN,
		PGSchema:    envOr("ONTO_ICEBERG_PG_SCHEMA", "iceberg_catalog"),
		S3Endpoint:  envOr("ONTO_S3_ENDPOINT", "http://rustfs:9000"),
		S3Region:    envOr("ONTO_S3_REGION", "us-east-1"),
		S3Bucket:    s3Bucket,
		S3AccessKey: envOr("ONTO_S3_ACCESS_KEY", "onto"),
		S3SecretKey: envOr("ONTO_S3_SECRET_KEY", "ontorustfssecret"),
		S3PathStyle: strings.EqualFold(envOr("ONTO_S3_PATH_STYLE", "true"), "true"),
		Prefix:      envOr("ONTO_ICEBERG_PREFIX", "iceberg"),
	}

	catMgr, err := catalog.Open(ctx, catCfg)
	if err != nil {
		slog.Error("failed to initialize Apache Iceberg SQL catalog", "err", err)
		os.Exit(1)
	}
	defer catMgr.Close()

	hostname, _ := os.Hostname()
	runnerID := envOr("ONTO_PIPELINE_RUNNER_ID", hostname)
	eng := &engine.Engine{
		Cfg: engine.Config{
			MemoryLimit:  envOr("ONTO_DUCKDB_MEMORY_LIMIT", "1536MB"),
			MaxTempSize:  envOr("ONTO_DUCKDB_MAX_TEMP_SIZE", "20GB"),
			Threads:      envInt("ONTO_DUCKDB_THREADS", 4),
			TempBaseDir:  envOr("ONTO_DUCKDB_TEMP_DIR", "/var/lib/pipeline-runner/tmp"),
			ExtensionDir: envOr("ONTO_DUCKDB_EXTENSION_DIR", "/opt/duckdb-extensions"),
			LocalPGDSN:   pgDSN,
			StrictRLS:    strictRLS,
			RunnerID:     runnerID,
		},
		Iceberg: catMgr,
		S3Exchange: engine.NewParquetExchanger(engine.S3ExchangeConfig{
			Endpoint:  catCfg.S3Endpoint,
			Region:    catCfg.S3Region,
			Bucket:    catCfg.S3Bucket,
			AccessKey: catCfg.S3AccessKey,
			SecretKey: catCfg.S3SecretKey,
			PathStyle: catCfg.S3PathStyle,
		}),
	}

	srv := server.New(
		eng,
		catMgr,
		pgDSN,
		os.Getenv("ONTO_PIPELINE_RUNNER_TOKEN"),
		runnerID,
		envInt("ONTO_RUNNER_MAX_CONCURRENCY", 4),
	)
	srv.ReapZombieRuns(ctx, 2*time.Minute)

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		slog.Info("pipeline-runner listening", "addr", addr, "runnerId", runnerID, "bucket", s3Bucket, "schema", catCfg.PGSchema)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("pipeline-runner server error", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	slog.Info("pipeline-runner stopped")
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}
