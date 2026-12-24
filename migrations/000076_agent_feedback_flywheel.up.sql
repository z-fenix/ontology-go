-- Agent message human feedback flywheel with automatic PII-redacted copies
-- and strict PostgreSQL 19 Row-Level Security + onto_tenant_rls grants.

CREATE TABLE IF NOT EXISTS agent.message_feedback (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  session_id        TEXT        NOT NULL REFERENCES agent.session(session_id) ON DELETE CASCADE,
  message_id        TEXT        NOT NULL,
  agent_type        TEXT        NOT NULL DEFAULT '',
  actor             TEXT        NOT NULL,
  rating            TEXT        NOT NULL CHECK (rating IN ('UP', 'DOWN')),
  reason_tags       TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  comment           TEXT        NOT NULL DEFAULT '',
  golden_correction TEXT        NOT NULL DEFAULT '',
  redacted_input    TEXT        NOT NULL DEFAULT '',
  redacted_output   TEXT        NOT NULL DEFAULT '',
  pii_summary       JSONB       NOT NULL DEFAULT '{}'::jsonb,
  status            TEXT        NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'PROMOTED', 'DISMISSED')),
  promoted_suite    TEXT        NOT NULL DEFAULT '',
  promoted_case_id  TEXT        NOT NULL DEFAULT '',
  reviewed_by       TEXT        NOT NULL DEFAULT '',
  reviewed_at       TIMESTAMPTZ,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, session_id, message_id, actor)
);

CREATE INDEX IF NOT EXISTS ix_agent_message_feedback_review
  ON agent.message_feedback (org_id, ontology, status, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_message_feedback_session
  ON agent.message_feedback (org_id, session_id);

ALTER TABLE agent.message_feedback ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent.message_feedback FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON agent.message_feedback;
CREATE POLICY tenant_isolation ON agent.message_feedback
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON agent.message_feedback TO onto_tenant_rls;
  END IF;
END $$;
