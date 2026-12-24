-- Temporal link snapshots for point-in-time graph traversal and master data entity merge/unmerge ledgers
-- with strict PostgreSQL 19 Row-Level Security and onto_tenant_rls grants.

ALTER TABLE obj_history.object_snapshot
  ADD COLUMN IF NOT EXISTS before_markings TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[];

ALTER TABLE obj_history.object_snapshot
  ADD COLUMN IF NOT EXISTS after_markings TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[];

ALTER TABLE obj_history.object_snapshot
  DROP CONSTRAINT IF EXISTS object_snapshot_source_check;

ALTER TABLE obj_history.object_snapshot
  ADD CONSTRAINT object_snapshot_source_check
  CHECK (source IN ('ACTION','DATASOURCE','SCENARIO_COMMIT','MIGRATION','PIPELINE','ENTITY_MERGE'));

CREATE TABLE IF NOT EXISTS obj_history.link_snapshot (
  id           BIGSERIAL   PRIMARY KEY,
  org_id       TEXT        NOT NULL DEFAULT 'default',
  ontology     TEXT        NOT NULL,
  link_type    TEXT        NOT NULL,
  from_type    TEXT        NOT NULL,
  from_pk      TEXT        NOT NULL,
  to_type      TEXT        NOT NULL,
  to_pk        TEXT        NOT NULL,
  op           TEXT        NOT NULL CHECK (op IN ('ADD','UPDATE','REMOVE','SYNC')),
  source       TEXT        NOT NULL DEFAULT 'ACTION' CHECK (source IN ('ACTION','DATASOURCE','SCENARIO_COMMIT','ENTITY_MERGE')),
  actor        TEXT        NOT NULL DEFAULT '',
  action_rid   TEXT        NOT NULL DEFAULT '',
  before_props JSONB,
  after_props  JSONB,
  recorded_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_obj_history_link_from
  ON obj_history.link_snapshot (org_id, ontology, link_type, from_pk, recorded_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS ix_obj_history_link_to
  ON obj_history.link_snapshot (org_id, ontology, link_type, to_pk, recorded_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS ix_obj_history_link_time
  ON obj_history.link_snapshot (org_id, ontology, link_type, recorded_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS edits.object_merge_ledger (
  id                     TEXT        PRIMARY KEY,
  org_id                 TEXT        NOT NULL DEFAULT 'default',
  ontology               TEXT        NOT NULL,
  object_type            TEXT        NOT NULL,
  target_pk              TEXT        NOT NULL,
  source_pks             TEXT[]      NOT NULL,
  status                 TEXT        NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE','UNMERGED')),
  field_resolutions      JSONB       NOT NULL DEFAULT '{}'::jsonb,
  target_before_props    JSONB       NOT NULL DEFAULT '{}'::jsonb,
  target_before_markings TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  target_after_version   BIGINT      NOT NULL DEFAULT 1,
  source_snapshots       JSONB       NOT NULL DEFAULT '[]'::jsonb,
  migrated_links         JSONB       NOT NULL DEFAULT '[]'::jsonb,
  actor                  TEXT        NOT NULL,
  reason                 TEXT        NOT NULL DEFAULT '',
  merged_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
  unmerged_at            TIMESTAMPTZ,
  unmerged_by            TEXT        NOT NULL DEFAULT '',
  unmerge_reason         TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS ix_edits_merge_ledger_lookup
  ON edits.object_merge_ledger (org_id, ontology, object_type, status, merged_at DESC);

CREATE TABLE IF NOT EXISTS edits.object_merge_source (
  org_id      TEXT        NOT NULL DEFAULT 'default',
  ontology    TEXT        NOT NULL,
  object_type TEXT        NOT NULL,
  source_pk   TEXT        NOT NULL,
  merge_id    TEXT        NOT NULL REFERENCES edits.object_merge_ledger(id) ON DELETE CASCADE,
  target_pk   TEXT        NOT NULL,
  active      BOOLEAN     NOT NULL DEFAULT true,
  merged_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, object_type, source_pk, merge_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_edits_merge_source_active
  ON edits.object_merge_source (org_id, ontology, object_type, source_pk)
  WHERE active = true;

CREATE INDEX IF NOT EXISTS ix_edits_merge_source_merge_id
  ON edits.object_merge_source (org_id, merge_id);

ALTER TABLE obj_history.link_snapshot ENABLE ROW LEVEL SECURITY;
ALTER TABLE obj_history.link_snapshot FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON obj_history.link_snapshot;
CREATE POLICY tenant_isolation ON obj_history.link_snapshot
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.object_merge_ledger ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.object_merge_ledger FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.object_merge_ledger;
CREATE POLICY tenant_isolation ON edits.object_merge_ledger
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.object_merge_source ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.object_merge_source FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.object_merge_source;
CREATE POLICY tenant_isolation ON edits.object_merge_source
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA obj_history, edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON obj_history.link_snapshot, edits.object_merge_ledger, edits.object_merge_source TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA obj_history, edits TO onto_tenant_rls;
  END IF;
END $$;
