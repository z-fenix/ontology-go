-- AIP Logic / Agent Token & Cost Quota Ledger and AIP Evals Suite / Run Storage.
-- All tables are strictly multi-tenant with PostgreSQL Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS agent;

-- 1. Token & CNY cost quota policies scoped by ORG, USER, or LOGIC_FUNCTION.
CREATE TABLE IF NOT EXISTS agent.quota_policy (
  id                     TEXT PRIMARY KEY,
  org_id                 TEXT NOT NULL DEFAULT 'default',
  scope_kind             TEXT NOT NULL CHECK (scope_kind IN ('ORG','USER','LOGIC_FUNCTION')),
  scope_id               TEXT NOT NULL,
  daily_token_limit      BIGINT NOT NULL DEFAULT 0 CHECK (daily_token_limit >= 0),
  monthly_token_limit    BIGINT NOT NULL DEFAULT 0 CHECK (monthly_token_limit >= 0),
  daily_cost_limit_cny   DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (daily_cost_limit_cny >= 0),
  monthly_cost_limit_cny DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (monthly_cost_limit_cny >= 0),
  enabled                BOOLEAN NOT NULL DEFAULT true,
  updated_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, scope_kind, scope_id)
);
CREATE INDEX IF NOT EXISTS ix_agent_quota_policy_org
  ON agent.quota_policy (org_id, scope_kind, enabled);

-- 2. Immutable append-only AI usage ledger across Agent Sessions, AIP Logic, and Evals.
CREATE TABLE IF NOT EXISTS agent.usage_ledger (
  id                BIGSERIAL PRIMARY KEY,
  org_id            TEXT NOT NULL DEFAULT 'default',
  actor_id          TEXT NOT NULL,
  ontology          TEXT NOT NULL DEFAULT '',
  source_kind       TEXT NOT NULL CHECK (source_kind IN ('AGENT_SESSION','AIP_LOGIC','EVAL_RUN')),
  logic_function    TEXT NOT NULL DEFAULT '',
  session_id        TEXT NOT NULL DEFAULT '',
  provider          TEXT NOT NULL DEFAULT '',
  model             TEXT NOT NULL DEFAULT '',
  provider_mode     TEXT NOT NULL DEFAULT 'live' CHECK (provider_mode IN ('live','replay')),
  input_tokens      BIGINT NOT NULL DEFAULT 0,
  output_tokens     BIGINT NOT NULL DEFAULT 0,
  cache_read_tokens BIGINT NOT NULL DEFAULT 0,
  cost_cny          DOUBLE PRECISION NOT NULL DEFAULT 0,
  latency_ms        INT NOT NULL DEFAULT 0,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_agent_usage_ledger_org_time
  ON agent.usage_ledger (org_id, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_agent_usage_ledger_org_actor
  ON agent.usage_ledger (org_id, actor_id, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_agent_usage_ledger_org_fn
  ON agent.usage_ledger (org_id, logic_function, created_at DESC);

-- 3. Declarative AIP Eval suites persisted per org & ontology.
CREATE TABLE IF NOT EXISTS agent.eval_suite (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  ontology       TEXT NOT NULL,
  name           TEXT NOT NULL,
  description    TEXT NOT NULL DEFAULT '',
  target_kind    TEXT NOT NULL DEFAULT 'AIP_LOGIC' CHECK (target_kind IN ('AIP_LOGIC','AGENT_SESSION')),
  target_name    TEXT NOT NULL,
  prompt_version TEXT NOT NULL DEFAULT '',
  cases          JSONB NOT NULL DEFAULT '[]'::jsonb,
  created_by     TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, name)
);
CREATE INDEX IF NOT EXISTS ix_agent_eval_suite_org_ont
  ON agent.eval_suite (org_id, ontology, updated_at DESC);

-- 4. Historical AIP Eval execution records for version-to-version regression comparison.
CREATE TABLE IF NOT EXISTS agent.eval_run (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  suite_id       TEXT NOT NULL DEFAULT '',
  suite_name     TEXT NOT NULL,
  ontology       TEXT NOT NULL,
  target_name    TEXT NOT NULL,
  provider_mode  TEXT NOT NULL DEFAULT 'replay' CHECK (provider_mode IN ('live','replay')),
  model          TEXT NOT NULL DEFAULT '',
  prompt_version TEXT NOT NULL DEFAULT '',
  status         TEXT NOT NULL CHECK (status IN ('PASSED','FAILED','ERROR')),
  total_cases    INT NOT NULL DEFAULT 0,
  passed_cases   INT NOT NULL DEFAULT 0,
  pass_rate      DOUBLE PRECISION NOT NULL DEFAULT 0,
  avg_score      DOUBLE PRECISION NOT NULL DEFAULT 0,
  p95_latency_ms INT NOT NULL DEFAULT 0,
  total_tokens   BIGINT NOT NULL DEFAULT 0,
  total_cost_cny DOUBLE PRECISION NOT NULL DEFAULT 0,
  results        JSONB NOT NULL DEFAULT '[]'::jsonb,
  triggered_by   TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_agent_eval_run_org_ont
  ON agent.eval_run (org_id, ontology, created_at DESC);

-- 5. Enable & force PostgreSQL Row-Level Security on all 4 newly created tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'agent.quota_policy',
    'agent.usage_ledger',
    'agent.eval_suite',
    'agent.eval_run'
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

-- 6. Grant privileges to the non-superuser RLS role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA agent TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA agent TO onto_tenant_rls;
  END IF;
END $$;
