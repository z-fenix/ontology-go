# `pipeline-runner` — Standalone DuckDB + Apache Iceberg Execution Submodule

`pipeline-runner/` is an isolated Go submodule (`github.com/acme/ontology/pipeline-runner`) that encapsulates the CGO-linked DuckDB engine (`github.com/duckdb/duckdb-go/v2`) and Apache Iceberg Go client (`github.com/apache/iceberg-go`), keeping the root `ontology-go` repository **100% pure Go (`CGO_ENABLED=0`)**.

## Included Verification Harness (`cmd/verify`)

Build the standalone air-gapped runtime image (pre-bundles `httpfs`, `postgres`, `mysql`, and `iceberg` + `avro` extensions into `/opt/duckdb-extensions`):

```bash
cd pipeline-runner
docker build -t ontology-pipeline-runner:verify .
```

The entrypoint of the image is the service (`pipeline-runner`). The checks below are in a second binary, so `docker run` has to name it with `--entrypoint /usr/local/bin/pipeline-verify`.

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
docker run --rm --network=none --entrypoint /usr/local/bin/pipeline-verify ontology-pipeline-runner:verify duckdb-offline \
  --ext-dir /opt/duckdb-extensions \
  --extensions parquet,json,httpfs,postgres,mysql,iceberg
```

### 3. DuckDB ≥50 GiB Out-of-Core Benchmark Under Strict Memory Limit

Runs a 220,000,000-row (~52.97 GiB Parquet uncompressed logical volume, ~1.38 GiB ZSTD on disk) high-cardinality `GROUP BY` + external `ORDER BY` + 2M-row dimension `HASH JOIN` inside a cgroup-capped container (`--memory=3g --memory-swap=3g`, `memory_limit='2GB'`). Run on a machine or CI runner with ≥30 GiB scratch disk.

`WORK` must be on a real disk. On many distributions `/tmp` is a `tmpfs`, that is, memory: spilling there would fill the RAM of the host and measure memory instead of the disk. The second command below prints the file system type; it must not be `tmpfs`.

```bash
WORK="$HOME/.cache/ontology-loadtest/duckdb-bench-50gb"
mkdir -p "$WORK" && chmod 777 "$WORK" && df -T "$WORK"
docker run --rm --network=none --memory=3g --memory-swap=3g \
  -v "$WORK:/bench" \
  --entrypoint /usr/local/bin/pipeline-verify \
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

#### Measured result (2026-12-23)

**Passed at full size**, with the command above, in 11 min 14 s including the generation of the data.

| Measurement | Result |
|---|---|
| Rows / Parquet volume | 220,000,000 rows; 52.97 GiB uncompressed, 1.38 GiB on disk (ZSTD) |
| Generate the data | 201.2 s |
| `GROUP BY` + `ORDER BY` + Parquet output | 457.6 s (0.116 GiB/s of uncompressed volume); 12,000,000 output rows |
| `HASH JOIN` with 2,000,000 assets | 14.6 s; all 220,000,000 rows matched |
| Peak spill in `temp_directory` | 20.4 GiB (limit 25 GB) |
| Peak process RSS | 2.56 GiB (`memory_limit` 2 GB, container 3 GiB) |
| Out-of-memory kills | 0 |
| Disk traffic of the container | 119 GiB written, 32 GiB read |

- **Machine:** 12 cores, 26 GB memory, KIOXIA EXCERIA G2 NVMe (ext4), Linux 7.3, Docker 29.10.2, DuckDB v2.0.1. It is a workstation, not a dedicated machine, but nothing else was busy during the run (load average 0.6 before the start, no swap used).
- **The container reached its 3 GiB limit.** Beyond the 2.56 GiB of the process, the rest is page cache, which the kernel reclaimed. During the `GROUP BY` the disk wrote 200 to 600 MB/s and the process often used fewer than its 4 threads, so expect a slower disk to make it slower.
- **One run, synthetic data.** The rows compress about 38 times, so little is read from the Parquet files; real data of the same volume causes more disk reads.

> **Scratch disk sizing note:** When a query shuffles wide variable-length `VARCHAR` columns across high-cardinality groups (12M+ groups), DuckDB's radix-partitioned spill can write up to ~1× of the projected uncompressed column volume to `temp_directory`. Production `pipeline-runner` pods should mount a dedicated scratch PVC sized to ≥1.5×–2× target uncompressed working set.
