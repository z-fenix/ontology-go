package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/pipeline-runner/verify"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: verify <iceberg|duckdb-install|duckdb-offline|duckdb-bench> [flags]")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	sub := os.Args[1]
	switch sub {
	case "iceberg":
		fs := flag.NewFlagSet("iceberg", flag.ExitOnError)
		cfg := verify.IcebergConfig{}
		fs.StringVar(&cfg.PGDSN, "pg-dsn", envOr("ONTO_DB_DSN", "postgres://onto:onto@127.0.0.1:15432/ontology?sslmode=disable"), "PostgreSQL DSN")
		fs.StringVar(&cfg.PGSchema, "pg-schema", "iceberg_tech_verify", "Isolated PostgreSQL schema")
		fs.StringVar(&cfg.S3Endpoint, "s3-endpoint", envOr("ONTO_S3_ENDPOINT", "http://127.0.0.1:9000"), "S3 endpoint")
		fs.StringVar(&cfg.S3Region, "s3-region", envOr("ONTO_S3_REGION", "us-east-1"), "S3 region")
		fs.StringVar(&cfg.S3Bucket, "s3-bucket", envOr("ONTO_S3_BUCKET", "ontology-attachments"), "S3 bucket")
		fs.StringVar(&cfg.S3AccessKey, "s3-access-key", envOr("ONTO_S3_ACCESS_KEY", "onto"), "S3 access key")
		fs.StringVar(&cfg.S3SecretKey, "s3-secret-key", envOr("ONTO_S3_SECRET_KEY", "ontorustfssecret"), "S3 secret key")
		fs.BoolVar(&cfg.S3PathStyle, "s3-path-style", true, "Use S3 path-style addressing")
		fs.BoolVar(&cfg.CleanupOnClose, "cleanup", true, "Drop temporary PostgreSQL schema after verification")
		_ = fs.Parse(os.Args[2:])

		rep, err := verify.RunIcebergValidation(ctx, cfg)
		printJSON(rep)
		if err != nil || !rep.Passed {
			fmt.Fprintf(os.Stderr, "iceberg validation FAILED: %v\n", err)
			os.Exit(1)
		}
	case "duckdb-install":
		fs := flag.NewFlagSet("duckdb-install", flag.ExitOnError)
		extDir := fs.String("ext-dir", "/opt/duckdb-extensions", "directory to install DuckDB extensions into")
		exts := fs.String("extensions", "httpfs,postgres", "comma-separated DuckDB extensions to pre-install")
		_ = fs.Parse(os.Args[2:])

		rep, err := verify.InstallDuckDBExtensions(ctx, *extDir, splitCSV(*exts))
		printJSON(rep)
		if err != nil || !rep.Passed {
			fmt.Fprintf(os.Stderr, "duckdb-install FAILED: %v\n", err)
			os.Exit(1)
		}
	case "duckdb-offline":
		fs := flag.NewFlagSet("duckdb-offline", flag.ExitOnError)
		extDir := fs.String("ext-dir", "/opt/duckdb-extensions", "directory containing pre-installed DuckDB extensions")
		exts := fs.String("extensions", "parquet,json,httpfs,postgres", "comma-separated extensions to LOAD offline")
		_ = fs.Parse(os.Args[2:])

		rep, err := verify.RunDuckDBOfflineExtensionsCheck(ctx, *extDir, splitCSV(*exts))
		printJSON(rep)
		if err != nil || !rep.Passed {
			fmt.Fprintf(os.Stderr, "duckdb-offline FAILED: %v\n", err)
			os.Exit(1)
		}
	case "duckdb-bench":
		fs := flag.NewFlagSet("duckdb-bench", flag.ExitOnError)
		cfg := verify.DuckDBBenchConfig{}
		fs.StringVar(&cfg.WorkDir, "work-dir", "", "temporary directory for generated Parquet and spill files")
		fs.StringVar(&cfg.MemoryLimit, "memory-limit", "2GB", "strict DuckDB memory_limit")
		fs.StringVar(&cfg.MaxTempSize, "max-temp-size", "20GB", "max temp_directory spill size")
		fs.IntVar(&cfg.Threads, "threads", 4, "DuckDB worker threads")
		fs.IntVar(&cfg.Partitions, "partitions", 25, "number of Parquet partitions")
		fs.Int64Var(&cfg.RowsPerPartition, "rows-per-partition", 10_000_000, "rows per Parquet partition")
		fs.Int64Var(&cfg.DistinctAssets, "distinct-assets", 2_000_000, "distinct asset_id cardinality")
		fs.BoolVar(&cfg.KeepWorkDir, "keep-work-dir", false, "retain temporary Parquet files after benchmark")
		_ = fs.Parse(os.Args[2:])

		rep, err := verify.RunDuckDB50GBBenchmark(ctx, cfg)
		printJSON(rep)
		if err != nil || !rep.Passed {
			fmt.Fprintf(os.Stderr, "duckdb-bench FAILED: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		os.Exit(2)
	}
}

func splitCSV(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
