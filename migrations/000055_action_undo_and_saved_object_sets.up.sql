-- Action Undo lineage & versioned edit snapshots, plus permanent Saved & Shared ObjectSets with ACLs.

-- 1. Extend edits.action_run with Undo linkage and UNDONE status.
ALTER TABLE edits.action_run
  ADD COLUMN IF NOT EXISTS reverted_action_rid TEXT,
  ADD COLUMN IF NOT EXISTS undone_by_rid       TEXT,
  ADD COLUMN IF NOT EXISTS undo_reason         TEXT NOT NULL DEFAULT '';

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'edits' AND t.relname = 'action_run' AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE edits.action_run DROP CONSTRAINT %I', con_name);
  END LOOP;
END $$;

ALTER TABLE edits.action_run
  ADD CONSTRAINT action_run_status_check CHECK (status IN (
    'RECEIVED','VALIDATED','WRITEBACK_PENDING','COMMITTED','FAILED','COMPENSATING','COMPENSATED','UNDONE'
  ));

CREATE INDEX IF NOT EXISTS ix_action_run_reverted
  ON edits.action_run (org_id, reverted_action_rid)
  WHERE reverted_action_rid IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS ux_action_run_undone_by
  ON edits.action_run (org_id, undone_by_rid)
  WHERE undone_by_rid IS NOT NULL;

-- 2. Extend edits.object_edit with version/marking/link-property snapshots for strict optimistic Undo.
ALTER TABLE edits.object_edit
  ADD COLUMN IF NOT EXISTS before_version    BIGINT,
  ADD COLUMN IF NOT EXISTS after_version     BIGINT,
  ADD COLUMN IF NOT EXISTS before_markings   TEXT[],
  ADD COLUMN IF NOT EXISTS after_markings    TEXT[],
  ADD COLUMN IF NOT EXISTS before_link_props JSONB;

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'edits' AND t.relname = 'object_edit' AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%op%'
  LOOP
    EXECUTE format('ALTER TABLE edits.object_edit DROP CONSTRAINT %I', con_name);
  END LOOP;
END $$;

ALTER TABLE edits.object_edit
  ADD CONSTRAINT object_edit_op_check CHECK (op IN (
    'CREATE','MODIFY','DELETE','LINK','UPDATE_LINK','UNLINK'
  ));

-- 3. Permanent Saved & Shared ObjectSets (DYNAMIC AST or STATIC pinned primary keys).
CREATE SCHEMA IF NOT EXISTS query;

CREATE TABLE IF NOT EXISTS query.saved_object_set (
  id                 TEXT        PRIMARY KEY,
  org_id             TEXT        NOT NULL DEFAULT 'default',
  ontology           TEXT        NOT NULL,
  name               TEXT        NOT NULL,
  description        TEXT        NOT NULL DEFAULT '',
  tags               TEXT[]      NOT NULL DEFAULT '{}',
  project_id         TEXT        NOT NULL DEFAULT '',
  kind               TEXT        NOT NULL CHECK (kind IN ('DYNAMIC', 'STATIC')),
  definition         JSONB,
  static_target_type TEXT        NOT NULL DEFAULT '',
  static_pks         TEXT[]      NOT NULL DEFAULT '{}',
  result_kind        TEXT        NOT NULL CHECK (result_kind IN ('OBJECT_TYPE', 'INTERFACE_TYPE')),
  result_type        TEXT        NOT NULL,
  visibility         TEXT        NOT NULL DEFAULT 'PRIVATE' CHECK (visibility IN ('PRIVATE', 'SHARED', 'ORG')),
  created_by         TEXT        NOT NULL,
  updated_by         TEXT        NOT NULL DEFAULT '',
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_saved_object_set_org_ont
  ON query.saved_object_set (org_id, ontology, updated_at DESC);

CREATE INDEX IF NOT EXISTS ix_saved_object_set_owner
  ON query.saved_object_set (org_id, ontology, created_by);

-- 4. Fine-grained user/group share ACL entries for Saved ObjectSets.
CREATE TABLE IF NOT EXISTS query.saved_object_set_acl (
  id             BIGSERIAL   PRIMARY KEY,
  org_id         TEXT        NOT NULL DEFAULT 'default',
  object_set_id  TEXT        NOT NULL REFERENCES query.saved_object_set(id) ON DELETE CASCADE,
  principal_kind TEXT        NOT NULL CHECK (principal_kind IN ('USER', 'GROUP')),
  principal_id   TEXT        NOT NULL,
  role           TEXT        NOT NULL CHECK (role IN ('VIEWER', 'EDITOR', 'OWNER')),
  granted_by     TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, object_set_id, principal_kind, principal_id)
);

CREATE INDEX IF NOT EXISTS ix_saved_object_set_acl_principal
  ON query.saved_object_set_acl (org_id, principal_kind, principal_id);

-- 5. Enforce tenant Row-Level Security on saved ObjectSet tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'query.saved_object_set',
    'query.saved_object_set_acl'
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

-- 6. Grant permissions to onto_tenant_rls role when configured.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      query.saved_object_set,
      query.saved_object_set_acl
    TO onto_tenant_rls;
    GRANT USAGE, SELECT ON SEQUENCE query.saved_object_set_acl_id_seq TO onto_tenant_rls;
  END IF;
END $$;
