DO $$
DECLARE
  t RECORD;
BEGIN
  FOR t IN
    SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'obj' AND c.relkind IN ('r', 'p')
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = '_pipeline_ids' AND NOT a.attisdropped)
  LOOP
    EXECUTE format('ALTER TABLE obj.%I DROP COLUMN "_pipeline_ids", DROP COLUMN "_pipeline_props", DROP COLUMN "_unsourced_props"', t.relname);
  END LOOP;
END $$;
