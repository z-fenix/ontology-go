#!/usr/bin/env bash
set -euo pipefail

# Idempotent Layer-2 full-stack examples bootstrap:
#   1. Wait for iam-service, oms, and all 3 example function runtimes
#   2. Mint (or reuse) a real RS256-backed service PAT from IAM and write /bootstrap/runtime.yaml
#   3. Publish all 3 example ontologies (mro, supply_chain, enterprise_agent) to OMS
#   4. Register all 3 pluggable function runtimes on OMS with live manifest discovery
#   5. Fill the external source databases of all 3 examples and let the indexer synchronize them
#   6. Seed one sample ServiceTicket (UUIDv7 + codeRule serial number) if none exists yet
#   7. Run initial OpenFGA reconciliation (fga-sync --once + IAM /fga/sync)

IAM_URL="${ONTO_IAM_URL:-http://iam-service:8087}"
OMS_URL="${ONTO_OMS_URL:-http://oms:8080}"
FGA_URL="${ONTO_FGA_URL:-http://openfga:8080}"
DB_DSN="${ONTO_DB_DSN:?ONTO_DB_DSN is required}"
OUT_DIR="${BOOTSTRAP_DIR:-/bootstrap}"

wait_http() {
  local name="$1" url="$2"
  echo "[examples-bootstrap] Waiting for ${name} (${url})..."
  for i in $(seq 1 60); do
    if curl -sf "$url" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "[examples-bootstrap] ERROR: ${name} did not become ready at ${url}" >&2
  return 1
}

wait_http "iam-service" "${IAM_URL}/healthz"
wait_http "oms" "${OMS_URL}/healthz"
wait_http "mro-functions" "http://mro-functions:9101/healthz"
wait_http "supply-chain-functions" "http://supply-chain-functions:9102/healthz"
wait_http "enterprise-agent-functions" "http://enterprise-agent-functions:9103/healthz"

