GO ?= go
COMPOSE ?= docker compose -f docker-compose.dev.yaml
BACKUP_COMPOSE ?= $(COMPOSE) -f docker-compose.backup.yaml
TEST_DSN ?= postgres://onto:onto@localhost:5432/ontology?sslmode=disable

.PHONY: web-install web-build web-dev console-install console-build console-test console-dev supply-chain-install supply-chain-build supply-chain-dev enterprise-workbench-install enterprise-workbench-build enterprise-workbench-dev validate-supply-chain publish-supply-chain validate-enterprise-agent publish-enterprise-agent tidy fmt vet test test-integration build build-arm64 build-loong64 validate-example sarif-example diff-server ddl-example lint dev-up dev-down dev-reset backup-up restore-drill test-restore dev-full-up dev-full-down dev-full-logs run-oms run-action publish-example run-action-fga fga-init fga-sync-once run-indexer run-query run-mcp sdk-example test-runtimes run-py-functions obs-up obs-down docker-build offline-package test-offline test-upgrade helm-lint run-query-fga run-indexer-loop run-fga-sync-loop loadtest-ontology loadtest-seed loadtest-reopen loadtest-actions loadtest-actions-writeback loadtest-query loadtest-paging loadtest-indexer run-graphql openapi-example openapi-lint sdk-example-python sdk-example-java ratelimit-up ratelimit-down search-up search-down functions-up functions-down

tidy:
	$(GO) mod tidy

fmt:
	gofmt -w ./cmd ./internal ./pkg ./examples ./schemas

vet:
	$(GO) vet ./...
	$(GO) vet -tags integration ./...

test:
	$(GO) test ./... -cover

# The packages are found by their tests, so that CI runs a new one without anybody adding it here.
INTEGRATION_PACKAGES = $(shell grep -rlE '^//go:build integration|ONTO_TEST_' --include='*_test.go' internal | xargs -n1 dirname | sort -u | sed 's|^|./|')

