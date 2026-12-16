-- M1: per-property edit timestamps (_edited_props JSONB), search mapping hash tracking,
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
    EXECUTE format('ALTER TABLE %I.%I ALTER COLUMN "_edited_props" DROP DEFAULT', r.table_schema, r.table_name);
    EXECUTE format(
      'ALTER TABLE %I.%I ALTER COLUMN "_edited_props" TYPE JSONB USING COALESCE((SELECT jsonb_object_agg(p, to_jsonb(COALESCE("_edit_ts", "_updated_at", now()))) FROM unnest("_edited_props") AS p), ''{}''::jsonb)',
      r.table_schema, r.table_name
    );
    EXECUTE format('ALTER TABLE %I.%I ALTER COLUMN "_edited_props" SET DEFAULT ''{}''::jsonb', r.table_schema, r.table_name);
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
