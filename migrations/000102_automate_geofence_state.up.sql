-- Automate real-time geofence membership state ledger under strict tenant RLS
-- and widened trigger_kind constraints supporting GEOFENCE automations.

CREATE SCHEMA IF NOT EXISTS automate;

CREATE TABLE IF NOT EXISTS automate.geofence_membership (
  org_id          TEXT        NOT NULL DEFAULT 'default',
  ontology        TEXT        NOT NULL,
  automation_name TEXT        NOT NULL,
  object_type     TEXT        NOT NULL,
  pk              TEXT        NOT NULL,
  zone_key        TEXT        NOT NULL,
  inside          BOOLEAN     NOT NULL DEFAULT FALSE,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, automation_name, object_type, pk, zone_key)
);

CREATE INDEX IF NOT EXISTS ix_automate_geofence_membership_obj
  ON automate.geofence_membership (org_id, ontology, automation_name, object_type, pk);

CREATE INDEX IF NOT EXISTS ix_automate_geofence_membership_zone
  ON automate.geofence_membership (org_id, ontology, automation_name, zone_key)
  WHERE inside = TRUE;

ALTER TABLE automate.geofence_membership ENABLE ROW LEVEL SECURITY;
ALTER TABLE automate.geofence_membership FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON automate.geofence_membership;
CREATE POLICY tenant_isolation ON automate.geofence_membership
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- Widen trigger_kind check constraints on automate.run_history and automate.dead_letter to allow GEOFENCE.
DO $$
DECLARE
  con RECORD;
BEGIN
  FOR con IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'automate.run_history'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) ILIKE '%trigger_kind%'
  LOOP
    EXECUTE format('ALTER TABLE automate.run_history DROP CONSTRAINT IF EXISTS %I', con.conname);
  END LOOP;
END $$;

ALTER TABLE automate.run_history
  ADD CONSTRAINT ck_automate_run_history_trigger_kind
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES', 'GEOFENCE'));

DO $$
DECLARE
  con RECORD;
BEGIN
  FOR con IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'automate.dead_letter'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) ILIKE '%trigger_kind%'
  LOOP
    EXECUTE format('ALTER TABLE automate.dead_letter DROP CONSTRAINT IF EXISTS %I', con.conname);
  END LOOP;
END $$;

ALTER TABLE automate.dead_letter
  ADD CONSTRAINT ck_automate_dead_letter_trigger_kind
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES', 'GEOFENCE'));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA automate TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON automate.geofence_membership TO onto_tenant_rls;
  END IF;
END $$;
