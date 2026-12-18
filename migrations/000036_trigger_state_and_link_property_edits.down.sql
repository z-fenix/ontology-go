DO $$
DECLARE
  rec RECORD;
BEGIN
  FOR rec IN
    SELECT c.relname
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'obj' AND c.relkind IN ('r', 'p')
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'from_pk' AND NOT a.attisdropped)
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'to_pk' AND NOT a.attisdropped)
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = '_edited_props' AND NOT a.attisdropped)
  LOOP
    EXECUTE format('ALTER TABLE obj.%I DROP COLUMN "_edited_props"', rec.relname);
  END LOOP;
END $$;

DROP INDEX IF EXISTS automate.ux_automate_run_cause;
ALTER TABLE automate.run DROP COLUMN IF EXISTS cause;
DROP TABLE IF EXISTS automate.trigger_state;
DROP TABLE IF EXISTS automate.trigger_watch;
DROP SEQUENCE IF EXISTS automate.trigger_episode;
