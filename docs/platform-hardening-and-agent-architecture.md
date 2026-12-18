# Platform Hardening, Pluggable Function Runtimes & AI Agent Architecture

This document defines the unified target architecture for `ontology-go`:
1. **Multi-Ontology Kernel Hardening** — physical table/schema isolation, ontology-scoped audit/outbox/automate/OpenFGA pipelines, atomic attachment binding, O(1) scenario SQL overlays, multiplexed PostgreSQL listeners, and CEL compilation caching.
2. **Pluggable Function Runtime Architecture** — removing all domain business functions from core binaries (`action-service`, `query-service`), introducing public `pkg/functionsdk`, dynamic OMS runtime registration with PostgreSQL `NOTIFY` hot-reload, declarative CEL query functions, and full zero-trust callback/redaction parity.
3. **Claude Code-Inspired AI Agent Platform** — unified pure-Go `internal/agent` + `cmd/agent-service` (`:8086`), multi-ontology `cmd/mcp-server`, `cmd/onto-agent` CLI (Bubbletea TUI REPL + headless `-p` mode), and streaming Web Agent surfaces in `web/enterprise-workbench` (`:5176`) and `web/console` (`:5174`).

---

## 1. High-Level Architecture

```mermaid
flowchart TB
  subgraph Surfaces["Interactive & Automated Surfaces"]
    CLI["cmd/onto-agent (Bubbletea TUI + -p headless)\nDev Workspace Jail + Diff Approval + Local Hooks"]
    WBUI["web/enterprise-workbench (:5176)\nIn-Task Streaming Agent + Cross-Role Approval"]
    CONS["web/console (:5174)\nAIP Agent Studio + Runtime Registry Monitor"]
    EXT["External MCP Clients"]
  end

  subgraph ControlAndAgent["Agent & MCP Control Layer"]
    AGENT["cmd/agent-service (:8086)\nAgentic Loop · Compaction · Subagents · Skills · Hooks · PG Persistence"]
    MCP["cmd/mcp-server (:8083)\nMulti-Ontology /api/v1/ontologies/{ont}/mcp"]
    LLM["Unified LLM Providers\nAnthropic SDK (Caching+Thinking) | OpenAI-Compat SDK | Deterministic Ontology Planner"]
  end

  subgraph CoreKernel["Zero-Domain Core Platform Kernel"]
    OMS["cmd/oms (:8080)\nOntology Registry + Dynamic Function Runtime Registry"]
    ACT["cmd/action-service (:8081)\nRules · CoW Scenarios · Atomic Attachments · Remote Runtime Proxy"]
    QRY["cmd/query-service (:8082)\nObjectSets · CEL Query Functions · Context Packager · Remote Runtime Proxy"]
    AUTO["cmd/automate-service (:9099)\nOntology-Scoped Partitioned Outbox & Cron"]
    FGAS["cmd/fga-sync\nOntology-Scoped Outbox & Reconciler"]
  end

  subgraph DomainPlugins["Decoupled Domain Function Runtimes (pkg/functionsdk | Python | TS)"]
    FN_MRO["examples/ontology/functions (mro_fn)"]
    FN_SC["examples/supply-chain/functions (supply_chain_fn)"]
    FN_EA["examples/enterprise-agent/functions (enterprise_fn)\n+ workbench-service Excel/MinIO companion"]
  end

  subgraph Infra["State, Authz & Object Storage"]
    PG[("PostgreSQL 19 + PostGIS\nobj.<ont>__* | edits.* | oms.* | agent.*")]
    FGA[("OpenFGA\nPer-Ontology Store / Namespaced Types")]
    S3[("MinIO / S3\nAttachments & Tool Spill")]
    TMP[("Temporal\nDurable Write-Back Sagas")]
  end

  CLI --> AGENT
  WBUI --> AGENT
  CONS --> AGENT
  EXT --> MCP
  AGENT --> LLM
  AGENT --> QRY
  AGENT --> ACT
  AGENT --> MCP
  MCP --> QRY
  MCP --> ACT
  ACT --> FN_MRO
  ACT --> FN_SC
  ACT --> FN_EA
  QRY --> FN_MRO
  QRY --> FN_SC
  QRY --> FN_EA
  OMS --> PG
  ACT --> PG
  QRY --> PG
  AGENT --> PG
  ACT --> TMP
  ACT --> FGA
  QRY --> FGA
  FGAS --> FGA
  ACT --> S3
  QRY --> S3
```

---

