-- Governed watermarked object exports, Four-Eyes security governance policy & change requests
-- (all tables enforce strict PostgreSQL 19 tenant RLS and grant onto_tenant_rls).

CREATE SCHEMA IF NOT EXISTS iam;
CREATE SCHEMA IF NOT EXISTS query;

-- 1. Organization-level security governance & export policy.
CREATE TABLE IF NOT EXISTS iam.security_governance_policy (
  org_id                           TEXT        PRIMARY KEY,
  require_dual_approval_for_security BOOLEAN   NOT NULL DEFAULT FALSE,
  export_max_rows                  INT         NOT NULL DEFAULT 50000
                                   CHECK (export_max_rows > 0 AND export_max_rows <= 50000),
  export_approval_threshold_rows   INT         NOT NULL DEFAULT 0
                                   CHECK (export_approval_threshold_rows >= 0),
  export_require_428_on_sensitive  BOOLEAN     NOT NULL DEFAULT TRUE,
  updated_by                       TEXT        NOT NULL DEFAULT '',
  updated_at                       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 2. Four-Eyes approval ledger for 6 high-risk security configuration change kinds.
CREATE TABLE IF NOT EXISTS iam.security_change_request (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  change_kind      TEXT        NOT NULL CHECK (change_kind IN (
                                 'MARKING_POLICY',
                                 'RESTRICTED_VIEW',
                                 'EGRESS_POLICY',
                                 'SCIM_TOKEN',
                                 'AUDIT_RETENTION',
                                 'ROLE_BINDING'
                               )),
  target_id        TEXT        NOT NULL DEFAULT '',
  payload_json     JSONB       NOT NULL DEFAULT '{}'::jsonb,
  diff_summary     TEXT        NOT NULL DEFAULT '',
  requested_by     TEXT        NOT NULL,
  justification    TEXT        NOT NULL DEFAULT '',
  status           TEXT        NOT NULL DEFAULT 'PENDING' CHECK (status IN (
                                 'PENDING',
                                 'APPROVED',
                                 'REJECTED',
                                 'EXECUTED',
                                 'CANCELLED'
                               )),
  decided_by       TEXT        NOT NULL DEFAULT '',
  decision_note    TEXT        NOT NULL DEFAULT '',
  decided_at       TIMESTAMPTZ,
  executed_at      TIMESTAMPTZ,
  error_message    TEXT        NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_security_change_request_org_status
  ON iam.security_change_request (org_id, status, created_at DESC);

-- 3. Governed CSV/Excel business export job & approval ledger.
CREATE TABLE IF NOT EXISTS query.export_job (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  object_type       TEXT        NOT NULL,
  format            TEXT        NOT NULL CHECK (format IN ('csv', 'xlsx')),
  row_count         INT         NOT NULL DEFAULT 0,
  redacted_columns  TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  markings_seen     TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  watermark_digest  TEXT        NOT NULL DEFAULT '',
  justification     TEXT        NOT NULL DEFAULT '',
  status            TEXT        NOT NULL DEFAULT 'COMPLETED' CHECK (status IN (
                                  'PENDING_APPROVAL',
                                  'APPROVED',
                                  'COMPLETED',
                                  'REJECTED'
                                )),
  requested_by      TEXT        NOT NULL,
  approved_by       TEXT        NOT NULL DEFAULT '',
  decision_note     TEXT        NOT NULL DEFAULT '',
  request_payload   JSONB       NOT NULL DEFAULT '{}'::jsonb,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  completed_at      TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_query_export_job_org_ont_time
  ON query.export_job (org_id, ontology, created_at DESC);

-- Enable & force strict PostgreSQL 19 Row-Level Security on all new tables.
ALTER TABLE iam.security_governance_policy ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.security_governance_policy FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.security_governance_policy;
CREATE POLICY tenant_isolation ON iam.security_governance_policy
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE iam.security_change_request ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.security_change_request FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.security_change_request;
CREATE POLICY tenant_isolation ON iam.security_change_request
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE query.export_job ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.export_job FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.export_job;
CREATE POLICY tenant_isolation ON query.export_job
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam, query TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      iam.security_governance_policy,
      iam.security_change_request,
      query.export_job
    TO onto_tenant_rls;
  END IF;
END $$;
