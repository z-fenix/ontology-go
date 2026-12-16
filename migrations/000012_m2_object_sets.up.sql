-- Spec M2: Temporary 24h-TTL ObjectSet handle registry for composable ObjectSet ASTs.
CREATE SCHEMA IF NOT EXISTS query;

CREATE TABLE IF NOT EXISTS query.object_set (
  id           TEXT PRIMARY KEY,
  ontology     TEXT NOT NULL,
  definition   JSONB NOT NULL,
  result_kind  TEXT NOT NULL CHECK (result_kind IN ('OBJECT_TYPE', 'INTERFACE_TYPE')),
  result_type  TEXT NOT NULL,
  created_by   TEXT NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at   TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_object_set_expires ON query.object_set (expires_at);
