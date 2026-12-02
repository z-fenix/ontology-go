# syntax=docker/dockerfile:1
#
# One build, several images:
#   docker build -t ontology .                       all services in one image (default target)
#   docker build --target oms -t ontology-oms .       one service per image (oms, action-service,
#                                                     query-service, indexer, fga-sync, mcp-server,
#                                                     graphql-gateway, automate-service)
#   docker build --target migrate -t ontology-migrate .   database migrations (golang-migrate)
#
# Images run as the distroless "nonroot" user (uid 65532) and contain no shell.

ARG GO_VERSION=1.23

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY schemas ./schemas
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X github.com/acme/ontology/internal/platform/obs.Version=${VERSION}" \
      -o /out/ ./cmd/...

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

FROM runtime-base AS indexer
COPY --from=build /out/indexer /usr/local/bin/indexer
ENTRYPOINT ["/usr/local/bin/indexer"]

FROM runtime-base AS fga-sync
COPY --from=build /out/fga-sync /usr/local/bin/fga-sync
ENTRYPOINT ["/usr/local/bin/fga-sync"]

FROM runtime-base AS automate-service
COPY --from=build /out/automate-service /usr/local/bin/automate-service
ENTRYPOINT ["/usr/local/bin/automate-service"]

FROM migrate/migrate:v4.17.1 AS migrate
COPY migrations /migrations
USER 65532:65532
ENTRYPOINT ["migrate", "-path=/migrations"]

# Default target: every binary (including ontoctl); pick one with the container command.
FROM runtime-base AS ontology
COPY --from=build /out/ /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/ontoctl"]
CMD ["version"]
