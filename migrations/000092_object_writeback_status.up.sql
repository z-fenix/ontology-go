-- Per-object external writeback synchronization status ledger with strict PostgreSQL 19 RLS
-- and onto_tenant_rls role grants.

CREATE SCHEMA IF NOT EXISTS edits;

CREATE TABLE IF NOT EXISTS edits.object_writeback_status (
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  object_type       TEXT        NOT NULL,
  pk                TEXT        NOT NULL,
  sink_name         TEXT        NOT NULL,
  status            TEXT        NOT NULL CHECK (status IN ('PENDING', 'SYNCED', 'RETRYING', 'FAILED_DLQ', 'DISCARDED')),
  last_outbox_id    BIGINT      NOT NULL DEFAULT 0,
  attempts          INT         NOT NULL DEFAULT 0,
  last_error        TEXT        NOT NULL DEFAULT '',
  last_delivered_at TIMESTAMPTZ,
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, object_type, pk, sink_name)
);

CREATE INDEX IF NOT EXISTS ix_edits_object_writeback_status_lookup
  ON edits.object_writeback_status (org_id, ontology, status, updated_at DESC);

ALTER TABLE edits.object_writeback_status ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.object_writeback_status FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.object_writeback_status;
CREATE POLICY tenant_isolation ON edits.object_writeback_status
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.object_writeback_status TO onto_tenant_rls;
  END IF;
END $$;
