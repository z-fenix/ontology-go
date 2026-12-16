DROP TABLE IF EXISTS automate.partition_cursor;

ALTER TABLE indexer.search_state DROP COLUMN IF EXISTS mapping_hash;

DO $$
DECLARE
  r RECORD;
BEGIN
  FOR r IN
    SELECT table_schema, table_name
    FROM information_schema.columns
    WHERE table_schema = 'obj'
      AND column_name = '_edited_props'
      AND data_type = 'jsonb'
  LOOP
    EXECUTE format('ALTER TABLE %I.%I ALTER COLUMN "_edited_props" DROP DEFAULT', r.table_schema, r.table_name);
    EXECUTE format(
      'ALTER TABLE %I.%I ALTER COLUMN "_edited_props" TYPE TEXT[] USING COALESCE(ARRAY(SELECT jsonb_object_keys("_edited_props") ORDER BY 1), ''{}''::text[])',
      r.table_schema, r.table_name
    );
    EXECUTE format('ALTER TABLE %I.%I ALTER COLUMN "_edited_props" SET DEFAULT ''{}''', r.table_schema, r.table_name);
  END LOOP;
END $$;