## 2. Multi-Ontology Kernel Hardening

### 2.1 Physical Storage & State Isolation (`migrations/000015_multi_ontology_isolation.{up,down}.sql`)
- **Object & Link Table Namespacing**:
  - `spec.Compile` stamps `TableName = fmt.Sprintf("obj.%s__%s", ToSnake(ontology), ToSnake(apiName))` (while keeping safe backwards-compatibility migration helpers for existing `mro`/`supply_chain`/`enterprise_agent` tables or clean table renaming on upgrade so zero collisions can occur when two ontologies define `Task`, `Order`, or `User`).
  - M:N link tables use `obj.<ont_snake>__link_<link_snake>` and indexes `ix_<ont_snake>__<table>_<col>`.
- **Ontology-Scoped Operational Tables**:
  - `edits.object_edit`: add `ontology TEXT NOT NULL DEFAULT ''`, index `(ontology, object_type, object_pk, edited_at DESC)`, scope `renameEditHistory` and `ListEdits` by `ontology`.
  - `edits.outbox`: add `ontology TEXT NOT NULL DEFAULT ''`, index `(ontology, id)` so `fga-sync` and `automate-service` poll strictly within their ontology.
  - `edits.action_run`: replace unique constraint `action_run_idem` with `(ontology, actor_id, action_type, idempotency_key)`; verify `run.ontology == routeOntology` in `GetRun` and `getRunEdits`.
  - `authz.sync_cursor`: key cursors per ontology (`fga:<ontology>`).
  - `authz.derived_tuple`: add `ontology TEXT NOT NULL DEFAULT ''` to primary key `(ontology, object_type, object_pk, fga_user, relation)`.
  - `automate.partition_cursor`: primary key `(ontology, partition_id)`.
  - `automate.schedule_tick`: primary key `(ontology, automation, scheduled_at)`.
  - `automate.run`: add `ontology TEXT NOT NULL DEFAULT ''`.
  - Rate limiter keys: `ontology + "\x00" + actor.ID + "\x00" + actionType`.

### 2.2 OpenFGA Multi-Ontology Isolation & Reliability
- Support per-ontology store overrides via `ONTO_FGA_STORES=mro=<storeId>,enterprise_agent=<storeId>` (falling back to default `ONTO_FGA_STORE_ID`), plus optional `ONTO_FGA_TOKEN` bearer authentication on all runtime HTTP calls (`Check`, `WriteTuples`, `ListObjects`, `ReadTuples`, `LoadModel`).
- Never mutate `OpenFGA.ModelID` when configured empty; refresh `FGAModel` on cache invalidation events rather than permanently pinning the startup model.
- Scope `VisibleSets` cache keys by `(ontology, user, relation, fgaType)`.
- Standardize cache invalidation on PostgreSQL channel `authz.TuplesChannel` (`"fga_tuples"`).

### 2.3 Core Engine Atomicity, Concurrency & Performance
- **Multiplexed Version Listener**: one persistent PostgreSQL `LISTEN oms_version` goroutine per `omsclient.Registry` dispatching `<ontology>:<version>` to existing caches; in `allowAny` mode, verify ontology existence via OMS before creating a cache entry.
- **OMS Publish Advisory Lock**: hold `pg_advisory_xact_lock` / session advisory lock across diff, DDL, and activation in `oms.Service.Publish`.
- **Atomic Attachment Binding**: move `edits.attachment` `STAGING -> BOUND` updates inside `PGCommitter`'s commit transaction so both synchronous actions and Temporal async write-backs bind attachments atomically.
- **O(1) Scenario Overlay SQL**: rewrite `overlayRelationSQL` to `LEFT JOIN edits.scenario_object_overlay` with typed JSONB extraction instead of per-object `UNION ALL` parameter expansion.
- **Compiled CEL Caching**: cache compiled `expr.Env` and CEL `Program`s in `action.Engine` keyed by `(ontology, version, checksum, actionType)`.
- **OpenSearch Bulk Error Integrity**: in `internal/search/sink.go`, fail the batch and hold `indexer.search_state` cursor on any non-404 per-document indexing error.
- **Scenario Commit Durability**: update `edits.scenario.status = 'COMMITTED'` atomically inside the commit transaction and route write-back scenarios through Temporal.

---

## 3. Pluggable Function Runtime Architecture

