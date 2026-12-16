-- Persistent AI Agent sessions, turns, messages, tool calls, async approvals, SSE event log, and user memory.
CREATE SCHEMA IF NOT EXISTS agent;

CREATE TABLE IF NOT EXISTS agent.session (
  session_id              TEXT PRIMARY KEY,
  parent_session_id       TEXT REFERENCES agent.session(session_id) ON DELETE CASCADE,
  forked_from_session_id  TEXT,
  forked_at_seq           INT  NOT NULL DEFAULT 0,
  ontology                TEXT NOT NULL,
  task_id                 TEXT NOT NULL DEFAULT '',
  actor_id                TEXT NOT NULL,
  actor_groups            TEXT NOT NULL DEFAULT '',
  surface                 TEXT NOT NULL DEFAULT 'web_console' CHECK (surface IN ('web_workbench','web_console','cli','subagent')),
  tool_domain             TEXT NOT NULL DEFAULT 'business' CHECK (tool_domain IN ('business','dev')),
  permission_mode         TEXT NOT NULL DEFAULT 'default' CHECK (permission_mode IN ('plan','default','auto_safe')),
  subagent_role           TEXT NOT NULL DEFAULT '',
  model_binding_id        TEXT NOT NULL DEFAULT '',
  provider_name           TEXT NOT NULL DEFAULT '',
  model_name              TEXT NOT NULL DEFAULT '',
  active_scenario_id      TEXT NOT NULL DEFAULT '',
  status                  TEXT NOT NULL DEFAULT 'IDLE' CHECK (status IN ('IDLE','RUNNING','WAITING_APPROVAL','ABORTED','COMPLETED','FAILED')),
  title                   TEXT NOT NULL DEFAULT '',
  total_input_tokens      BIGINT NOT NULL DEFAULT 0,
  total_output_tokens     BIGINT NOT NULL DEFAULT 0,
  total_cache_read_tokens BIGINT NOT NULL DEFAULT 0,
  total_cost_cny          DOUBLE PRECISION NOT NULL DEFAULT 0,
  created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_session_actor ON agent.session (actor_id, ontology, updated_at DESC);
CREATE INDEX IF NOT EXISTS agent_session_task ON agent.session (ontology, task_id, updated_at DESC) WHERE task_id <> '';
CREATE INDEX IF NOT EXISTS agent_session_parent ON agent.session (parent_session_id) WHERE parent_session_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS agent.turn (
  turn_id            TEXT PRIMARY KEY,
  session_id         TEXT NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  turn_number        INT  NOT NULL,
  status             TEXT NOT NULL DEFAULT 'RUNNING' CHECK (status IN ('RUNNING','WAITING_APPROVAL','COMPLETED','ABORTED','FAILED')),
  provider           TEXT NOT NULL DEFAULT '',
  model              TEXT NOT NULL DEFAULT '',
  input_tokens       BIGINT NOT NULL DEFAULT 0,
  output_tokens      BIGINT NOT NULL DEFAULT 0,
  cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
  cost_cny           DOUBLE PRECISION NOT NULL DEFAULT 0,
  error_message      TEXT NOT NULL DEFAULT '',
  started_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at        TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS agent_turn_session ON agent.turn (session_id, turn_number);

CREATE TABLE IF NOT EXISTS agent.message (
  message_id             TEXT PRIMARY KEY,
  session_id             TEXT NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  turn_id                TEXT NOT NULL DEFAULT '',
  seq                    INT  NOT NULL,
  role                   TEXT NOT NULL CHECK (role IN ('system','user','assistant','tool','compaction')),
  content_json           JSONB NOT NULL,
  is_compaction_boundary BOOLEAN NOT NULL DEFAULT false,
  created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (session_id, seq)
);
CREATE INDEX IF NOT EXISTS agent_message_session_seq ON agent.message (session_id, seq);

CREATE TABLE IF NOT EXISTS agent.tool_call (
  call_id        TEXT PRIMARY KEY,
  session_id     TEXT NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  turn_id        TEXT NOT NULL DEFAULT '',
  tool_name      TEXT NOT NULL,
  arguments_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  decision       TEXT NOT NULL DEFAULT 'AUTO_ALLOW' CHECK (decision IN ('AUTO_ALLOW','PENDING_APPROVAL','APPROVED','DENIED','BLOCKED_BY_HOOK','SCENARIO_STAGED')),
  status         TEXT NOT NULL DEFAULT 'RUNNING' CHECK (status IN ('PENDING','RUNNING','SUCCEEDED','FAILED','DENIED')),
  result_summary TEXT NOT NULL DEFAULT '',
  spill_ref      TEXT NOT NULL DEFAULT '',
  duration_ms    BIGINT NOT NULL DEFAULT 0,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_tool_call_session ON agent.tool_call (session_id, created_at);

CREATE TABLE IF NOT EXISTS agent.approval (
  approval_id            TEXT PRIMARY KEY,
  session_id             TEXT NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  turn_id                TEXT NOT NULL DEFAULT '',
  call_id                TEXT NOT NULL DEFAULT '',
  ontology               TEXT NOT NULL,
  task_id                TEXT NOT NULL DEFAULT '',
  requester_id           TEXT NOT NULL,
  required_approver_role TEXT NOT NULL DEFAULT '',
  kind                   TEXT NOT NULL CHECK (kind IN ('ACTION_EXECUTION','SCENARIO_PROMOTE','DEV_FILE_EDIT','DEV_BASH')),
  title                  TEXT NOT NULL,
  summary                TEXT NOT NULL DEFAULT '',
  payload_json           JSONB NOT NULL DEFAULT '{}'::jsonb,
  diff_json              JSONB NOT NULL DEFAULT '{}'::jsonb,
  status                 TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','APPROVED','REJECTED','EXPIRED')),
  decided_by             TEXT NOT NULL DEFAULT '',
  decision_note          TEXT NOT NULL DEFAULT '',
  decided_at             TIMESTAMPTZ,
  created_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_approval_status ON agent.approval (ontology, status, created_at DESC);
CREATE INDEX IF NOT EXISTS agent_approval_session ON agent.approval (session_id, created_at DESC);

CREATE TABLE IF NOT EXISTS agent.event (
  event_id     BIGSERIAL PRIMARY KEY,
  session_id   TEXT NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  event_type   TEXT NOT NULL,
  payload_json JSONB NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_event_session ON agent.event (session_id, event_id);

CREATE TABLE IF NOT EXISTS agent.tool_spill (
  spill_id     TEXT PRIMARY KEY,
  session_id   TEXT NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  tool_name    TEXT NOT NULL,
  content      TEXT NOT NULL,
  byte_length  INT  NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS agent.memory (
  user_id    TEXT NOT NULL,
  ontology   TEXT NOT NULL,
  scope      TEXT NOT NULL DEFAULT 'user',
  key        TEXT NOT NULL,
  content    TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, ontology, scope, key)
);
