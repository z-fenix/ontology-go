-- Monotonic marking-inheriting agent episodic memory, MediaSet extraction golden evaluation suites,
-- min_eval_f1 pipeline gate columns, and LOGIC_BLOCK execution waterfall span support.

CREATE SCHEMA IF NOT EXISTS agent;
CREATE SCHEMA IF NOT EXISTS media;

-- 1. Monotonic CBAC marking-inheriting cross-session episodic memory
CREATE TABLE IF NOT EXISTS agent.episodic_memory (
  id                 TEXT             PRIMARY KEY,
  org_id             TEXT             NOT NULL DEFAULT 'default',
  ontology           TEXT             NOT NULL,
  user_id            TEXT             NOT NULL,
  scope              TEXT             NOT NULL DEFAULT 'USER' CHECK (scope IN ('USER', 'OBJECT')),
  anchor_object_type TEXT             NOT NULL DEFAULT '',
  anchor_object_pk   TEXT             NOT NULL DEFAULT '',
  summary            TEXT             NOT NULL,
  content            TEXT             NOT NULL,
  tags               TEXT[]           NOT NULL DEFAULT ARRAY[]::text[],
  markings           TEXT[]           NOT NULL DEFAULT ARRAY[]::text[],
  importance         DOUBLE PRECISION NOT NULL DEFAULT 0.5 CHECK (importance >= 0 AND importance <= 1.0),
  source_session_id  TEXT             NOT NULL DEFAULT '',
  source_turn_id     TEXT             NOT NULL DEFAULT '',
  expires_at         TIMESTAMPTZ,
  created_at         TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ      NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_agent_episodic_memory_user
  ON agent.episodic_memory (org_id, ontology, user_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_episodic_memory_anchor
  ON agent.episodic_memory (org_id, ontology, anchor_object_type, anchor_object_pk, updated_at DESC)
  WHERE anchor_object_type <> '';

CREATE INDEX IF NOT EXISTS ix_agent_episodic_memory_expires
  ON agent.episodic_memory (expires_at)
  WHERE expires_at IS NOT NULL;

ALTER TABLE agent.episodic_memory ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent.episodic_memory FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON agent.episodic_memory;
CREATE POLICY tenant_isolation ON agent.episodic_memory
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 2. MediaSet document extraction golden evaluation suites (SINGLE & SUBGRAPH)
CREATE TABLE IF NOT EXISTS media.extraction_eval_suite (
  id                 TEXT             PRIMARY KEY,
  org_id             TEXT             NOT NULL DEFAULT 'default',
  ontology           TEXT             NOT NULL,
  media_set_id       TEXT             NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  pipeline_id        TEXT             NOT NULL DEFAULT '',
  name               TEXT             NOT NULL,
  description        TEXT             NOT NULL DEFAULT '',
  extraction_mode    TEXT             NOT NULL DEFAULT 'SINGLE' CHECK (extraction_mode IN ('SINGLE', 'SUBGRAPH')),
  target_action_type TEXT             NOT NULL,
  subgraph_blueprint JSONB            NOT NULL DEFAULT '{}'::jsonb,
  numeric_tolerance  DOUBLE PRECISION NOT NULL DEFAULT 0.001 CHECK (numeric_tolerance >= 0),
  child_match_keys   JSONB            NOT NULL DEFAULT '{}'::jsonb,
  created_by         TEXT             NOT NULL DEFAULT '',
  updated_by         TEXT             NOT NULL DEFAULT '',
  created_at         TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ      NOT NULL DEFAULT now(),
  UNIQUE (org_id, media_set_id, name)
);

CREATE INDEX IF NOT EXISTS ix_media_extraction_eval_suite_lookup
  ON media.extraction_eval_suite (org_id, ontology, media_set_id, updated_at DESC);

ALTER TABLE media.extraction_eval_suite ENABLE ROW LEVEL SECURITY;
ALTER TABLE media.extraction_eval_suite FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON media.extraction_eval_suite;
CREATE POLICY tenant_isolation ON media.extraction_eval_suite
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 3. Golden ground-truth cases belonging to a MediaSet extraction evaluation suite
CREATE TABLE IF NOT EXISTS media.extraction_eval_case (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default',
  suite_id          TEXT        NOT NULL REFERENCES media.extraction_eval_suite(id) ON DELETE CASCADE,
  media_set_id      TEXT        NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  document_id       TEXT        NOT NULL REFERENCES media.document(id) ON DELETE CASCADE,
  name              TEXT        NOT NULL DEFAULT '',
  expected_fields   JSONB       NOT NULL DEFAULT '{}'::jsonb,
  expected_children JSONB       NOT NULL DEFAULT '[]'::jsonb,
  replay_fixture    JSONB       NOT NULL DEFAULT '{}'::jsonb,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_media_extraction_eval_case_suite
  ON media.extraction_eval_case (org_id, suite_id, created_at ASC);

ALTER TABLE media.extraction_eval_case ENABLE ROW LEVEL SECURITY;
ALTER TABLE media.extraction_eval_case FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON media.extraction_eval_case;
CREATE POLICY tenant_isolation ON media.extraction_eval_case
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 4. Multi-model x prompt-variant golden evaluation runs and F1 matrix scores
CREATE TABLE IF NOT EXISTS media.extraction_eval_run (
  id                  TEXT             PRIMARY KEY,
  org_id              TEXT             NOT NULL DEFAULT 'default',
  ontology            TEXT             NOT NULL,
  media_set_id        TEXT             NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  suite_id            TEXT             NOT NULL REFERENCES media.extraction_eval_suite(id) ON DELETE CASCADE,
  pipeline_id         TEXT             NOT NULL DEFAULT '',
  provider_mode       TEXT             NOT NULL DEFAULT 'replay' CHECK (provider_mode IN ('live', 'replay')),
  models              JSONB            NOT NULL DEFAULT '[]'::jsonb,
  prompt_variants     JSONB            NOT NULL DEFAULT '[]'::jsonb,
  matrix_cells        JSONB            NOT NULL DEFAULT '[]'::jsonb,
  case_results        JSONB            NOT NULL DEFAULT '[]'::jsonb,
  overall_precision   DOUBLE PRECISION NOT NULL DEFAULT 0,
  overall_recall      DOUBLE PRECISION NOT NULL DEFAULT 0,
  overall_f1          DOUBLE PRECISION NOT NULL DEFAULT 0,
  best_model          TEXT             NOT NULL DEFAULT '',
  best_prompt_variant TEXT             NOT NULL DEFAULT '',
  status              TEXT             NOT NULL DEFAULT 'SUCCEEDED' CHECK (status IN ('RUNNING', 'SUCCEEDED', 'FAILED')),
  error_message       TEXT             NOT NULL DEFAULT '',
  triggered_by        TEXT             NOT NULL DEFAULT '',
  created_at          TIMESTAMPTZ      NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_media_extraction_eval_run_lookup
  ON media.extraction_eval_run (org_id, media_set_id, suite_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_media_extraction_eval_run_pipeline
  ON media.extraction_eval_run (org_id, media_set_id, pipeline_id, created_at DESC);

ALTER TABLE media.extraction_eval_run ENABLE ROW LEVEL SECURITY;
ALTER TABLE media.extraction_eval_run FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON media.extraction_eval_run;
CREATE POLICY tenant_isolation ON media.extraction_eval_run
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 5. Add minEvalF1 quality gate columns onto media.extraction_pipeline
ALTER TABLE media.extraction_pipeline
  ADD COLUMN IF NOT EXISTS min_eval_f1 DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (min_eval_f1 >= 0 AND min_eval_f1 <= 1.0),
  ADD COLUMN IF NOT EXISTS eval_suite_id TEXT NOT NULL DEFAULT '';

-- 6. Allow LOGIC_BLOCK waterfall spans in agent.execution_span
ALTER TABLE agent.execution_span
  DROP CONSTRAINT IF EXISTS execution_span_span_kind_check;
ALTER TABLE agent.execution_span
  ADD CONSTRAINT execution_span_span_kind_check
  CHECK (span_kind IN ('PROMPT_RENDER', 'LLM_CALL', 'RAG_RETRIEVE', 'TOOL_CALL', 'SUBAGENT_DELEGATE', 'GUARDRAIL', 'LOGIC_BLOCK'));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent, media TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      agent.episodic_memory,
      media.extraction_eval_suite,
      media.extraction_eval_case,
      media.extraction_eval_run
    TO onto_tenant_rls;
  END IF;
END $$;
