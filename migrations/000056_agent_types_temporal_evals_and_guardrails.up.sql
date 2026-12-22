-- Versioned AgentTypes session pinning, Temporal workflow metadata,
-- four-layer prompt injection security audit ledger, and Online Evals policies/results.

-- 1. Extend agent.session with pinned AgentType version, Canary token, and taint state.
ALTER TABLE agent.session
  ADD COLUMN IF NOT EXISTS agent_type    TEXT    NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS agent_version BIGINT  NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS canary_token  TEXT    NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS tainted       BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN IF NOT EXISTS taint_reason  TEXT    NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS ix_agent_session_agent_type
  ON agent.session (org_id, ontology, agent_type)
  WHERE agent_type <> '';

-- 2. Extend agent.workflow_run with Temporal durable execution coordinates.
ALTER TABLE agent.workflow_run
  ADD COLUMN IF NOT EXISTS execution_engine     TEXT NOT NULL DEFAULT 'TEMPORAL',
  ADD COLUMN IF NOT EXISTS temporal_workflow_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS temporal_run_id      TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS ix_agent_workflow_run_temporal
  ON agent.workflow_run (org_id, temporal_workflow_id)
  WHERE temporal_workflow_id <> '';

-- 3. Prompt injection & guardrail security event audit table.
CREATE TABLE IF NOT EXISTS agent.security_event (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  ontology         TEXT        NOT NULL,
  session_id       TEXT        NOT NULL DEFAULT '',
  agent_type       TEXT        NOT NULL DEFAULT '',
  actor_id         TEXT        NOT NULL DEFAULT '',
  category         TEXT        NOT NULL CHECK (category IN (
    'DIRECT_INJECTION',
    'INDIRECT_INJECTION',
    'TAINT_HITL_DOWNGRADE',
    'CANARY_EXFILTRATION',
    'SYSTEM_PROMPT_LEAK'
  )),
  severity         TEXT        NOT NULL CHECK (severity IN ('LOW', 'MEDIUM', 'HIGH', 'CRITICAL')),
  action_taken     TEXT        NOT NULL CHECK (action_taken IN ('AUDITED', 'SANITIZED', 'BLOCKED', 'DOWNGRADED_HITL')),
  detector_rule    TEXT        NOT NULL DEFAULT '',
  source_tool      TEXT        NOT NULL DEFAULT '',
  excerpt_redacted TEXT        NOT NULL DEFAULT '',
  details          JSONB       NOT NULL DEFAULT '{}'::jsonb,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_agent_security_event_ont_time
  ON agent.security_event (org_id, ontology, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_security_event_session
  ON agent.security_event (org_id, session_id)
  WHERE session_id <> '';

-- 4. Online evaluation sampling policies with daily sample & cost guardrails.
CREATE TABLE IF NOT EXISTS agent.online_eval_policy (
  id                   TEXT             PRIMARY KEY,
  org_id               TEXT             NOT NULL DEFAULT 'default',
  ontology             TEXT             NOT NULL,
  name                 TEXT             NOT NULL,
  target_kind          TEXT             NOT NULL CHECK (target_kind IN ('AIP_LOGIC', 'AGENT_TYPE')),
  target_name          TEXT             NOT NULL,
  enabled              BOOLEAN          NOT NULL DEFAULT TRUE,
  sample_rate          DOUBLE PRECISION NOT NULL DEFAULT 0.1 CHECK (sample_rate >= 0 AND sample_rate <= 1),
  daily_max_samples    INTEGER          NOT NULL DEFAULT 100 CHECK (daily_max_samples >= 0),
  daily_max_cost_cny   DOUBLE PRECISION NOT NULL DEFAULT 10.0 CHECK (daily_max_cost_cny >= 0),
  judge_provider       TEXT             NOT NULL DEFAULT '',
  judge_model          TEXT             NOT NULL DEFAULT '',
  provider_mode        TEXT             NOT NULL DEFAULT 'live' CHECK (provider_mode IN ('live', 'replay')),
  criteria             JSONB            NOT NULL DEFAULT '[]'::jsonb,
  min_score            DOUBLE PRECISION NOT NULL DEFAULT 0.75 CHECK (min_score >= 0 AND min_score <= 1),
  alert_window_size    INTEGER          NOT NULL DEFAULT 20 CHECK (alert_window_size >= 1),
  alert_min_avg_score  DOUBLE PRECISION NOT NULL DEFAULT 0.7 CHECK (alert_min_avg_score >= 0 AND alert_min_avg_score <= 1),
  created_by           TEXT             NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ      NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, name)
);

CREATE INDEX IF NOT EXISTS ix_agent_online_eval_policy_target
  ON agent.online_eval_policy (org_id, ontology, target_kind, target_name)
  WHERE enabled = TRUE;

-- 5. Online evaluation sampled results.
CREATE TABLE IF NOT EXISTS agent.online_eval_result (
  id              TEXT             PRIMARY KEY,
  org_id          TEXT             NOT NULL DEFAULT 'default',
  policy_id       TEXT             NOT NULL REFERENCES agent.online_eval_policy(id) ON DELETE CASCADE,
  ontology        TEXT             NOT NULL,
  target_kind     TEXT             NOT NULL CHECK (target_kind IN ('AIP_LOGIC', 'AGENT_TYPE')),
  target_name     TEXT             NOT NULL,
  source_id       TEXT             NOT NULL DEFAULT '',
  actor_id        TEXT             NOT NULL DEFAULT '',
  judge_model     TEXT             NOT NULL DEFAULT '',
  provider_mode   TEXT             NOT NULL DEFAULT 'live',
  score           DOUBLE PRECISION NOT NULL DEFAULT 0,
  passed          BOOLEAN          NOT NULL DEFAULT FALSE,
  criteria_scores JSONB            NOT NULL DEFAULT '[]'::jsonb,
  rationale       TEXT             NOT NULL DEFAULT '',
  input_excerpt   TEXT             NOT NULL DEFAULT '',
  output_excerpt  TEXT             NOT NULL DEFAULT '',
  judge_tokens    BIGINT           NOT NULL DEFAULT 0,
  judge_cost_cny  DOUBLE PRECISION NOT NULL DEFAULT 0,
  latency_ms      INTEGER          NOT NULL DEFAULT 0,
  error_message   TEXT             NOT NULL DEFAULT '',
  created_at      TIMESTAMPTZ      NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_agent_online_eval_result_ont_time
  ON agent.online_eval_result (org_id, ontology, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_online_eval_result_policy_day
  ON agent.online_eval_result (org_id, policy_id, created_at DESC);

-- 6. Enforce tenant Row-Level Security on new agent governance tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'agent.security_event',
    'agent.online_eval_policy',
    'agent.online_eval_result'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- 7. Grant permissions to onto_tenant_rls role when configured.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      agent.security_event,
      agent.online_eval_policy,
      agent.online_eval_result
    TO onto_tenant_rls;
  END IF;
END $$;