STORE_ID="$(sed -n 's/^[[:space:]]*storeId:[[:space:]]*"\([^"]*\)".*/\1/p' "${OUT_DIR}/fga.yaml")"
MODEL_ID="$(sed -n 's/^[[:space:]]*modelId:[[:space:]]*"\([^"]*\)".*/\1/p' "${OUT_DIR}/fga.yaml")"

# 1. Reuse existing valid PAT if /bootstrap/runtime.yaml already exists, otherwise mint a fresh one via IAM.
SERVICE_PAT=""
if [[ -f "${OUT_DIR}/runtime.yaml" ]]; then
  EXISTING_PAT="$(sed -n 's/^[[:space:]]*token:[[:space:]]*"\([^"]*\)".*/\1/p' "${OUT_DIR}/runtime.yaml" || true)"
  if [[ -n "$EXISTING_PAT" ]] && curl -sf -H "Authorization: Bearer ${EXISTING_PAT}" "${OMS_URL}/api/v1/ontologies" >/dev/null 2>&1; then
    SERVICE_PAT="$EXISTING_PAT"
    echo "[examples-bootstrap] Reusing existing valid service PAT."
  fi
fi

# Also grab a short-lived alice JWT for admin IAM sync calls.
ALICE_JWT="$(curl -sf -X POST "${IAM_URL}/api/v1/iam/auth/demo-login" \
  -H 'Content-Type: application/json' \
  -d '{"username":"alice","clientId":"ontology-console"}' | jq -r '.tokens.access_token')"

if [[ -z "$ALICE_JWT" || "$ALICE_JWT" == "null" ]]; then
  echo "[examples-bootstrap] ERROR: failed to obtain alice access token from IAM" >&2
  exit 1
fi

if [[ -z "$SERVICE_PAT" ]]; then
  echo "[examples-bootstrap] Minting service PAT from IAM for internal microservices..."
  SERVICE_PAT="$(curl -sf -X POST "${IAM_URL}/api/v1/iam/account/pats" \
    -H "Authorization: Bearer ${ALICE_JWT}" \
    -H 'Content-Type: application/json' \
    -d '{"name":"compose-service-oms","scopes":["openid","profile","groups","ontology:read","ontology:write"],"expiresInDays":365}' | jq -r '.token')"
  if [[ -z "$SERVICE_PAT" || "$SERVICE_PAT" == "null" ]]; then
    echo "[examples-bootstrap] ERROR: failed to mint service PAT" >&2
    exit 1
  fi
fi

cat > "${OUT_DIR}/runtime.yaml" <<EOF
fga:
  storeId: "${STORE_ID}"
  modelId: "${MODEL_ID}"
oms:
  token: "${SERVICE_PAT}"
EOF
chmod 644 "${OUT_DIR}/runtime.yaml"
echo "[examples-bootstrap] Wrote ${OUT_DIR}/runtime.yaml."

# 2. Publish all 3 example ontologies idempotently (skip if an active version already exists).
publish_if_needed() {
  local ont="$1" dir="$2"
  if curl -sf -H "Authorization: Bearer ${SERVICE_PAT}" "${OMS_URL}/api/v1/ontologies/${ont}/compiled" >/dev/null 2>&1; then
    echo "[examples-bootstrap] Ontology '${ont}' already active in OMS; skipping duplicate publish."
  else
    echo "[examples-bootstrap] Publishing ontology '${ont}' from ${dir}..."
    ONTO_TOKEN="${SERVICE_PAT}" ontoctl publish "${dir}" --oms "${OMS_URL}" --git-commit "dev-compose"
  fi
}

# The maintenance system https://mro.internal is played by mock-mro.
MRO_DIR="$(mktemp -d)"
cp -R /workspace/examples/ontology/. "${MRO_DIR}/"
/workspace/deploy/dev/local-webhooks.sh /workspace/examples/ontology "http://mock-mro:1080" > "${MRO_DIR}/webhooks.yaml"
publish_if_needed "mro" "${MRO_DIR}"
publish_if_needed "supply_chain" "/workspace/examples/supply-chain"
publish_if_needed "enterprise_agent" "/workspace/examples/enterprise-agent"

# 3. Register all 3 pluggable function runtimes on OMS (idempotent PUT + manifest probe).
register_runtime() {
  local ont="$1" name="$2" url="$3"
  echo "[examples-bootstrap] Registering function runtime ${ont}/${name} -> ${url}..."
  curl -sf -X PUT "${OMS_URL}/api/v1/ontologies/${ont}/runtimes/${name}" \
    -H "Authorization: Bearer ${SERVICE_PAT}" \
    -H 'Content-Type: application/json' \
    -d "{\"baseUrl\":\"${url}\",\"timeoutMs\":15000,\"maxConcurrency\":32,\"status\":\"ACTIVE\",\"probeManifest\":true}" >/dev/null
}

register_runtime "mro" "mro_fn" "http://mro-functions:9101"
register_runtime "supply_chain" "supply_chain_fn" "http://supply-chain-functions:9102"
register_runtime "enterprise_agent" "enterprise_fn" "http://enterprise-agent-functions:9103"

# 4. Fill the source databases idempotently, then synchronize them into the ontologies. The maintenance tables live in
# the platform database, the ERP and the workbench have databases of their own.
source_dsn() { echo "${DB_DSN/\/ontology?/\/$1?}"; }

seed_source() {
  local name="$1" file="$2"
  if [[ "$(psql "${DB_DSN}" -tAc "SELECT count(*) FROM pg_database WHERE datname = '${name}'")" == "0" ]]; then
    echo "[examples-bootstrap] Creating external source database '${name}'..."
    psql "${DB_DSN}" -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${name}" >/dev/null
  fi
  echo "[examples-bootstrap] Seeding source tables in '${name}' from ${file}..."
  psql "$(source_dsn "${name}")" -v ON_ERROR_STOP=1 -f "${file}" >/dev/null
}

seed_source "ontology" /workspace/examples/ontology/seed.sql
seed_source "erp" /workspace/examples/supply-chain/seed.sql
seed_source "workbench" /workspace/examples/enterprise-agent/seed.sql

echo "[examples-bootstrap] Running the initial indexer pass for all 3 examples..."
ONTO_DB_DSN="${DB_DSN}" \
  ONTO_SOURCE_MRO_DB_DSN="${DB_DSN}" \
  ONTO_SOURCE_ERP_DB_DSN="$(source_dsn erp)" \
  ONTO_SOURCE_WORKBENCH_DB_DSN="$(source_dsn workbench)" \
  ONTO_OMS_URL="${OMS_URL}" \
  ONTO_OMS_TOKEN="${SERVICE_PAT}" \
  ONTO_ONTOLOGY="mro" \
  ONTO_ONTOLOGIES="mro,supply_chain,enterprise_agent" \
  indexer --once

# Seed one sample dual-track ServiceTicket (native UUID + formal serviceTicketCode) if table is empty.
TICKET_COUNT="$(psql "${DB_DSN}" -tAc "SELECT count(*) FROM obj.enterprise_agent__service_ticket WHERE NOT _deleted;")"
if [[ "${TICKET_COUNT}" == "0" ]]; then
  echo "[examples-bootstrap] Allocating initial formal ServiceTicket code via OMS code-rule engine..."
  TICKET_CODE="$(curl -sf -X POST "${OMS_URL}/api/v1/ontologies/enterprise_agent/code-rules/serviceTicketCode/allocate" \
    -H "Authorization: Bearer ${SERVICE_PAT}" \
    -H 'Content-Type: application/json' \
    -d '{"vars":{"department":"FIN"}}' | jq -r '.code')"
  SAMPLE_UUID="01960000-0001-7000-8000-000000000001"
  psql "${DB_DSN}" -v ON_ERROR_STOP=1 <<SQL >/dev/null
INSERT INTO obj.enterprise_agent__service_ticket (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "id", "ticket_code", "department", "title", "priority", "status", "requester_id", "summary"
) VALUES (
  '${SAMPLE_UUID}', 'ri.enterprise_agent.service_ticket.${SAMPLE_UUID}', 1, false, now(),
  '${SAMPLE_UUID}'::uuid, '${TICKET_CODE}', 'FIN',
  '跨部门费用归集口径差异核查', 'HIGH', 'OPEN', 'finance_zhang',
  '由双轨主键（UUIDv7 技术主键 + 业务规则流水号）自动生成的示例服务工单。'
) ON CONFLICT ("_org_id", "_pk") DO NOTHING;
SQL
  echo "[examples-bootstrap] Seeded ServiceTicket ${SAMPLE_UUID} (${TICKET_CODE})."
fi

# 5. Reconcile OpenFGA tuples for both IAM and domain ontologies (mro, enterprise_agent).
echo "[examples-bootstrap] Syncing IAM organization/role/app tuples to OpenFGA..."
curl -sf -X POST "${IAM_URL}/api/v1/iam/fga/sync" \
  -H "Authorization: Bearer ${ALICE_JWT}" >/dev/null

echo "[examples-bootstrap] Running initial fga-sync pass for mro & enterprise_agent..."
ONTO_DB_DSN="${DB_DSN}" \
  ONTO_OMS_URL="${OMS_URL}" \
  ONTO_OMS_TOKEN="${SERVICE_PAT}" \
  ONTO_ONTOLOGY="mro" \
  ONTO_ONTOLOGIES="mro,enterprise_agent" \
  ONTO_FGA_URL="${FGA_URL}" \
  ONTO_FGA_STORE_ID="${STORE_ID}" \
  ONTO_FGA_MODEL_ID="${MODEL_ID}" \
  fga-sync --once

echo "[examples-bootstrap] All 3 examples (mro, supply_chain, enterprise_agent) are published, registered, and seeded!"