### 3.1 Zero-Domain Core Binaries & `pkg/functionsdk`
- Remove all domain functions (`mro`, `supply_chain`, `enterprise_agent`) from `cmd/action-service` and `cmd/query-service`. Core binaries remain 100% domain-agnostic.
- Provide `pkg/functionsdk` (pure Go public package):
  - `sdk := functionsdk.NewServer(opts)` with `RegisterAction(ref, handler)` and `RegisterQuery(ref, handler)`.
  - Implements the exact platform HTTP function contract:
    - `GET /healthz` — liveness probe.
    - `GET /functions` — introspection manifest listing registered action/query refs, descriptions, and SDK version.
    - `POST /functions/{ref}` — executes Action (returns `{"edits": [...]}`) or Query (returns `{"output": ...}`), supporting `422` (`ActionError` / `QueryError`) and `403` structured errors.
    - Typed `Reader` (`Get`, `Find`, `Aggregate`, `Search`) calling the per-invocation scoped callback URL (`reader.url` / `osdk.url`) with short-lived bearer token, automatically inheriting caller OpenFGA visibility, field redaction, and Scenario overlays.
- Move all three example domains into standalone runtime servers using `pkg/functionsdk`:
  - `examples/ontology/functions` (`runtime: mro_fn`)
  - `examples/supply-chain/functions` (`runtime: supply_chain_fn`)
  - `examples/enterprise-agent/functions` (`runtime: enterprise_fn`)

### 3.2 Dynamic OMS Runtime Registry (`migrations/000016_function_runtimes.{up,down}.sql`)
- Relax `spec` compiler `function.runtime` validation from fixed `{go, typescript, python}` to any valid lowercase identifier matching `^[a-z][a-z0-9_-]{0,63}$` (preserving full backwards compatibility with `go`, `typescript`, `python`).
- Add declarative CEL query function support on `FunctionType`: either `function: { runtime, ref }` OR `expression: "<CEL>"` (mutually exclusive, compiled and evaluated safely in-process inside `query-service`).
- Add PostgreSQL table `oms.function_runtime`:
  - `ontology TEXT NOT NULL`, `runtime_name TEXT NOT NULL`, `base_url TEXT NOT NULL`, `auth_token_ref TEXT`, `timeout_ms INT NOT NULL DEFAULT 10000`, `max_concurrency INT NOT NULL DEFAULT 0`, `status TEXT NOT NULL DEFAULT 'ACTIVE'`, `discovered_functions JSONB NOT NULL DEFAULT '[]'`, `updated_at TIMESTAMPTZ NOT NULL DEFAULT now()`, `PRIMARY KEY (ontology, runtime_name)`.
- OMS endpoints:
  - `PUT /api/v1/ontologies/{ont}/runtimes/{name}` (register/update + optional live `/functions` introspection probe + `PG NOTIFY oms_runtime`)
  - `GET /api/v1/ontologies/{ont}/runtimes`
  - `DELETE /api/v1/ontologies/{ont}/runtimes/{name}`
- `ontoctl runtime register|list|delete` CLI subcommands.
- Shared `internal/runtimeclient` registry used uniformly by `action-service`, `query-service`, and `automate-service`:
  - Resolves `(ontology, runtimeName)` from hot-reloaded OMS runtime table first, falling back to `ONTO_FUNCTION_RUNTIMES` env vars (supporting both `ont:name=url` and global `name=url`).
  - Identical timeout, concurrency semaphore, circuit breaker, isolated callback listener (`ONTO_FUNCTION_CALLBACK_ADDR`), `Authorization`/`Host` header stripping on webhooks, OSDK auth forwarding (`RawAuthHeader`), `action-service` property redaction (`ONTO_CLEARANCE_GROUPS`), and `checkEdits` caller authorization on non-parameter target objects.

### 3.3 Clean Write Boundaries in `workbench-service`
- Remove `DB *pgxpool.Pool` direct table writes from `internal/workbench/server.go`.
- Wire `auth.FromEnv` middleware onto `workbench-service` (rejecting unauthenticated calls unless dev headers are explicitly enabled; removing `"finance_zhang"` / `"alice"` / `"sys_admin_lin"` hardcoded shortcuts).
- Persist parsed reconciliation items, parsed questionnaire items, and bound source attachments exclusively via governed `action-service` Actions (`upsertReconciliationItems`, `upsertQuestionItems`, `bindKnowledgeSourceAttachment`).
- Publish OpenFGA admin invalidations to `authz.TuplesChannel` (`"fga_tuples"`).

---

## 4. Claude Code-Inspired AI Agent Architecture (`internal/agent`, `cmd/agent-service`, `cmd/onto-agent`)

