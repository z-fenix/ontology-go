# Go Function Runtime Container Template

Standalone Go function packages run out-of-process over the exact same HTTP/JSON protocol used by TypeScript (`runtimes/typescript`) and Python (`runtimes/python`), using `pkg/functionsdk`.

## Build

From the repository root:

```bash
docker build -f runtimes/go/Dockerfile -t ontology-runtime-go:v1 .
```

## Security & Hosting Contract

- Runs as static `CGO_ENABLED=0` binary under `distroless/static-debian12:nonroot` (`USER 65532:65532`).
- Compatible with `ReadonlyRootfs: true`, `CapDrop: ALL`, `no-new-privileges`, and air-gapped `--internal` Docker/Podman bridge networks.
- Honors `PORT` / `ONTO_FUNCTION_ADDR`, `ONTO_FUNCTION_RUNTIME_TOKEN`, `ONTO_RUNTIME_MAX_CONCURRENCY`, and `ONTO_RUNTIME_VER`.
- Exposes `GET /healthz`, `GET /functions`, and `POST /functions/{ref}`.
