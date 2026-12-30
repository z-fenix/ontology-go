-- Multi-entity subgraph document extraction columns, in-session structured clarification state,
-- and multi-model x multi-prompt evaluation matrix runs.
-- All new tenant tables enforce PostgreSQL 19 Row-Level Security (ENABLE + FORCE).

-- 1. Extend media.extraction_pipeline for SINGLE vs SUBGRAPH multi-entity extraction.
ALTER TABLE media.extraction_pipeline
  ADD COLUMN IF NOT EXISTS extraction_mode    TEXT  NOT NULL DEFAULT 'SINGLE',
  ADD COLUMN IF NOT EXISTS subgraph_blueprint JSONB NOT NULL DEFAULT '{}'::jsonb;

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'media'
      AND t.relname = 'extraction_pipeline'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%extraction_mode%'
  LOOP
    EXECUTE format('ALTER TABLE media.extraction_pipeline DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE media.extraction_pipeline
    ADD CONSTRAINT chk_media_extraction_pipeline_mode
    CHECK (extraction_mode IN ('SINGLE', 'SUBGRAPH'));
END $$;

-- 2. Extend media.extraction_draft for subgraph payloads and per-child-row PDF citation bounding boxes.
ALTER TABLE media.extraction_draft
  ADD COLUMN IF NOT EXISTS extraction_mode     TEXT  NOT NULL DEFAULT 'SINGLE',
  ADD COLUMN IF NOT EXISTS subgraph_payload    JSONB NOT NULL DEFAULT '{}'::jsonb,
  ADD COLUMN IF NOT EXISTS child_citation_bboxes JSONB NOT NULL DEFAULT '[]'::jsonb;

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'media'
      AND t.relname = 'extraction_draft'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%extraction_mode%'
  LOOP
    EXECUTE format('ALTER TABLE media.extraction_draft DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE media.extraction_draft
    ADD CONSTRAINT chk_media_extraction_draft_mode
    CHECK (extraction_mode IN ('SINGLE', 'SUBGRAPH'));
END $$;

-- 3. Extend agent.session / agent.turn / agent.tool_call for structured in-session clarification (ask_clarification).
ALTER TABLE agent.session
  ADD COLUMN IF NOT EXISTS pending_clarification JSONB NOT NULL DEFAULT '{}'::jsonb;

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'agent'
      AND t.relname = 'session'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%WAITING_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE agent.session DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE agent.session
    ADD CONSTRAINT chk_agent_session_status
    CHECK (status IN ('IDLE', 'RUNNING', 'WAITING_APPROVAL', 'WAITING_CLARIFICATION', 'ABORTED', 'COMPLETED', 'FAILED'));

  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'agent'
      AND t.relname = 'turn'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%WAITING_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE agent.turn DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE agent.turn
    ADD CONSTRAINT chk_agent_turn_status
    CHECK (status IN ('RUNNING', 'WAITING_APPROVAL', 'WAITING_CLARIFICATION', 'COMPLETED', 'ABORTED', 'FAILED'));

  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'agent'
      AND t.relname = 'tool_call'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%PENDING_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE agent.tool_call DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE agent.tool_call
    ADD CONSTRAINT chk_agent_tool_call_decision
    CHECK (decision IN ('AUTO_ALLOW', 'PENDING_APPROVAL', 'PENDING_CLARIFICATION', 'APPROVED', 'DENIED', 'BLOCKED_BY_HOOK', 'SCENARIO_STAGED'));
END $$;

-- 4. Multi-Model x Multi-Prompt A/B Evaluation Matrix Runs (strict PG 19 tenant RLS).
CREATE TABLE IF NOT EXISTS agent.eval_matrix_run (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  suite_id         TEXT        NOT NULL DEFAULT '',
  suite_name       TEXT        NOT NULL,
  ontology         TEXT        NOT NULL,
  target_kind      TEXT        NOT NULL DEFAULT 'AIP_LOGIC',
  target_name      TEXT        NOT NULL,
  provider_mode    TEXT        NOT NULL CHECK (provider_mode IN ('live', 'replay')),
  models           JSONB       NOT NULL DEFAULT '[]'::jsonb,
  prompt_versions  JSONB       NOT NULL DEFAULT '[]'::jsonb,
  cells            JSONB       NOT NULL DEFAULT '[]'::jsonb,
  pareto_frontier  JSONB       NOT NULL DEFAULT '[]'::jsonb,
  recommended_cell JSONB       NOT NULL DEFAULT '{}'::jsonb,
  status           TEXT        NOT NULL DEFAULT 'COMPLETED' CHECK (status IN ('COMPLETED', 'FAILED')),
  triggered_by     TEXT        NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_agent_eval_matrix_run_org_ont
  ON agent.eval_matrix_run (org_id, ontology, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_eval_matrix_run_suite
  ON agent.eval_matrix_run (org_id, suite_id, created_at DESC);

ALTER TABLE agent.eval_matrix_run ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent.eval_matrix_run FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON agent.eval_matrix_run;
CREATE POLICY tenant_isolation ON agent.eval_matrix_run
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON agent.eval_matrix_run TO onto_tenant_rls;
  END IF;
END $$;

-- 5. Extend ops.health_check_result check_kind CHECK to allow CROSS_OBJECT_INVARIANT (HC006).
DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'ops.health_check_result'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%check_kind%'
  LOOP
    EXECUTE format('ALTER TABLE ops.health_check_result DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE ops.health_check_result
  ADD CONSTRAINT ops_health_check_result_check_kind_check
  CHECK (check_kind IN (
    'FRESHNESS',
    'COMPLETENESS',
    'REFERENTIAL_INTEGRITY',
    'UNIQUENESS',
    'VOLUME_DRIFT',
    'NUMERIC_BOUNDS',
    'DISTRIBUTION',
    'CUSTOM_PREDICATE',
    'CROSS_OBJECT_INVARIANT'
  ));