### 4.1 Core Design Principles
1. **Single Streaming Agentic Loop**: `Model Stream -> Text/Thinking Deltas + ToolUse -> Parallel Read Batch / Sequential Write & Approval Gate -> Tool Result Guard -> Loop`.
2. **Zero-Trust Identity Propagation**: Every agent turn runs strictly under the invoking user's verified credentials (`Authorization` / `X-Actor` / `X-Actor-Groups`). Subagents inherit a strict subset of parent permissions and can never escalate privileges.
3. **Ontology-Native Safety**:
   - Permission modes: `plan` (read-only), `default` (read auto-allowed; single writes require approval; multi-step ontology writes auto-stage in a Copy-on-Write **Scenario** branch and surface a structured Diff approval card), `auto_safe` (low-risk non-confirmation writes auto-execute; `requireHumanConfirmation: true` always pauses).
   - Unbypassable invariants: OpenFGA object/field permissions, `RESTRICTED` redaction, `exposeToAgents: false`, and `D01 (L3/L4)` external LLM egress blocking.

### 4.2 Unified LLM Provider Layer (`internal/agent/provider/`)
- `Provider` interface with streaming `Stream(ctx, Request) (<-chan StreamEvent, error)` yielding typed `ThinkingDelta`, `TextDelta`, `ToolUseBlock`, `Usage`, and `Done`.
- Implementations:
  1. **Anthropic Provider** (`github.com/anthropics/anthropic-sdk-go`): native Messages streaming, Extended Thinking, automatic `cache_control: {"type": "ephemeral"}` breakpoints on static system prompt + tools + compacted history boundary.
  2. **OpenAI-Compatible Provider** (`github.com/openai/openai-go`): streaming Chat Completions with incremental tool-call delta assembly; works with OpenAI, DeepSeek, Qwen, Gemini OpenAI-compat, vLLM, and Ollama.
  3. **Deterministic Ontology Planner Provider**: zero-key built-in planner that executes the **exact same real Agentic Loop**, real ontology/workbench tool calls, subagent fan-out, CoW Scenario staging, and async human approval flow when no external API key is configured or when a `ModelBinding` is `UNAVAILABLE` (satisfying PRD T08/T18 graceful degradation).
- Every provider invocation checks `ModelBinding` status & `D01` classification policy and records token/cost metrics to `agent.turn`.

### 4.3 Context Engineering & Two-Tier Compaction (`internal/agent/context/`)
- **Layered System Prompt Assembly**:
  1. Static Core Agent Prompt (cached prefix).
  2. `ONTOLOGY.md` / `AGENTS.md` workspace & ontology instructions.
  3. Progressive Ontology Catalog (object/action/function names + one-line hints; full schemas loaded on demand via `ontology_describe`).
  4. Progressive Skill Index (`name + description` from `.ontology/skills/*/SKILL.md` and `examples/<ont>/skills/*/SKILL.md`; full content loaded via `skill_load`).
  5. Active Task Anchor (`taskId`, `entityCode`, `dataClassification`, active `scenarioId`) and user-scoped persistent memories (`agent.memory`).
- **Tier 1 Micro-Compaction (Tool Result Guard)**:
  - Any single tool result exceeding 12 KB is truncated to a head+tail preview while storing the complete payload as an addressable artifact (`spill_id`) readable via `tool_output_read(spill_id, offset, limit)`.
  - Older turn tool results beyond the recent window collapse to compact structured references.
- **Tier 2 Auto-Compaction (`/compact` & 80% Window Trigger)**:
  - Summarizes earlier turns into a structured checkpoint preserving: user objective, verified facts with object PKs/citations, pending plan steps, active `scenarioId`, and pending approvals.
  - Inserts a persisted `compaction_boundary` message in `agent.message` while preserving the full transcript for audit/UI replay.

### 4.4 Tool System, Subagents, Skills & Hooks (`internal/agent/tools/`, `subagent/`, `hooks/`, `skills/`)
- **Business Mode Tools (Web Default — Zero Host FS/Shell)**:
  - Dynamic ontology tools (mirroring `internal/mcp`): `ontology_describe`, `objects_get`, `objects_search`, `objects_links`, `objects_aggregate`, `objects_context`, `object_sets_*`, `interfaces_*`, `scenario_create/apply/diff/propose/discard`, `action_validate`, `action_<name>`, `function_<name>`.
  - Workbench domain tools (when ontology is `enterprise_agent`): `workbench_export_draft`, `workbench_list_samples`.
  - Agent meta-tools: `skill_load`, `memory_read`, `memory_write`, `subagent_run`, `tool_output_read`.
  - External MCP tools: `mcp__<server>__<tool>` via built-in Streamable HTTP (+ CLI stdio) MCP client.
