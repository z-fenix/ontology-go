# Reference standalone Go function runtime container built on pkg/functionsdk.
# Build from repository root:
#   docker build -f runtimes/go/Dockerfile -t ontology-runtime-go:v1 .
#
# Runs as static CGO_ENABLED=0 binary on distroless nonroot (UID 65532), compatible with
# read-only root filesystem, CAP_DROP=ALL, and internal air-gapped Docker/Podman networks.

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg/functionsdk ./pkg/functionsdk
COPY runtimes/go ./runtimes/go
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/go-function-runtime ./runtimes/go

FROM gcr.io/distroless/static-debian12:nonroot
USER 65532:65532
ENV PORT=9100 ONTO_FUNCTION_ADDR=:9100
COPY --from=build /out/go-function-runtime /usr/local/bin/go-function-runtime
EXPOSE 9100
ENTRYPOINT ["/usr/local/bin/go-function-runtime"]
