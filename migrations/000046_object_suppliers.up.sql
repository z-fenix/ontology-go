-- Objects that both the datasource of their type and pipelines supply.
--   _pipeline_ids     the pipelines that supply the object. It stays when the datasource drops it.
--   _pipeline_props   the values they last supplied. Those of properties that the datasource supplies as well take
--                     effect when the datasource drops the object.
--   _unsourced_props  the properties that the datasource does not supply, and that pipelines may therefore set.
-- Objects written before have neither: the next run of the pipeline marks those that it writes.
DO $$
DECLARE
  t RECORD;
BEGIN
  FOR t IN
    SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'obj' AND c.relkind IN ('r', 'p')
      AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = '_source_ts' AND NOT a.attisdropped)
  LOOP
    EXECUTE format('ALTER TABLE obj.%I
      ADD COLUMN IF NOT EXISTS "_pipeline_ids" TEXT[] NOT NULL DEFAULT ''{}'',
      ADD COLUMN IF NOT EXISTS "_pipeline_props" JSONB,
      ADD COLUMN IF NOT EXISTS "_unsourced_props" TEXT[] NOT NULL DEFAULT ''{}''', t.relname);
  END LOOP;
END $$;