- **Dev Mode Tools (CLI & Authorized Console Dev Mode)**:
  - Workspace-jailed `fs_read`, `fs_edit` (read-before-edit + Unified Diff approval), `fs_write`, `fs_glob`, `fs_grep`.
  - Allowlist-gated `bash_exec` (default `ask`, safe prefix allowlist e.g. `go test` / `./bin/ontoctl validate` / `git status`, destructive command denylist, timeout + output cap).
- **Subagents (`subagent_run`)**:
  - Supports parallel fan-out, max nesting depth `1`, independent persisted child `agent.session` (`parent_session_id`).
  - Built-in roles: `explorer` (read-only evidence gathering), `scenario_planner` (isolated CoW Scenario simulation + Diff report, cannot promote), `auditor` (independent compliance/edge-case reviewer).
- **Dual-Tier Hooks (`PreToolUse`, `PostToolUse`, `PreCompact`, `Stop`)**:
  - Server-side built-in Go/CEL hooks (always active in Web + CLI):
    - `data_classification_guard` (blocks L3/L4 egress to external LLMs)
    - `idempotency_enforcer` (injects deterministic `Idempotency-Key` on `action_*`)
    - `audit_attribution` (attaches `sessionId`/`turnId`/`onBehalfOf` headers)
    - `secret_redactor` (`PostToolUse` redaction of tokens/presigned signatures)
  - CLI local command hooks (dev mode only): JSON stdin/stdout with exit code `0` allow / `2` deny with feedback injected into the loop.

### 4.5 PostgreSQL Persistence & Async Cross-Role Approval (`migrations/000017_agent_sessions.{up,down}.sql`)
- `agent.session`: `session_id`, `parent_session_id`, `forked_from_session_id`, `forked_at_seq`, `ontology`, `task_id`, `actor_id`, `surface` (`web_workbench|web_console|cli`), `tool_domain` (`business|dev`), `permission_mode` (`plan|default|auto_safe`), `model_binding_id`, `active_scenario_id`, `status` (`IDLE|RUNNING|WAITING_APPROVAL|ABORTED|COMPLETED`), `title`, `total_input_tokens`, `total_output_tokens`, `total_cache_read_tokens`, `total_cost_cny`, `created_at`, `updated_at`.
- `agent.turn`: `turn_id`, `session_id`, `turn_number`, `status`, `provider`, `model`, `input_tokens`, `output_tokens`, `cache_read_tokens`, `cost_cny`, `error_message`, `started_at`, `finished_at`.
- `agent.message`: `message_id`, `session_id`, `turn_id`, `seq`, `role` (`system|user|assistant|tool|compaction`), `content_json`, `is_compaction_boundary`, `created_at`.
- `agent.tool_call`: `call_id`, `session_id`, `turn_id`, `tool_name`, `arguments_json`, `decision` (`AUTO_ALLOW|APPROVED|DENIED|BLOCKED_BY_HOOK|SCENARIO_STAGED`), `status`, `result_summary`, `spill_ref`, `duration_ms`, `created_at`.
- `agent.approval`: `approval_id`, `session_id`, `turn_id`, `call_id`, `ontology`, `task_id`, `requester_id`, `required_approver_role`, `kind` (`ACTION_EXECUTION|SCENARIO_PROMOTE|DEV_FILE_EDIT|DEV_BASH`), `title`, `summary`, `payload_json`, `diff_json`, `status` (`PENDING|APPROVED|REJECTED|EXPIRED`), `decided_by`, `decision_note`, `decided_at`, `created_at`.
- `agent.event`: append-only SSE event log (`event_id BIGSERIAL`, `session_id`, `event_type`, `payload_json`, `created_at`) enabling lossless browser reconnect via `Last-Event-ID`.
- `agent.memory`: `memory_id`, `user_id`, `ontology`, `scope`, `key`, `content`, `updated_at`, `PRIMARY KEY (user_id, ontology, scope, key)`.

