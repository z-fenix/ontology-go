-- Cross-session tenant domain memory (with native pgvector HNSW semantic recall),
-- AIP Logic prompt version registry for A/B eval comparisons, and autonomous background
-- agent execution audit logs triggered by AutomationType effect.agentTask.
-- All tables enforce multi-tenant PostgreSQL Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS agent;

-- 1. Cross-session tenant/ontology/object Domain Memory with pgvector HNSW recall.
CREATE TABLE IF NOT EXISTS agent.domain_memory (
  id                TEXT PRIMARY KEY,
  org_id            TEXT NOT NULL DEFAULT 'default',
  ontology          TEXT NOT NULL,
  scope             TEXT NOT NULL DEFAULT 'ONTOLOGY' CHECK (scope IN ('ONTOLOGY','OBJECT','ORG')),
  object_type       TEXT NOT NULL DEFAULT '',
  object_pk         TEXT NOT NULL DEFAULT '',
  title             TEXT NOT NULL,
  content           TEXT NOT NULL,
  tags              TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  confidence        DOUBLE PRECISION NOT NULL DEFAULT 0.9,
  source_session_id TEXT NOT NULL DEFAULT '',
  embedding         vector(1024),
  embedding_mode    TEXT NOT NULL DEFAULT 'deterministic' CHECK (embedding_mode IN ('live','deterministic')),
  tsv               tsvector GENERATED ALWAYS AS (to_tsvector('simple', coalesce(title, '') || ' ' || coalesce(content, ''))) STORED,
  created_by        TEXT NOT NULL DEFAULT '',
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_agent_domain_memory_org_ont
  ON agent.domain_memory (org_id, ontology, updated_at DESC);
CREATE INDEX IF NOT EXISTS ix_agent_domain_memory_obj
  ON agent.domain_memory (org_id, ontology, object_type, object_pk)
  WHERE object_type <> '';
CREATE INDEX IF NOT EXISTS ix_agent_domain_memory_hnsw
  ON agent.domain_memory USING hnsw (embedding vector_cosine_ops);
CREATE INDEX IF NOT EXISTS ix_agent_domain_memory_tsv
  ON agent.domain_memory USING gin (tsv);

-- 2. Prompt Version Registry for AIP Logic functions & Prompt A/B Eval comparison workbench.
CREATE TABLE IF NOT EXISTS agent.prompt_version (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  function_name   TEXT NOT NULL,
  version_tag     TEXT NOT NULL,
  description     TEXT NOT NULL DEFAULT '',
  system_prompt   TEXT NOT NULL DEFAULT '',
  prompt_template TEXT NOT NULL,
  model           TEXT NOT NULL DEFAULT '',
  temperature     DOUBLE PRECISION NOT NULL DEFAULT 0.1,
  is_active       BOOLEAN NOT NULL DEFAULT false,
  eval_summary    JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_by      TEXT NOT NULL DEFAULT '',
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, function_name, version_tag)
);
CREATE INDEX IF NOT EXISTS ix_agent_prompt_version_org_fn
  ON agent.prompt_version (org_id, ontology, function_name, created_at DESC);

-- 3. Autonomous Background Agent execution audit log (triggered by AutomationType effect.agentTask).
CREATE TABLE IF NOT EXISTS agent.autonomous_run (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  automation_name TEXT NOT NULL,
  trigger_kind    TEXT NOT NULL DEFAULT 'MANUAL',
  object_type     TEXT NOT NULL DEFAULT '',
  object_pk       TEXT NOT NULL DEFAULT '',
  guardrail_mode  TEXT NOT NULL DEFAULT 'READ_ONLY' CHECK (guardrail_mode IN ('READ_ONLY','APPROVAL_REQUIRED')),
  prompt          TEXT NOT NULL,
  status          TEXT NOT NULL DEFAULT 'SUCCEEDED' CHECK (status IN ('RUNNING','SUCCEEDED','PENDING_APPROVAL','FAILED')),
  session_id      TEXT NOT NULL DEFAULT '',
  answer          TEXT NOT NULL DEFAULT '',
  tool_trace      JSONB NOT NULL DEFAULT '[]'::jsonb,
  approval_ids    TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  input_tokens    BIGINT NOT NULL DEFAULT 0,
  output_tokens   BIGINT NOT NULL DEFAULT 0,
  cost_cny        DOUBLE PRECISION NOT NULL DEFAULT 0,
  duration_ms     INT NOT NULL DEFAULT 0,
  error_message   TEXT NOT NULL DEFAULT '',
  triggered_by    TEXT NOT NULL DEFAULT 'automate',
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_agent_autonomous_run_org_ont
  ON agent.autonomous_run (org_id, ontology, created_at DESC);

-- 4. Enable & force PostgreSQL Row-Level Security on all new multi-tenant tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'agent.domain_memory',
    'agent.prompt_version',
    'agent.autonomous_run'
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

-- 5. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA agent TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA agent TO onto_tenant_rls;
  END IF;
END $$;
