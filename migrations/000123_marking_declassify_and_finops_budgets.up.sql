-- 000123: Controlled CBAC marking declassification grants and proactive FinOps budget guardrails.

-- 1. Explicit per-marking DECLASSIFY privilege grants (strict PG 19 FORCE RLS, time-bounded).
CREATE TABLE IF NOT EXISTS iam.marking_declassify_grant (
  id           TEXT        PRIMARY KEY,
  org_id       TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  marking_id   TEXT        NOT NULL REFERENCES iam.marking(id) ON DELETE CASCADE,
  subject_type TEXT        NOT NULL CHECK (subject_type IN ('user', 'group', 'role')),
  subject_id   TEXT        NOT NULL,
  expires_at   TIMESTAMPTZ,
  granted_by   TEXT        NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, marking_id, subject_type, subject_id)
);

CREATE INDEX IF NOT EXISTS ix_iam_declassify_grant_subject
  ON iam.marking_declassify_grant (org_id, subject_type, subject_id);

CREATE INDEX IF NOT EXISTS ix_iam_declassify_grant_expires
  ON iam.marking_declassify_grant (expires_at) WHERE expires_at IS NOT NULL;

ALTER TABLE iam.marking_declassify_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.marking_declassify_grant FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON iam.marking_declassify_grant;
DROP POLICY IF EXISTS tenant_isolation ON iam.marking_declassify_grant;
CREATE POLICY tenant_isolation ON iam.marking_declassify_grant
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 2. Proactive FinOps Budgets & Alert Deduplication Ledger (strict PG 19 FORCE RLS).
CREATE SCHEMA IF NOT EXISTS ops;

CREATE TABLE IF NOT EXISTS ops.finops_budget (
  id                     TEXT             PRIMARY KEY,
  org_id                 TEXT             NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  name                   TEXT             NOT NULL,
  scope_kind             TEXT             NOT NULL CHECK (scope_kind IN ('ORGANIZATION', 'ONTOLOGY', 'AGENT_TYPE', 'PIPELINE')),
  scope_id               TEXT             NOT NULL DEFAULT '*',
  period                 TEXT             NOT NULL CHECK (period IN ('DAILY', 'MONTHLY')),
  metric                 TEXT             NOT NULL CHECK (metric IN ('AI_COST_CNY', 'API_CALLS', 'PIPELINE_DURATION_MS', 'COMPUTE_SECONDS')),
  limit_value            DOUBLE PRECISION NOT NULL CHECK (limit_value > 0),
  warn_percent           INT              NOT NULL DEFAULT 80 CHECK (warn_percent BETWEEN 1 AND 100),
  enforcement_mode       TEXT             NOT NULL DEFAULT 'WARN_ONLY' CHECK (enforcement_mode IN ('WARN_ONLY', 'HARD_CAP')),
  enabled                BOOLEAN          NOT NULL DEFAULT true,
  override_limit_value   DOUBLE PRECISION,
  override_expires_at    TIMESTAMPTZ,
  override_justification TEXT             NOT NULL DEFAULT '',
  override_by            TEXT             NOT NULL DEFAULT '',
  created_by             TEXT             NOT NULL DEFAULT '',
  created_at             TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at             TIMESTAMPTZ      NOT NULL DEFAULT now(),
  UNIQUE (org_id, scope_kind, scope_id, period, metric)
);

CREATE INDEX IF NOT EXISTS ix_ops_finops_budget_org_scope
  ON ops.finops_budget (org_id, enabled, scope_kind, metric);

ALTER TABLE ops.finops_budget ENABLE ROW LEVEL SECURITY;
ALTER TABLE ops.finops_budget FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON ops.finops_budget;
DROP POLICY IF EXISTS tenant_isolation ON ops.finops_budget;
CREATE POLICY tenant_isolation ON ops.finops_budget
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

CREATE TABLE IF NOT EXISTS ops.finops_budget_alert (
  id                TEXT             PRIMARY KEY,
  org_id            TEXT             NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  budget_id         TEXT             NOT NULL REFERENCES ops.finops_budget(id) ON DELETE CASCADE,
  period_key        TEXT             NOT NULL,
  severity          TEXT             NOT NULL CHECK (severity IN ('WARN', 'BREACH')),
  used_value        DOUBLE PRECISION NOT NULL,
  limit_value       DOUBLE PRECISION NOT NULL,
  utilization_ratio DOUBLE PRECISION NOT NULL,
  notified_at       TIMESTAMPTZ      NOT NULL DEFAULT now(),
  UNIQUE (org_id, budget_id, period_key, severity)
);

CREATE INDEX IF NOT EXISTS ix_ops_finops_budget_alert_org_time
  ON ops.finops_budget_alert (org_id, notified_at DESC);

ALTER TABLE ops.finops_budget_alert ENABLE ROW LEVEL SECURITY;
ALTER TABLE ops.finops_budget_alert FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON ops.finops_budget_alert;
DROP POLICY IF EXISTS tenant_isolation ON ops.finops_budget_alert;
CREATE POLICY tenant_isolation ON ops.finops_budget_alert
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam, ops TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.marking_declassify_grant, ops.finops_budget, ops.finops_budget_alert TO onto_tenant_rls;
  END IF;
END $$;
