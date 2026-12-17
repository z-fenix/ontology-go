-- Governance Data Health checks/alerts, native multi-stage Action approvals,
-- and scenario link-overlay edge property storage (all multi-tenant with PG RLS).

-- 1. Operational governance schema for Data Health checks & alerts.
CREATE SCHEMA IF NOT EXISTS ops;

CREATE TABLE IF NOT EXISTS ops.health_check_result (
  id              BIGSERIAL PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  object_type     TEXT NOT NULL,
  check_name      TEXT NOT NULL,
  check_kind      TEXT NOT NULL CHECK (check_kind IN ('FRESHNESS','COMPLETENESS','REFERENTIAL_INTEGRITY','UNIQUENESS')),
  status          TEXT NOT NULL CHECK (status IN ('HEALTHY','WARNING','UNHEALTHY','ERROR')),
  severity        TEXT NOT NULL DEFAULT 'WARNING' CHECK (severity IN ('INFO','WARNING','CRITICAL')),
  message         TEXT NOT NULL DEFAULT '',
  observed_value  DOUBLE PRECISION,
  threshold_value DOUBLE PRECISION,
  sample_count    BIGINT NOT NULL DEFAULT 0,
  details         JSONB NOT NULL DEFAULT '{}'::jsonb,
  checked_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_ops_health_check_lookup
  ON ops.health_check_result (org_id, ontology, object_type, check_name, checked_at DESC);
CREATE INDEX IF NOT EXISTS ix_ops_health_check_recent
  ON ops.health_check_result (org_id, ontology, checked_at DESC);

CREATE TABLE IF NOT EXISTS ops.health_alert (
  id          TEXT PRIMARY KEY,
  org_id      TEXT NOT NULL DEFAULT 'default',
  ontology    TEXT NOT NULL,
  object_type TEXT NOT NULL,
  check_name  TEXT NOT NULL,
  check_kind  TEXT NOT NULL,
  severity    TEXT NOT NULL DEFAULT 'WARNING' CHECK (severity IN ('INFO','WARNING','CRITICAL')),
  status      TEXT NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN','ACKNOWLEDGED','RESOLVED')),
  message     TEXT NOT NULL DEFAULT '',
  details     JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  resolved_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_ops_health_alert_org_ont
  ON ops.health_alert (org_id, ontology, status, created_at DESC);

-- 2. Native multi-stage Action approval workflow tables.
CREATE TABLE IF NOT EXISTS edits.approval_request (
  id                TEXT PRIMARY KEY,
  rid               TEXT NOT NULL UNIQUE,
  org_id            TEXT NOT NULL DEFAULT 'default',
  ontology          TEXT NOT NULL,
  ontology_version  BIGINT NOT NULL DEFAULT 0,
  action_type       TEXT NOT NULL,
  status            TEXT NOT NULL DEFAULT 'PENDING_APPROVAL'
                    CHECK (status IN ('PENDING_APPROVAL','APPROVED','REJECTED','EXPIRED','APPLIED','CONFLICT','FAILED')),
  current_stage     INT NOT NULL DEFAULT 0,
  stages            JSONB NOT NULL DEFAULT '[]'::jsonb,
  params            JSONB NOT NULL DEFAULT '{}'::jsonb,
  actor             JSONB NOT NULL DEFAULT '{}'::jsonb,
  baseline_versions JSONB NOT NULL DEFAULT '{}'::jsonb,
  summary           TEXT NOT NULL DEFAULT '',
  applied_action_rid TEXT NOT NULL DEFAULT '',
  error_message     TEXT NOT NULL DEFAULT '',
  expires_at        TIMESTAMPTZ,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_edits_approval_request_org_ont
  ON edits.approval_request (org_id, ontology, status, created_at DESC);

CREATE TABLE IF NOT EXISTS edits.approval_decision (
  id            BIGSERIAL PRIMARY KEY,
  org_id        TEXT NOT NULL DEFAULT 'default',
  request_id    TEXT NOT NULL REFERENCES edits.approval_request(id) ON DELETE CASCADE,
  stage_index   INT NOT NULL,
  approver_id   TEXT NOT NULL,
  approver_name TEXT NOT NULL DEFAULT '',
  decision      TEXT NOT NULL CHECK (decision IN ('APPROVE','REJECT','ESCALATE')),
  comment       TEXT NOT NULL DEFAULT '',
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, request_id, stage_index, approver_id)
);
CREATE INDEX IF NOT EXISTS ix_edits_approval_decision_req
  ON edits.approval_decision (org_id, request_id, stage_index, created_at ASC);

-- 3. Scenario link overlay edge properties support.
ALTER TABLE edits.scenario_link_overlay
  ADD COLUMN IF NOT EXISTS props JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 4. Enable & force PostgreSQL Row-Level Security on all newly created tenant-scoped tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'ops.health_check_result',
    'ops.health_alert',
    'edits.approval_request',
    'edits.approval_decision'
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

-- 5. Grant privileges to the non-superuser RLS role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA ops TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ops, edits TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ops, edits TO onto_tenant_rls;
  END IF;
END $$;
