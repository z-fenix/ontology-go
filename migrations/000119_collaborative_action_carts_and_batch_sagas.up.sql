-- Persistent collaborative Workshop action carts, atomic batch writeback saga tracking,
-- and asynchronous streaming CSV/XLSX bulk import metadata.
-- All tenant tables enforce PostgreSQL 19 row-level security (ENABLE + FORCE) scoped by app.current_org_id.

CREATE TABLE IF NOT EXISTS edits.workshop_action_cart (
  id            TEXT        PRIMARY KEY,
  org_id        TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  ontology      TEXT        NOT NULL,
  branch        TEXT        NOT NULL DEFAULT 'main',
  app_api_name  TEXT        NOT NULL,
  scenario_id   TEXT        NOT NULL DEFAULT '',
  owner_id      TEXT        NOT NULL,
  collaborators TEXT[]      NOT NULL DEFAULT '{}'::text[],
  items_json    JSONB       NOT NULL DEFAULT '[]'::jsonb,
  version       BIGINT      NOT NULL DEFAULT 1,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, branch, app_api_name, scenario_id, owner_id)
);

CREATE INDEX IF NOT EXISTS idx_workshop_action_cart_lookup
  ON edits.workshop_action_cart (org_id, ontology, branch, app_api_name, scenario_id, updated_at DESC);

ALTER TABLE edits.workshop_action_cart ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.workshop_action_cart FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.workshop_action_cart;
CREATE POLICY tenant_isolation ON edits.workshop_action_cart
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.side_effect_run
  ADD COLUMN IF NOT EXISTS batch_id            TEXT,
  ADD COLUMN IF NOT EXISTS batch_step_index    INTEGER,
  ADD COLUMN IF NOT EXISTS compensation_status TEXT,
  ADD COLUMN IF NOT EXISTS compensate_request  JSONB,
  ADD COLUMN IF NOT EXISTS touched_objects     JSONB;

CREATE INDEX IF NOT EXISTS idx_side_effect_run_batch
  ON edits.side_effect_run (org_id, batch_id, batch_step_index)
  WHERE batch_id IS NOT NULL;

ALTER TABLE edits.side_effect_run DROP CONSTRAINT IF EXISTS side_effect_run_status_check;
ALTER TABLE edits.side_effect_run ADD CONSTRAINT side_effect_run_status_check
  CHECK (status IN ('PENDING', 'SUCCEEDED', 'FAILED', 'COMPENSATED'));

ALTER TABLE edits.object_writeback_status DROP CONSTRAINT IF EXISTS object_writeback_status_status_check;
ALTER TABLE edits.object_writeback_status ADD CONSTRAINT object_writeback_status_status_check
  CHECK (status IN ('PENDING', 'SYNCED', 'RETRYING', 'FAILED', 'FAILED_DLQ', 'COMPENSATED', 'DISCARDED'));

ALTER TABLE edits.action_job
  ADD COLUMN IF NOT EXISTS import_filename TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS source_format   TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS scenario_id     TEXT NOT NULL DEFAULT '';

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.workshop_action_cart TO onto_tenant_rls;
  END IF;
END $$;
