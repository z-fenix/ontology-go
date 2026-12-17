#!/usr/bin/env bash
set -euo pipefail

# Idempotent Layer-1 bootstrap:
#   1. Wait for OpenFGA (:8080 inside compose) and initialize unified IAM + MRO + Enterprise Agent model & dev tuples
#   2. Ensure S3 attachments bucket exists on RustFS via official AWS SDK v2 (`seed s3-init`)
#   3. Write /bootstrap/fga.yaml for iam-service and downstream services (readable by distroless UID 65532)

FGA_URL="${ONTO_FGA_URL:-http://openfga:8080}"
STORE_NAME="${ONTO_FGA_STORE_NAME:-ontology-dev}"
OUT_DIR="${BOOTSTRAP_DIR:-/bootstrap}"
mkdir -p "$OUT_DIR"

echo "[fga-init] Waiting for OpenFGA at ${FGA_URL}..."
for i in $(seq 1 40); do
  if curl -sf "${FGA_URL}/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
curl -sf "${FGA_URL}/healthz" >/dev/null

echo "[fga-init] Initializing unified OpenFGA store (${STORE_NAME}) + model + dev tuples..."
FGA_EXPORTS="$(ontoctl fga init /workspace/examples/ontology \
  --fga-url "${FGA_URL}" \
  --store "${STORE_NAME}" \
  --model /workspace/examples/enterprise-agent/openfga-model.json \
  --seed /workspace/examples/enterprise-agent/openfga-tuples.json)"

echo "$FGA_EXPORTS"
STORE_ID="$(printf '%s\n' "$FGA_EXPORTS" | sed -n 's/^export ONTO_FGA_STORE_ID=//p' | tr -d "\"' ")"
MODEL_ID="$(printf '%s\n' "$FGA_EXPORTS" | sed -n 's/^export ONTO_FGA_MODEL_ID=//p' | tr -d "\"' ")"

if [[ -z "$STORE_ID" || -z "$MODEL_ID" ]]; then
  echo "[fga-init] ERROR: failed to parse ONTO_FGA_STORE_ID / ONTO_FGA_MODEL_ID" >&2
  exit 1
fi

cat > "${OUT_DIR}/fga.yaml" <<EOF
fga:
  storeId: "${STORE_ID}"
  modelId: "${MODEL_ID}"
EOF
chmod 644 "${OUT_DIR}/fga.yaml"

if [[ -n "${ONTO_S3_ENDPOINT:-}" && -n "${ONTO_S3_BUCKET:-}" ]]; then
  echo "[fga-init] Ensuring S3 attachments bucket (${ONTO_S3_BUCKET}) at ${ONTO_S3_ENDPOINT}..."
  seed s3-init
fi

echo "[fga-init] Done. Wrote ${OUT_DIR}/fga.yaml (store=${STORE_ID}, model=${MODEL_ID})."