### 4.6 HTTP / SSE API (`cmd/agent-service`, default `:8086`)
- `POST /api/v1/agent/sessions` — create session (bound to ontology, optional `taskId`, mode, domain)
- `GET /api/v1/agent/sessions` — list caller's sessions (filter by ontology/taskId)
- `GET /api/v1/agent/sessions/{id}` — session metadata, messages, tool calls, child subagent sessions, pending approvals
- `POST /api/v1/agent/sessions/{id}/messages` — append user message / steering instruction and kick off next turn
- `GET /api/v1/agent/sessions/{id}/events` — resumable SSE stream (`Last-Event-ID`)
- `POST /api/v1/agent/sessions/{id}/abort` — cooperatively cancel active turn & in-flight tools
- `POST /api/v1/agent/sessions/{id}/compact` — trigger manual `/compact` checkpoint
- `POST /api/v1/agent/sessions/{id}/fork` — fork new session from any historical `seq`
- `PATCH /api/v1/agent/sessions/{id}` — switch permission mode (`plan`/`default`/`auto_safe`) or model binding
- `GET /api/v1/agent/approvals` — list pending approvals actionable by caller (enabling cross-role review in `TodoCollabView`)
- `POST /api/v1/agent/approvals/{approvalId}/decide` — approve or reject (`{decision, note}`), automatically resuming the paused agent session
- `GET /api/v1/agent/skills` & `GET /api/v1/agent/hooks` & `GET /api/v1/agent/mcp-servers` — inspect discovered skills, active hooks, and external MCP connections

### 4.7 Who May Do What
- **Sessions**: only the owner sends messages, compacts or forks; administrators may also abort. Auditors, approvers and `sys_admin` can read a session when they hold its markings.
- **Approvals**: a request with an approver role needs someone in that role who did not request it; the requester can only withdraw it. A confirmation without a role belongs to the session owner alone. The approved step runs with the approver's credentials, everything after it with the owner's. If `agent-service` restarted in between, the owner's credentials are gone and protected calls fail until the owner sends the next message.
- **Action approvals**: an Action type with its own `approval` stages opens an approval request even after the agent approval; nothing is written before that request completes. The same holds for committing a Scenario that contains such an Action.
- **Workflows**: an approval step needs its `approverRole` and never whoever started the run. Later steps run as whoever started it. The approval covers the definition and inputs the approver saw: a run whose definition changed must be started again.
- **Shared assets**: workflows, evaluation suites and domain memories are changed by their creator or an administrator; quotas and prompt versions by administrators (`ONTO_AGENT_ADMIN_GROUPS`, default `sys_admin,platform_admin`).
- **External MCP servers**: they never receive the user's token, name or groups. Give a server its own credential with `ONTO_AGENT_MCP_TOKENS="name=token"` (a `vault://` or `env://` reference works too).

### 4.8 Built-in Domain Skills
1. `examples/enterprise-agent/skills/finance-reconciliation/SKILL.md`
2. `examples/enterprise-agent/skills/questionnaire-compliance/SKILL.md`
3. `examples/supply-chain/skills/disruption-response/SKILL.md`
4. `.ontology/skills/ontology-modeling/SKILL.md`

### 4.9 CLI (`cmd/onto-agent`) & Web Upgrades
- **CLI (`cmd/onto-agent`)**:
  - Bubbletea + Lipgloss TUI interactive REPL with collapsible tool calls, streaming thinking/text, interactive Unified Diff & Bash confirmation modals, bottom status bar (`mode | ontology | model | tokens | cost`), and slash commands (`/plan`, `/mode`, `/model`, `/compact`, `/skills`, `/cost`, `/fork`, `/resume`, `/clear`).
  - Headless automation mode: `onto-agent -p "<prompt>" --ontology <ont> --mode <mode> --output-format text|json|stream-json`.
  - Runs either embedded against local services (`--query-url`/`--action-url`/`--workspace`) or connected to a remote `agent-service` (`--agent-url`).
- **Web (`web/enterprise-workbench :5176` & `web/console :5174`)**:
  - `:5176` Finance & Questionnaire 3-pane right drawer: multi-turn task-anchored streaming Agent with thinking accordion, live tool cards, subagent trace viewer, inline Scenario Diff / Action approval cards, `/compact`, and session resume. `TodoCollabView` adds a dedicated section for pending cross-role `agent.approval` cards.
  - `:5174` Console: upgrades AIP view to full **AIP Agent Studio** (cross-ontology switcher, permission mode selector, session fork tree, token/cache/cost ledger, subagent execution graph, hooks/skills/MCP inspector) and adds **Function Runtime Registry** monitoring to Platform Monitor.
