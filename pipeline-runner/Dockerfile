# syntax=docker/dockerfile:1
# Standalone CGO-enabled DuckDB + Apache Iceberg pipeline-runner service image.
# All other ontology-go services stay 100% pure Go (CGO_ENABLED=0) in the root Dockerfile.

ARG GO_VERSION=1.27

FROM golang:${GO_VERSION}-bookworm AS build
RUN apt-get update && apt-get install -y --no-install-recommends g++ ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY catalog ./catalog
COPY engine ./engine
COPY server ./server
COPY verify ./verify
RUN CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o /out/pipeline-runner ./cmd/pipeline-runner \
 && CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o /out/pipeline-verify ./cmd/verify

# Pre-install DuckDB extensions at image build time so runtime containers run 100% air-gapped (--network=none).
RUN /out/pipeline-verify duckdb-install --ext-dir /opt/duckdb-extensions --extensions httpfs,postgres,mysql,iceberg

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libstdc++6 && rm -rf /var/lib/apt/lists/* \
    && useradd -r -u 65532 -s /usr/sbin/nologin nonroot \
    && mkdir -p /var/lib/pipeline-runner/tmp /opt/duckdb-extensions \
    && chown -R 65532:65532 /var/lib/pipeline-runner /opt/duckdb-extensions
COPY --from=build /out/pipeline-runner /usr/local/bin/pipeline-runner
COPY --from=build /out/pipeline-verify /usr/local/bin/pipeline-verify
COPY --from=build /opt/duckdb-extensions /opt/duckdb-extensions
RUN chown -R 65532:65532 /opt/duckdb-extensions
USER 65532:65532
EXPOSE 8092
ENV ONTO_DUCKDB_EXTENSION_DIR=/opt/duckdb-extensions
ENV ONTO_DUCKDB_TEMP_DIR=/var/lib/pipeline-runner/tmp
ENTRYPOINT ["/usr/local/bin/pipeline-runner"]
