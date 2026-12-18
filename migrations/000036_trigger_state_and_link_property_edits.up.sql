-- State of threshold and time series triggers, at most one automation run per cause, and which properties of a
-- link were edited by an action.

-- 1. One row per automation that watches a condition: when it was last evaluated, and by which replica.
CREATE TABLE IF NOT EXISTS automate.trigger_watch (
  org_id      TEXT NOT NULL DEFAULT 'default',
  ontology    TEXT NOT NULL,
  automation  TEXT NOT NULL,
  subject     TEXT NOT NULL,                  -- what is watched; another subject starts afresh
  baseline    BOOLEAN NOT NULL DEFAULT FALSE, -- every object has been evaluated once
  checked_at  TIMESTAMPTZ,
  lease_owner TEXT,
  lease_until TIMESTAMPTZ,
  PRIMARY KEY (org_id, ontology, automation)
);

-- 2. Whether the condition holds, per object (pk) or for the whole set (pk ''). Each time the condition begins to
--    hold is an episode with its own number; the automation runs once for each.
CREATE SEQUENCE IF NOT EXISTS automate.trigger_episode;
CREATE TABLE IF NOT EXISTS automate.trigger_state (
  org_id        TEXT NOT NULL DEFAULT 'default',
  ontology      TEXT NOT NULL,
  automation    TEXT NOT NULL,
  pk            TEXT NOT NULL DEFAULT '',
  active        BOOLEAN,                      -- NULL: not known yet
  metric        DOUBLE PRECISION,
  episode       BIGINT NOT NULL DEFAULT 0,
  fired_episode BIGINT NOT NULL DEFAULT 0,
  last_fired_at TIMESTAMPTZ,
  changed_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, automation, pk)
);
CREATE INDEX IF NOT EXISTS ix_automate_trigger_state_pending
  ON automate.trigger_state (org_id, ontology, automation) WHERE fired_episode < episode;

DO $$
DECLARE
  tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY['automate.trigger_watch', 'automate.trigger_state'] LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON automate.trigger_watch, automate.trigger_state TO onto_tenant_rls;
    GRANT USAGE, SELECT ON SEQUENCE automate.trigger_episode TO onto_tenant_rls;
  END IF;
END $$;

-- 3. The change or episode a run belongs to. Runs recorded earlier have none.
ALTER TABLE automate.run ADD COLUMN IF NOT EXISTS cause TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS ux_automate_run_cause
  ON automate.run (org_id, ontology, automation, cause) WHERE cause IS NOT NULL;

-- 4. Link tables note which properties an action set, as object tables do, so that the data source fills in the
--    others. What the rows changed by actions hold today counts as set by an action.
DO $$
DECLARE
  rec RECORD;
  props TEXT;
BEGIN
  FOR rec IN
    SELECT c.oid, c.relname
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'obj' AND c.relkind IN ('r', 'p')
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'from_pk' AND NOT a.attisdropped)
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'to_pk' AND NOT a.attisdropped)
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = '_source' AND NOT a.attisdropped)
      AND NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = '_edited_props' AND NOT a.attisdropped)
  LOOP
    EXECUTE format('ALTER TABLE obj.%I ADD COLUMN "_edited_props" JSONB NOT NULL DEFAULT ''{}''::jsonb', rec.relname);
    SELECT string_agg(format('%L, CASE WHEN %I IS NOT NULL THEN to_jsonb("_updated_at") END', a.attname, a.attname), ', ')
      INTO props
      FROM pg_attribute a
      WHERE a.attrelid = rec.oid AND a.attnum > 0 AND NOT a.attisdropped
        AND a.attname NOT IN ('_org_id', 'from_pk', 'to_pk', '_source', '_deleted', '_updated_at', '_edited_props');
    IF props IS NOT NULL THEN
      EXECUTE format('ALTER TABLE obj.%I NO FORCE ROW LEVEL SECURITY', rec.relname);
      EXECUTE format('UPDATE obj.%I SET "_edited_props" = jsonb_strip_nulls(jsonb_build_object(%s)) WHERE "_source" = ''EDIT''', rec.relname, props);
      EXECUTE format('ALTER TABLE obj.%I FORCE ROW LEVEL SECURITY', rec.relname);
    END IF;
  END LOOP;
END $$;
