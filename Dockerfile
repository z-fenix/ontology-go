# syntax=docker/dockerfile:1
#
# One build, several images:
#   docker build -t ontology .                             all services & example runtimes (default target)
#   docker build --target oms -t ontology-oms .            single-service images (oms, iam-service,
#                                                          action-service, query-service, mcp-server,
#                                                          graphql-gateway, workbench-service, agent-service,
#                                                          indexer, fga-sync, automate-service,
#                                                          mro-functions, supply-chain-functions,
#                                                          enterprise-agent-functions)
#   docker build --target migrate -t ontology-migrate .    database migrations (golang-migrate)
#   docker build --target dev-bootstrap -t ontology-bootstrap .  dev init/seeding toolbox
#
# Production service images run as the distroless "nonroot" user (uid 65532) with no shell.

ARG GO_VERSION=1.27

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY pkg ./pkg
COPY schemas ./schemas
COPY examples/ontology/functions ./examples/ontology/functions
COPY examples/supply-chain/functions ./examples/supply-chain/functions
COPY examples/enterprise-agent/functions ./examples/enterprise-agent/functions
ARG VERSION=dev
ARG GO_BUILD_PARALLELISM=2
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -p ${GO_BUILD_PARALLELISM} -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X github.com/acme/ontology/internal/platform/obs.Version=${VERSION}" \
      -o /out/ ./cmd/... && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -p ${GO_BUILD_PARALLELISM} -trimpath -ldflags "-s -w" \
      -o /out/mro-functions ./examples/ontology/functions && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -p ${GO_BUILD_PARALLELISM} -trimpath -ldflags "-s -w" \
      -o /out/supply-chain-functions ./examples/supply-chain/functions && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -p ${GO_BUILD_PARALLELISM} -trimpath -ldflags "-s -w" \
      -o /out/enterprise-agent-functions ./examples/enterprise-agent/functions

FROM gcr.io/distroless/static-debian12:nonroot AS runtime-base
LABEL org.opencontainers.image.source="https://github.com/z-fenix/ontology-go"
USER nonroot:nonroot

FROM runtime-base AS oms
COPY --from=build /out/oms /usr/local/bin/oms
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/oms"]

FROM runtime-base AS action-service
COPY --from=build /out/action-service /usr/local/bin/action-service
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/action-service"]

FROM runtime-base AS query-service
COPY --from=build /out/query-service /usr/local/bin/query-service
EXPOSE 8082
ENTRYPOINT ["/usr/local/bin/query-service"]

FROM runtime-base AS mcp-server
COPY --from=build /out/mcp-server /usr/local/bin/mcp-server
EXPOSE 8083
ENTRYPOINT ["/usr/local/bin/mcp-server"]

FROM runtime-base AS graphql-gateway
COPY --from=build /out/graphql-gateway /usr/local/bin/graphql-gateway
EXPOSE 8084
ENTRYPOINT ["/usr/local/bin/graphql-gateway"]

FROM runtime-base AS workbench-service
COPY --from=build /out/workbench-service /usr/local/bin/workbench-service
EXPOSE 8085
ENTRYPOINT ["/usr/local/bin/workbench-service"]

FROM runtime-base AS agent-service
COPY --from=build /out/agent-service /usr/local/bin/agent-service
EXPOSE 8086
ENTRYPOINT ["/usr/local/bin/agent-service"]

FROM runtime-base AS iam-service
COPY --from=build /out/iam-service /usr/local/bin/iam-service
EXPOSE 8087
ENTRYPOINT ["/usr/local/bin/iam-service"]

FROM runtime-base AS indexer
COPY --from=build /out/indexer /usr/local/bin/indexer
ENTRYPOINT ["/usr/local/bin/indexer"]

FROM runtime-base AS fga-sync
COPY --from=build /out/fga-sync /usr/local/bin/fga-sync
ENTRYPOINT ["/usr/local/bin/fga-sync"]

FROM runtime-base AS automate-service
COPY --from=build /out/automate-service /usr/local/bin/automate-service
ENTRYPOINT ["/usr/local/bin/automate-service"]

FROM runtime-base AS mro-functions
COPY --from=build /out/mro-functions /usr/local/bin/mro-functions
EXPOSE 9101
ENTRYPOINT ["/usr/local/bin/mro-functions"]

FROM runtime-base AS supply-chain-functions
COPY --from=build /out/supply-chain-functions /usr/local/bin/supply-chain-functions
EXPOSE 9102
ENTRYPOINT ["/usr/local/bin/supply-chain-functions"]

FROM runtime-base AS enterprise-agent-functions
COPY --from=build /out/enterprise-agent-functions /usr/local/bin/enterprise-agent-functions
EXPOSE 9103
ENTRYPOINT ["/usr/local/bin/enterprise-agent-functions"]

FROM migrate/migrate:v4.17.1 AS migrate
COPY migrations /migrations
USER 65532:65532
ENTRYPOINT ["migrate", "-path=/migrations"]

# Development bootstrap & seeding toolbox (used by init containers in docker-compose.dev.yaml).
FROM alpine:3.21 AS dev-bootstrap
RUN apk add --no-cache bash curl jq postgresql-client tzdata
COPY --from=build /out/ontoctl /usr/local/bin/ontoctl
COPY --from=build /out/fga-sync /usr/local/bin/fga-sync
COPY --from=build /out/indexer /usr/local/bin/indexer
COPY --from=build /out/seed /usr/local/bin/seed
WORKDIR /workspace
ENTRYPOINT ["/bin/bash"]

# Default target: every binary (including ontoctl, seed, and example runtimes); pick one via entrypoint/command.
FROM runtime-base AS ontology
COPY --from=build /out/ /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/ontoctl"]
CMD ["version"]
