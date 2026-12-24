-- Real-time Audit SIEM streaming destinations and monotonic per-table delivery cursors
-- with strict PostgreSQL 19 Row-Level Security and onto_tenant_rls grants.

CREATE TABLE IF NOT EXISTS iam.audit_siem_sink (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  name              TEXT        NOT NULL,
  kind              TEXT        NOT NULL CHECK (kind IN ('SYSLOG_TLS', 'WEBHOOK')),
  endpoint          TEXT        NOT NULL,
  tables            TEXT[]      NOT NULL DEFAULT ARRAY['iam.audit_log','oms.secret_audit','iam.checkpoint_event','audit.read_log']::text[],
  auth_secret_ref   TEXT        NOT NULL DEFAULT '',
  tls_ca_pem        TEXT        NOT NULL DEFAULT '',
  hmac_alg          TEXT        NOT NULL DEFAULT 'SHA256' CHECK (hmac_alg IN ('SHA256', 'SM3')),
  enabled           BOOLEAN     NOT NULL DEFAULT true,
  last_error        TEXT        NOT NULL DEFAULT '',
  last_delivered_at TIMESTAMPTZ,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT uq_iam_audit_siem_sink_org_name UNIQUE (org_id, name)
);

CREATE INDEX IF NOT EXISTS ix_iam_audit_siem_sink_org_enabled
  ON iam.audit_siem_sink (org_id, enabled, created_at DESC);

CREATE TABLE IF NOT EXISTS iam.audit_siem_cursor (
  sink_id         TEXT        NOT NULL REFERENCES iam.audit_siem_sink(id) ON DELETE CASCADE,
  org_id          TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  table_name      TEXT        NOT NULL,
  last_created_at TIMESTAMPTZ NOT NULL DEFAULT to_timestamp(0),
  last_id         TEXT        NOT NULL DEFAULT '',
  delivered_count BIGINT      NOT NULL DEFAULT 0,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (sink_id, table_name)
);

CREATE INDEX IF NOT EXISTS ix_iam_audit_siem_cursor_org
  ON iam.audit_siem_cursor (org_id, sink_id);

ALTER TABLE iam.audit_siem_sink ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.audit_siem_sink FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.audit_siem_sink;
CREATE POLICY tenant_isolation ON iam.audit_siem_sink
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE iam.audit_siem_cursor ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.audit_siem_cursor FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.audit_siem_cursor;
CREATE POLICY tenant_isolation ON iam.audit_siem_cursor
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.audit_siem_sink, iam.audit_siem_cursor TO onto_tenant_rls;
  END IF;
END $$;
