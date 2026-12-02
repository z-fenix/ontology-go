-- Tracks the indexer's OpenSearch sync cursor per object type (Spec 4.2), separate from
-- indexer.sync_state (which tracks the datasource -> obj.* sync): this one tracks obj.* -> the
-- search index, and runs independently of it (the indexer reads a materialized object table's
-- own _updated_at/_pk, not the datasource).
CREATE TABLE IF NOT EXISTS indexer.search_state (
  ontology       TEXT NOT NULL,
  object_type    TEXT NOT NULL,
  cursor_ts      TIMESTAMPTZ,
  cursor_pk      TEXT,
  last_run_at    TIMESTAMPTZ,
  last_error     TEXT,
  PRIMARY KEY (ontology, object_type)
);
