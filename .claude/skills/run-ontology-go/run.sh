#!/usr/bin/env bash
set -euo pipefail

skill=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
cd "$skill/../../.."
root=$PWD
app=$root/web/mro-app
port=${MRO_PORT:-5173}
fail() { printf '%s\n' "$*" >&2; exit 1; }
[[ $port =~ ^[1-9][0-9]{3,4}$ ]] && (( port >= 1024 && port <= 65528 )) ||
  fail 'MRO_PORT must be between 1024 and 65528.'
base=http://127.0.0.1:$port
http() { curl --noproxy '*' --max-time 5 -fsS "$@"; }
smoke() {
  http "$base/graphql" -H 'Content-Type: application/json' -H 'X-Actor: alice' -H 'X-Actor-Groups: engineer' \
    --data '{"query":"{ workOrderSearch(pageSize: 100) { data { workOrderId summary aircraft { tailNumber } } } }"}' |
    node -e 'const body = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
      const order = body.data?.workOrderSearch?.data?.find(row => row.workOrderId === "WO-1");
      if (body.errors || order?.aircraft?.tailNumber !== "B-1234") {
        console.error(JSON.stringify(body)); process.exit(1);
      }
      console.log(`${order.workOrderId}: ${order.summary} (${order.aircraft.tailNumber})`);'
}
case ${1:-start} in
  smoke) smoke; exit ;;
  start) ;;
  *) fail "Usage: $0 [start|smoke]" ;;
esac

for tool in docker go git node npm curl timeout ss flock awk; do
  command -v "$tool" >/dev/null || fail "Missing prerequisite: $tool"
done
state=$root/build/mro-run-$port
mkdir -p "$state/bin"
exec 9>"$state/run.lock"
flock -n 9 || fail "An MRO launch is already running on port $port."
for ((p=port; p<=port+7; p++)); do
  if ss -H -ltn "sport = :$p" | grep -q .; then
    fail "TCP port $p is occupied. Choose an unused MRO_PORT with seven free ports after it."
  fi
done

oms_port=$((port+1))
action_port=$((port+2))
query_port=$((port+3))
graphql_port=$((port+4))
export MRO_DB_PORT=$((port+5)) MRO_TEMPORAL_PORT=$((port+6)) MRO_MOCK_PORT=$((port+7))
dsn="postgres://onto:onto@127.0.0.1:$MRO_DB_PORT/ontology?sslmode=disable"
oms_url="http://127.0.0.1:$oms_port"
compose=(docker compose --env-file /dev/null -p "ontology-mro-$port" \
  -f "$root/docker-compose.dev.yaml" -f "$skill/compose.local.yaml")

npm --prefix "$app" install --no-package-lock --no-audit --no-fund
"$app/node_modules/.bin/tsc" --project "$app/tsconfig.json" --noEmit
go build -trimpath -o "$state/bin/" ./cmd/{ontoctl,oms,query-service,action-service,graphql-gateway,indexer}

pids=()
local_ontology=$(mktemp -d "$state/ontology.XXXXXX")
cleanup() {
  if ((${#pids[@]})); then
    kill "${pids[@]}" 2>/dev/null || true
    wait "${pids[@]}" 2>/dev/null || true
  fi
  "${compose[@]}" down --timeout 10 || true
  rm -rf -- "$local_ontology"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

"${compose[@]}" up -d --wait --wait-timeout 90 postgres temporal mock-mro
for ((attempt=0; ; attempt++)); do
  if http -X PUT "http://127.0.0.1:$MRO_MOCK_PORT/mockserver/status" >/dev/null 2>&1; then break; fi
  (( attempt < 29 )) || fail "Mock MRO not ready on port $MRO_MOCK_PORT"
  sleep 1
done
"${compose[@]}" run --rm migrate
# Temporal can be running before the default namespace has been registered.
for ((attempt=0; ; attempt++)); do
  if timeout 5 "${compose[@]}" exec -T temporal bash -ec \
    'read -r ip _ <<< "$(hostname -i)"; temporal operator namespace describe --address "$ip:7233" --namespace default' \
    >"$state/temporal.log" 2>&1; then
    break
  fi
  (( attempt < 29 )) || fail "Temporal namespace not ready; see $state/temporal.log"
  sleep 1
done

# Don't inherit unrelated ONTO_*/VAULT_* settings from another environment.
local_env=(env -i "PATH=$PATH" "HOME=$HOME" "ONTO_DB_DSN=$dsn" ONTO_AUTH_DEV_HEADERS=true)
start_api() {
  local bin=$1 api_port=$2
  shift 2
  "${local_env[@]}" "ONTO_SERVER_ADDR=127.0.0.1:$api_port" "$@" 9>&- >"$state/$bin.log" 2>&1 &
  local pid=$!
  pids+=("$pid")
  ready "http://127.0.0.1:$api_port/healthz" "$pid" "$state/$bin.log"
}
ready() {
  local url=$1 pid=$2 log=$3
  for ((i=0; i<30; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    if http "$url" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  tail -n 30 "$log" >&2
  fail "Service not ready at $url; see $log"
}

start_api oms "$oms_port" "ONTO_QUERY_URL=http://127.0.0.1:$query_port" "$state/bin/oms"
cp -R examples/ontology/. "$local_ontology/"
bash "$root/deploy/dev/local-webhooks.sh" "$local_ontology" "http://localhost:$MRO_MOCK_PORT" > "$local_ontology/webhooks.tmp"
mv -- "$local_ontology/webhooks.tmp" "$local_ontology/webhooks.yaml"
"${local_env[@]}" ONTO_ACTOR_GROUPS=sys_admin "$state/bin/ontoctl" publish "$local_ontology" --oms "$oms_url" \
  --git-commit "$(git rev-parse HEAD)" --actor dev@local
cat examples/ontology/seed.sql "$skill/demo.sql" | "${compose[@]}" exec -T postgres psql -q -v ON_ERROR_STOP=1 -U onto -d ontology
"${local_env[@]}" "ONTO_OMS_URL=$oms_url" "ONTO_SOURCE_MRO_DB_DSN=$dsn" "$state/bin/indexer" --once

start_api query-service "$query_port" "ONTO_OMS_URL=$oms_url" ONTO_AUTHZ_ALLOW_ALL=true "$state/bin/query-service"
start_api action-service "$action_port" "ONTO_OMS_URL=$oms_url" ONTO_AUTHZ_ALLOW_ALL=true \
  "ONTO_TEMPORAL_HOSTPORT=127.0.0.1:$MRO_TEMPORAL_PORT" ONTO_WEBHOOK_ALLOWED_HOSTS=localhost \
  "$state/bin/action-service" --role=all
start_api graphql-gateway "$graphql_port" "ONTO_OMS_URL=$oms_url" \
  "ONTO_QUERY_URL=http://127.0.0.1:$query_port" "ONTO_ACTION_URL=http://127.0.0.1:$action_port" "$state/bin/graphql-gateway"
(
  cd "$app"
  exec env "MRO_PORT=$port" VITE_GRAPHQL_URL=/graphql VITE_QUERY_URL=/query VITE_ACTOR=alice VITE_ACTOR_GROUPS=engineer \
    "$app/node_modules/.bin/vite" --config "$skill/vite.config.mjs"
) 9>&- >"$state/vite.log" 2>&1 &
pids+=("$!")
ready "$base/" "$!" "$state/vite.log"
smoke
printf 'MRO ready: %s/ (launcher PID: %s; logs: %s)\n' "$base" "$$" "$state"
wait -n "${pids[@]}" || fail "A service exited; see $state"
fail "A service exited unexpectedly; see $state"
