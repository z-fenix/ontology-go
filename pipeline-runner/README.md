# `pipeline-runner` — Standalone DuckDB + Apache Iceberg Execution Submodule

`pipeline-runner/` is an isolated Go submodule (`github.com/acme/ontology/pipeline-runner`) that encapsulates the CGO-linked DuckDB engine (`github.com/duckdb/duckdb-go/v2`) and Apache Iceberg Go client (`github.com/apache/iceberg-go`), keeping the root `ontology-go` repository **100% pure Go (`CGO_ENABLED=0`)**.

## Included Verification Harness (`cmd/verify`)

Build the standalone air-gapped runtime image (pre-bundles `httpfs`, `postgres`, `mysql`, and `iceberg` + `avro` extensions into `/opt/duckdb-extensions`):

```bash
cd pipeline-runner
docker build -t ontology-pipeline-runner:verify .
```

### 1. Apache Iceberg (PostgreSQL SQL Catalog + S3)

Verifies PostgreSQL SQL Catalog initialization, Iceberg v2 table creation on S3 (RustFS / MinIO / AWS S3), multi-snapshot commits, time-travel reads, isolated branch/tag writes, fast-forward merge, snapshot rollback, and PostgreSQL CAS optimistic concurrency conflict rejection:

```bash
ulimit -n 4096
cd pipeline-runner
go run -p 4 ./cmd/verify iceberg \
  --pg-dsn "postgres://onto:onto@127.0.0.1:15432/ontology?sslmode=disable" \
  --s3-endpoint "http://127.0.0.1:9000" \
  --s3-bucket "ontology-attachments" \
  --s3-access-key "onto" \
  --s3-secret-key "ontorustfssecret"
```

### 2. DuckDB Air-Gapped Offline Extension Loading (`--network=none`)

Verifies that pre-bundled extensions load with `autoinstall_known_extensions=false` and `autoload_known_extensions=false` inside a container with zero network access, while unbundled extensions (`spatial`) are cleanly rejected:

```bash
docker run --rm --network=none ontology-pipeline-runner:verify duckdb-offline \
  --ext-dir /opt/duckdb-extensions \
  --extensions parquet,json,httpfs,postgres,mysql,iceberg
```

### 3. DuckDB ≥50 GiB Out-of-Core Benchmark Under Strict Memory Limit

Runs a 220,000,000-row (~52.97 GiB Parquet uncompressed logical volume, ~1.38 GiB ZSTD on disk) high-cardinality `GROUP BY` + external `ORDER BY` + 2M-row dimension `HASH JOIN` inside a cgroup-capped container (`--memory=3g --memory-swap=3g`, `memory_limit='2GB'`). Run on a machine or CI runner with ≥30 GiB scratch disk:

```bash
WORK=/tmp/duckdb-bench-50gb
mkdir -p "$WORK" && chmod 777 "$WORK"
docker run --rm --network=none --memory=3g --memory-swap=3g \
  -v "$WORK:/bench" \
  ontology-pipeline-runner:verify duckdb-bench \
  --work-dir /bench \
  --memory-limit 2GB \
  --max-temp-size 25GB \
  --threads 4 \
  --partitions 22 \
  --rows-per-partition 10000000 \
  --distinct-assets 2000000
rm -rf "$WORK"
```

> **Scratch disk sizing note:** When a query shuffles wide variable-length `VARCHAR` columns across high-cardinality groups (12M+ groups), DuckDB's radix-partitioned spill can write up to ~1× of the projected uncompressed column volume to `temp_directory`. Production `pipeline-runner` pods should mount a dedicated scratch PVC sized to ≥1.5×–2× target uncompressed working set.
