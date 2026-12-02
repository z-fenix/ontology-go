-- Ontology migrations executed by OMS publishes (Spec §3.6). One row per migration key: a
-- migration that stays in the ontology sources runs once, and the row is its audit record
-- (who, which version, what it changed).
CREATE TABLE IF NOT EXISTS oms.applied_migration (
  ontology      TEXT        NOT NULL REFERENCES oms.ontology(api_name),
  migration_key TEXT        NOT NULL,
  kind          TEXT        NOT NULL,
  object_type   TEXT,
  version       BIGINT      NOT NULL,
  status        TEXT        NOT NULL CHECK (status IN ('APPLIED', 'SKIPPED')),
  applied_by    TEXT        NOT NULL,
  applied_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  details       JSONB       NOT NULL DEFAULT '{}',
  PRIMARY KEY (ontology, migration_key)
);
CREATE INDEX IF NOT EXISTS applied_migration_version ON oms.applied_migration (ontology, version);
