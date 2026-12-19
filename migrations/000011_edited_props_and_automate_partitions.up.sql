-- Per-property edit timestamps (_edited_props JSONB), search mapping hash tracking,
-- and partitioned lease cursors for multi-replica automate-service.

DO $$
DECLARE
  r RECORD;
BEGIN
  FOR r IN
    SELECT table_schema, table_name
    FROM information_schema.columns
    WHERE table_schema = 'obj'
      AND column_name = '_edited_props'
      AND data_type = 'ARRAY'
  LOOP
    -- ALTER COLUMN ... TYPE cannot use a subquery, so a new column takes the place of the list.
    EXECUTE format('ALTER TABLE %I.%I ADD COLUMN "_edited_props_ts" JSONB NOT NULL DEFAULT ''{}''::jsonb', r.table_schema, r.table_name);
    EXECUTE format(
      'UPDATE %I.%I SET "_edited_props_ts" = (SELECT jsonb_object_agg(p, to_jsonb(COALESCE("_edit_ts", "_updated_at", now()))) FROM unnest("_edited_props") AS p) WHERE cardinality("_edited_props") > 0',
      r.table_schema, r.table_name
    );
    EXECUTE format('ALTER TABLE %I.%I DROP COLUMN "_edited_props"', r.table_schema, r.table_name);
    EXECUTE format('ALTER TABLE %I.%I RENAME COLUMN "_edited_props_ts" TO "_edited_props"', r.table_schema, r.table_name);
  END LOOP;
END $$;

ALTER TABLE indexer.search_state ADD COLUMN IF NOT EXISTS mapping_hash TEXT;

CREATE TABLE IF NOT EXISTS automate.partition_cursor (
  partition_id   INT PRIMARY KEY,
  last_outbox_id BIGINT NOT NULL DEFAULT 0,
  lease_owner    TEXT,
  lease_until    TIMESTAMPTZ,
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
