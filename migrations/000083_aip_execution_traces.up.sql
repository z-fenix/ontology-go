-- AIP execution waterfall traces and spans with strict PostgreSQL 19 Row-Level Security
-- and onto_tenant_rls role grants. Payloads are PII- and credential-redacted prior to insert.

CREATE TABLE IF NOT EXISTS agent.execution_trace (
  id                TEXT           PRIMARY KEY,
  org_id            TEXT           NOT NULL DEFAULT 'default',
  ontology          TEXT           NOT NULL,
  kind              TEXT           NOT NULL CHECK (kind IN ('AGENT_TURN', 'AIP_LOGIC', 'WORKFLOW_STEP')),
  session_id        TEXT           NOT NULL DEFAULT '',
  agent_type        TEXT           NOT NULL DEFAULT '',
  function_name     TEXT           NOT NULL DEFAULT '',
  prompt_version    TEXT           NOT NULL DEFAULT '',
  provider_mode     TEXT           NOT NULL DEFAULT 'live' CHECK (provider_mode IN ('live', 'replay')),
  model             TEXT           NOT NULL DEFAULT '',
  actor_id          TEXT           NOT NULL,
  markings          TEXT[]         NOT NULL DEFAULT ARRAY[]::TEXT[],
  input_json        JSONB          NOT NULL DEFAULT '{}'::jsonb,
  output_json       JSONB          NOT NULL DEFAULT '{}'::jsonb,
  status            TEXT           NOT NULL CHECK (status IN ('RUNNING', 'SUCCEEDED', 'FAILED', 'ABORTED')),
  error_message     TEXT           NOT NULL DEFAULT '',
  total_duration_ms BIGINT         NOT NULL DEFAULT 0,
  input_tokens      INT            NOT NULL DEFAULT 0,
  output_tokens     INT            NOT NULL DEFAULT 0,
  cost_cny          NUMERIC(14, 6) NOT NULL DEFAULT 0,
  created_at        TIMESTAMPTZ    NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_agent_execution_trace_ont
  ON agent.execution_trace (org_id, ontology, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_execution_trace_session
  ON agent.execution_trace (org_id, session_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_execution_trace_markings
  ON agent.execution_trace USING gin (markings);

CREATE TABLE IF NOT EXISTS agent.execution_span (
  id             TEXT           PRIMARY KEY,
  org_id         TEXT           NOT NULL DEFAULT 'default',
  trace_id       TEXT           NOT NULL REFERENCES agent.execution_trace(id) ON DELETE CASCADE,
  parent_span_id TEXT           NOT NULL DEFAULT '',
  seq            INT            NOT NULL DEFAULT 0,
  span_kind      TEXT           NOT NULL CHECK (span_kind IN (
                   'PROMPT_RENDER',
                   'LLM_CALL',
                   'RAG_RETRIEVE',
                   'TOOL_CALL',
                   'SUBAGENT_DELEGATE',
                   'GUARDRAIL'
                 )),
  name           TEXT           NOT NULL,
  input_json     JSONB          NOT NULL DEFAULT '{}'::jsonb,
  output_json    JSONB          NOT NULL DEFAULT '{}'::jsonb,
  metadata_json  JSONB          NOT NULL DEFAULT '{}'::jsonb,
  duration_ms    BIGINT         NOT NULL DEFAULT 0,
  input_tokens   INT            NOT NULL DEFAULT 0,
  output_tokens  INT            NOT NULL DEFAULT 0,
  cost_cny       NUMERIC(14, 6) NOT NULL DEFAULT 0,
  status         TEXT           NOT NULL DEFAULT 'SUCCEEDED' CHECK (status IN ('RUNNING', 'SUCCEEDED', 'FAILED', 'BLOCKED')),
  error_message  TEXT           NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ    NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_agent_execution_span_trace
  ON agent.execution_span (org_id, trace_id, seq ASC);

ALTER TABLE agent.execution_trace ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent.execution_trace FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON agent.execution_trace;
CREATE POLICY tenant_isolation ON agent.execution_trace
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE agent.execution_span ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent.execution_span FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON agent.execution_span;
CREATE POLICY tenant_isolation ON agent.execution_span
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON agent.execution_trace TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON agent.execution_span TO onto_tenant_rls;
  END IF;
END $$;