# Needs `make dev-up`. WARNING: drops and recreates schema "obj" in TEST_DSN.
# -p 1: the packages share one database and each resets its schemas, so they must not run
# concurrently. Without it, parallel CREATE TABLE on the same names races and fails with
# "duplicate key value violates unique constraint pg_type_typname_nsp_index". CI runs this target too.
test-integration:
	ONTO_TEST_DSN='$(TEST_DSN)' ONTO_TEST_TEMPORAL=$${ONTO_TEST_TEMPORAL-localhost:7233} ONTO_TEST_FGA_URL=$${ONTO_TEST_FGA_URL-http://localhost:8090} $(GO) test -tags integration -count=1 -p 1 $(TEST_FLAGS) $(INTEGRATION_PACKAGES)

run-oms: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_AUTH_DEV_HEADERS=true ./bin/oms

# Dev only: authorization disabled. Use ONTO_FGA_URL/ONTO_FGA_STORE_ID for real checks.
run-action: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ONTO_AUTHZ_ALLOW_ALL=true ONTO_AUTH_DEV_HEADERS=true \
	ONTO_TEMPORAL_HOSTPORT=localhost:7233 ONTO_WEBHOOK_ALLOWED_HOSTS=localhost,mro.internal ./bin/action-service --role=all

build:
	$(GO) build -trimpath -o bin/ontoctl ./cmd/ontoctl
	$(GO) build -trimpath -o bin/oms ./cmd/oms
	$(GO) build -trimpath -o bin/action-service ./cmd/action-service
	$(GO) build -trimpath -o bin/indexer ./cmd/indexer
	$(GO) build -trimpath -o bin/query-service ./cmd/query-service
	$(GO) build -trimpath -o bin/fga-sync ./cmd/fga-sync
	$(GO) build -trimpath -o bin/recovery ./cmd/recovery
	$(GO) build -trimpath -o bin/mcp-server ./cmd/mcp-server
	$(GO) build -trimpath -o bin/graphql-gateway ./cmd/graphql-gateway
	$(GO) build -trimpath -o bin/automate-service ./cmd/automate-service
	$(GO) build -trimpath -o bin/workbench-service ./cmd/workbench-service
	$(GO) build -trimpath -o bin/iam-service ./cmd/iam-service
	$(GO) build -trimpath -o bin/agent-service ./cmd/agent-service
	$(GO) build -trimpath -o bin/onto-agent ./cmd/onto-agent
	$(GO) build -trimpath -o bin/mro-functions ./examples/ontology/functions
	$(GO) build -trimpath -o bin/supply-chain-functions ./examples/supply-chain/functions
	$(GO) build -trimpath -o bin/enterprise-agent-functions ./examples/enterprise-agent/functions
	$(GO) build -trimpath -o bin/seed ./cmd/seed

# Pure-Go zero-CGO cross-compilation verification for Chinese domestic CPU architectures.
build-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath ./cmd/...

build-loong64:
	GOOS=linux GOARCH=loong64 CGO_ENABLED=0 $(GO) build -trimpath ./cmd/...

validate-example: build
	./bin/ontoctl validate examples/ontology --schema

validate-supply-chain: build
	./bin/ontoctl validate examples/supply-chain --schema

publish-supply-chain: build
	ONTO_ACTOR_GROUPS=sys_admin ./bin/ontoctl publish examples/supply-chain --oms http://localhost:8080 --git-commit $$(git rev-parse HEAD 2>/dev/null || echo dev) --actor dev@local

validate-enterprise-agent: build
	./bin/ontoctl validate examples/enterprise-agent --schema

publish-enterprise-agent: build
	ONTO_ACTOR_GROUPS=sys_admin ./bin/ontoctl publish examples/enterprise-agent --oms http://localhost:8080 --git-commit $$(git rev-parse HEAD 2>/dev/null || echo dev) --actor dev@local

# SARIF 2.1.0 of the example ontology's diagnostics (what CI uploads to code scanning).
sarif-example: build
	./bin/ontoctl validate examples/ontology --schema --format sarif > ontoctl.sarif || true
	@echo wrote ontoctl.sarif

# Compare examples/ontology with the active version on a running OMS (make run-oms).
diff-server: build
	./bin/ontoctl diff examples/ontology --against-server http://localhost:8080 --actor dev

ddl-example: build
	./bin/ontoctl ddl examples/ontology

lint:
	golangci-lint run ./...

dev-up:
	$(COMPOSE) up -d --wait postgres openfga rustfs temporal temporal-ui mock-mro
	$(COMPOSE) run --rm migrate
	$(MAKE) fga-init

# Full-stack Docker Compose dev deployment (all infra + Go services + 3 example ontologies/functions + 4 Nginx web apps).
dev-full-up:
	COMPOSE_PARALLEL_LIMIT=1 $(COMPOSE) up -d --build

dev-full-down:
	$(COMPOSE) down

dev-full-logs:
	$(COMPOSE) logs -f --tail=100

# Idempotent: creates the OpenFGA store, uploads deploy/openfga/model.json if it changed, seeds dev
# tuples, and writes the IDs to .env.fga (source it, or let the run-* targets include it).
fga-init: build
	./bin/ontoctl fga init examples/ontology --fga-url http://localhost:8090 --model examples/enterprise-agent/openfga-model.json --seed examples/enterprise-agent/openfga-tuples.json > .env.fga
	@cat .env.fga

# The infrastructure of dev-up with continuous backups (docs/backup-and-restore.md).
backup-up: build
	$(BACKUP_COMPOSE) up -d --build --wait postgres openfga rustfs temporal temporal-ui mock-mro postgres-backup
	$(BACKUP_COMPOSE) run --rm migrate
	$(MAKE) fga-init
	ONTO_S3_ENDPOINT=http://localhost:9000 ONTO_S3_BUCKET=ontology-attachments ONTO_S3_ACCESS_KEY=onto ONTO_S3_SECRET_KEY=ontorustfssecret ./bin/seed s3-init
	$(BACKUP_COMPOSE) up -d --wait attachments-backup

# Restores the backups into containers of their own and checks them: those of backup-up, or those that ONTO_BACKUP_* name.
restore-drill:
	$(BACKUP_COMPOSE) build recovery
	./deploy/backup/restore-drill.sh $(if $(TIME),"$(TIME)")

# Loses and restores a whole platform with docker compose. Takes about five minutes.
test-restore:
	ONTO_TEST_BACKUPS=1 $(GO) test -tags integration -count=1 -timeout 15m -v -run TestRestoreFromBackups ./internal/e2e/

dev-down:
	$(COMPOSE) down

dev-reset:
	$(COMPOSE) down -v

# Publish the example ontology to a local OMS (make run-oms first).
publish-example: build
	ONTO_ACTOR_GROUPS=sys_admin ./bin/ontoctl publish examples/ontology --oms http://localhost:8080 --git-commit $$(git rev-parse HEAD 2>/dev/null || echo dev) --actor dev@local

# One sync round against the dev database (source tables in schema public).
run-indexer: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_SOURCE_MRO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ./bin/indexer --once

# Dev only: authorization disabled. Spec 7.2's Automate: polls edits.outbox for event triggers and
# a cron scheduler for schedule triggers; set ONTO_METRICS_ADDR for /healthz and /metrics (it has
# no business HTTP API of its own, see cmd/automate-service's doc comment). Write-back actions run
# on action-service's Temporal worker, so start `make run-action` first; start it with ONTO_AUTOMATE_ENABLED=true to
# schedule actions. Function steps call query-service (`make run-query`).
run-automate: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ONTO_AUTHZ_ALLOW_ALL=true ONTO_METRICS_ADDR=:9099 \
	ONTO_AUTH_DEV_HEADERS=true ONTO_QUERY_URL=http://localhost:8082 \
	ONTO_TEMPORAL_HOSTPORT=localhost:7233 ./bin/automate-service

# Dev only: authorization disabled, dev identity headers. Example:
#   curl -s -X POST localhost:8082/api/v1/ontologies/mro/objects/WorkOrder/search -H 'X-Actor: alice' -d '{"pageSize":10}'
run-query: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ONTO_AUTHZ_ALLOW_ALL=true ONTO_AUTH_DEV_HEADERS=true \
	ONTO_CLEARANCE_GROUPS=finance=CONFIDENTIAL ./bin/query-service

# Full OpenFGA reconcile against the dev stack (store id from `fga store create`).
fga-sync-once: build
	. ./.env.fga && ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ./bin/fga-sync --once

# Action service with real OpenFGA checks (needs `make dev-up` and `make fga-sync-once` first).
run-action-fga: build
	. ./.env.fga && ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ONTO_AUTH_DEV_HEADERS=true \
	ONTO_TEMPORAL_HOSTPORT=localhost:7233 ONTO_WEBHOOK_ALLOWED_HOSTS=localhost,mro.internal ./bin/action-service --role=all

# MCP endpoint for agents at http://127.0.0.1:8083/mcp (needs run-oms, run-query, run-action).
run-mcp: build
	ONTO_OMS_URL=http://localhost:8080 ONTO_AUTH_DEV_HEADERS=true \
	ONTO_MCP_CONFIRM_SECRET=$$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n') ./bin/mcp-server

# Generate the TypeScript SDK for the example ontology and type-check it (needs Node).
sdk-example: build
	./bin/ontoctl sdk generate examples/ontology --out examples/sdk/mro.ts
	npx --yes -p typescript@5.6 tsc -p examples/sdk/tsconfig.json

# Python and Java SDKs for the example ontology, type-checked as in CI (needs mypy / a JDK 17+).
sdk-example-python: build
	./bin/ontoctl sdk generate examples/ontology --lang python --out examples/sdk/python/mro.py
	cd examples/sdk/python && python3 -m mypy usage.py

sdk-example-java: build
	./bin/ontoctl sdk generate examples/ontology --lang java --out examples/sdk/java/MroOntology.java
	javac -encoding UTF-8 -Xlint:all -d build/java-sdk examples/sdk/java/MroOntology.java examples/sdk/java/Usage.java

# OpenAPI: the per-ontology document, and a lint of it plus the three service documents (needs Node 20.19+/22.12+).
openapi-example: build
	./bin/ontoctl openapi generate examples/ontology --out examples/openapi/mro.json

openapi-lint: openapi-example
	npx --yes @redocly/cli@2 lint --config api/openapi/redocly.yaml api/openapi/oms.yaml api/openapi/action.yaml api/openapi/query.yaml api/openapi/iam.yaml examples/openapi/mro.json

# GraphQL at http://localhost:8084/graphql (needs run-oms, run-query, run-action). Example:
#   curl -s localhost:8084/graphql -H 'Content-Type: application/json' -H 'X-Actor: alice' \
#     -d '{"query":"{ workOrderSearch(pageSize: 5) { data { pk status aircraft { tailNumber } } } }"}'
run-graphql: build
	ONTO_OMS_URL=http://localhost:8080 ONTO_AUTH_DEV_HEADERS=true ./bin/graphql-gateway

test-runtimes:
	python3 runtimes/python/test_runtime.py
	node --experimental-strip-types --test runtimes/typescript/runtime.test.ts

run-py-functions:
	python3 runtimes/python/example_functions.py

# Optional local observability stack (OTel collector, Jaeger, Prometheus, Grafana on :3000).
# Then run services with ONTO_OTEL_ENDPOINT=localhost:4317; indexer/fga-sync also need
# ONTO_METRICS_ADDR=:9464 / :9465 to be scraped.
obs-up:
	$(COMPOSE) --profile observability up -d otel-collector jaeger prometheus grafana

obs-down:
	$(COMPOSE) --profile observability stop otel-collector jaeger prometheus grafana

ratelimit-up:
	$(COMPOSE) --profile ratelimit up -d redis

ratelimit-down:
	$(COMPOSE) --profile ratelimit stop redis

search-up:
	$(COMPOSE) --profile search up -d opensearch

search-down:
	$(COMPOSE) --profile search stop opensearch

functions-up:
	$(COMPOSE) --profile functions up -d --build py-functions ts-functions

functions-down:
	$(COMPOSE) --profile functions stop py-functions ts-functions

# The version of the next release, see docs/releasing.md.
VERSION ?= $(shell sed -n 's/^version: //p' deploy/helm/ontology/Chart.yaml)

# All images of a release, see docker-bake.hcl.
ARCH ?= $(shell uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')

docker-build:
	VERSION=$(VERSION) PLATFORMS="linux/$(ARCH)" docker buildx bake

# The package for installing without internet (docs/offline-installation.md), from the images of docker-build.
offline-package:
	ARCH=$(ARCH) deploy/offline/build.sh dist

# Follows docs/offline-installation.md with that package in a k3s cluster without internet. Needs Docker, 8 GB of memory
# and 15 GB of disk. Run it in CI or in a virtual machine: it can disturb the other containers of the machine.
test-offline:
	deploy/offline/test.sh dist/ontology-offline-$(VERSION)-$(ARCH).tar

# Installs the previous release, puts data into it and upgrades it to this version. Drops and recreates the databases
# e2e_* next to TEST_DSN.
test-upgrade:
	ONTO_TEST_DSN='$(TEST_DSN)' ONTO_TEST_FGA_URL=$${ONTO_TEST_FGA_URL-http://localhost:8090} $(GO) test -tags integration -count=1 -timeout 15m -v -run 'TestUpgrade$$' ./internal/e2e/

helm-lint:
	helm lint deploy/helm/dependencies --set existingSecret=ontology-secrets
	helm lint deploy/helm/ontology --set secrets.existingSecret=ontology-secrets
	helm template ontology deploy/helm/ontology --set secrets.existingSecret=ontology-secrets \
	  --set networkPolicy.enabled=true --set metrics.serviceMonitor.enabled=true \
	  --set metrics.prometheusRule.enabled=true --set metrics.grafanaDashboard.enabled=true \
	  --set runtimes.python.enabled=true --set runtimes.typescript.enabled=true \
	  --set components.automate.enabled=true \
	  --set storage.s3.endpoint=https://s3.example.com --set backup.attachments.enabled=true \
	  --set backup.attachments.destination.endpoint=https://s3.backup.example.com --set backup.attachments.destination.bucket=ontology \
	  --set security.cryptoProfile=gm --set tlcp.enabled=true --set tlcp.secretName=ontology-tlcp-certs \
	  --set recovery.enabled=true > /dev/null

# ---------- load tests (loadtest/README.md) ----------
K6 ?= k6
LOADTEST_ONTOLOGY := loadtest/.ontology
SEED_ARGS ?=
PROBE_ARGS ?=
BENCH_ARGS ?=
K6_ARGS ?=

# Query service with real OpenFGA checks and permission push-down (ONTO_QUERY_PUSHDOWN=off to compare).
run-query-fga: build
	. ./.env.fga && ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ONTO_AUTH_DEV_HEADERS=true \
	ONTO_CLEARANCE_GROUPS=finance=CONFIDENTIAL ./bin/query-service

# Continuous indexer / fga-sync with short intervals, for latency measurements.
run-indexer-loop: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_SOURCE_MRO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 \
	ONTO_INDEXER_INTERVAL=1s ./bin/indexer

run-fga-sync-loop: build
	. ./.env.fga && ONTO_DB_DSN='$(TEST_DSN)' ONTO_OMS_URL=http://localhost:8080 ONTO_FGA_SYNC_INTERVAL=1s \
	ONTO_FGA_FULL_INTERVAL=10s ./bin/fga-sync

# Publish the example ontology plus the load-test action types (needs make run-oms).
loadtest-ontology: build
	rm -rf $(LOADTEST_ONTOLOGY) && mkdir -p $(LOADTEST_ONTOLOGY)
	cp -R examples/ontology/. $(LOADTEST_ONTOLOGY)/
	cp loadtest/ontology-overlay/action-types/*.yaml $(LOADTEST_ONTOLOGY)/action-types/
	cp loadtest/ontology-overlay/webhooks-loadtest.yaml $(LOADTEST_ONTOLOGY)/
	./bin/ontoctl validate $(LOADTEST_ONTOLOGY)
	ONTO_ACTOR_GROUPS=sys_admin ./bin/ontoctl publish $(LOADTEST_ONTOLOGY) --oms http://localhost:8080 --git-commit loadtest --actor dev@local

# Source rows, FGA user tuples and loadtest/data/seed.json; then run-indexer and fga-sync-once.
loadtest-seed: build
	. ./.env.fga && ONTO_SOURCE_MRO_DB_DSN='$(TEST_DSN)' ./bin/seed data $(SEED_ARGS)

loadtest-reopen: build
	ONTO_SOURCE_MRO_DB_DSN='$(TEST_DSN)' ./bin/seed reopen
	$(MAKE) run-indexer

loadtest-actions:
	mkdir -p loadtest/results
	$(K6) run -e ACTION=assignWorkOrderLocal --summary-export loadtest/results/actions-local.json $(K6_ARGS) loadtest/k6/actions.js

loadtest-actions-writeback:
	mkdir -p loadtest/results
	$(K6) run -e ACTION=assignWorkOrderMock --summary-export loadtest/results/actions-writeback.json $(K6_ARGS) loadtest/k6/actions.js

loadtest-query:
	mkdir -p loadtest/results
	$(K6) run --summary-export loadtest/results/query.json $(K6_ARGS) loadtest/k6/query.js

loadtest-paging:
	mkdir -p loadtest/results
	$(K6) run --summary-export loadtest/results/paging.json $(K6_ARGS) loadtest/k6/paging.js

loadtest-indexer: build
	ONTO_SOURCE_MRO_DB_DSN='$(TEST_DSN)' ./bin/seed indexer-probe $(PROBE_ARGS)

loadtest-incremental-sync: build
	ONTO_DB_DSN='$(TEST_DSN)' ONTO_SOURCE_MRO_DB_DSN='$(TEST_DSN)' ./bin/seed incremental-bench $(BENCH_ARGS)

# MRO demo frontend (web/mro-app). web-dev proxies /graphql and /query to the local services.
web-install:
	cd web/mro-app && npm install --no-audit --no-fund --no-package-lock

web-build: web-install
	cd web/mro-app && npx tsc --noEmit -p tsconfig.json && npx vite build

web-dev: web-install
	cd web/mro-app && npx vite

# Universal metadata-driven Ontology Console (web/console).
console-install:
	cd web/console && npm install --no-audit --no-fund --no-package-lock

console-build: console-install
	cd web/console && npx tsc --noEmit -p tsconfig.json && npx vite build

console-test: console-install
	cd web/console && npx vitest run

console-dev: console-install
	cd web/console && npx vite

# Palantir-style Supply Chain Control Tower Workshop frontend (web/supply-chain-app).
supply-chain-install:
	cd web/supply-chain-app && npm install --no-audit --no-fund --no-package-lock

supply-chain-build: supply-chain-install
	cd web/supply-chain-app && npx tsc --noEmit -p tsconfig.json && npx vite build

supply-chain-dev: supply-chain-install
	cd web/supply-chain-app && npx vite

# Enterprise Agent Workbench frontend (web/enterprise-workbench).
enterprise-workbench-install:
	cd web/enterprise-workbench && npm install --no-audit --no-fund --no-package-lock

enterprise-workbench-build: enterprise-workbench-install
	cd web/enterprise-workbench && npx tsc --noEmit -p tsconfig.json && npx vite build

enterprise-workbench-dev: enterprise-workbench-install
	cd web/enterprise-workbench && npx vite
