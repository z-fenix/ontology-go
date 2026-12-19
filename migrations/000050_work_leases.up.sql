-- Which replica of a background service works on an ontology of an organization. The others wait until it gives the
-- work up or stops renewing its claim.
CREATE TABLE IF NOT EXISTS ops.work_lease (
  org_id          TEXT NOT NULL DEFAULT 'default',
  worker          TEXT NOT NULL,            -- the service: "indexer" or "fga-sync"
  ontology        TEXT NOT NULL,
  holder          TEXT NOT NULL,            -- the replica
  token           BIGINT NOT NULL DEFAULT 1, -- one more for every new holder, see lease.Guard
  acquired_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at      TIMESTAMPTZ NOT NULL,
  requested_until TIMESTAMPTZ,              -- a single run (--once) waits for its turn
  PRIMARY KEY (org_id, worker, ontology)
);
ALTER TABLE ops.work_lease ENABLE ROW LEVEL SECURITY;
ALTER TABLE ops.work_lease FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON ops.work_lease;
CREATE POLICY tenant_isolation ON ops.work_lease
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON ops.work_lease TO onto_tenant_rls;
  END IF;
END $$;

-- A tuple is recorded before it is written to or deleted from OpenFGA and confirmed afterwards. One that is not
-- confirmed may or may not exist there, because a replica stopped in between.
ALTER TABLE authz.derived_tuple ADD COLUMN IF NOT EXISTS confirmed BOOLEAN NOT NULL DEFAULT true;
CREATE INDEX IF NOT EXISTS ix_derived_tuple_unconfirmed ON authz.derived_tuple (org_id, ontology, object_type, object_pk) WHERE NOT confirmed;

-- When every object was last compared, so that a replica that takes over does not start with all of them.
ALTER TABLE authz.sync_cursor ADD COLUMN IF NOT EXISTS last_full_at TIMESTAMPTZ;
