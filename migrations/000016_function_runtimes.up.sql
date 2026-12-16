-- Dynamic pluggable function runtime registry managed by OMS and hot-reloaded by action/query/automate services.
CREATE TABLE IF NOT EXISTS oms.function_runtime (
  ontology             TEXT NOT NULL,
  runtime_name         TEXT NOT NULL,
  base_url             TEXT NOT NULL,
  auth_token_ref       TEXT NOT NULL DEFAULT '',
  timeout_ms           INT  NOT NULL DEFAULT 10000,
  max_concurrency      INT  NOT NULL DEFAULT 0,
  status               TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE','DISABLED')),
  discovered_functions JSONB NOT NULL DEFAULT '[]'::jsonb,
  health_status        TEXT NOT NULL DEFAULT 'UNKNOWN',
  last_checked_at      TIMESTAMPTZ,
  updated_by           TEXT NOT NULL DEFAULT '',
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ontology, runtime_name)
);
CREATE INDEX IF NOT EXISTS function_runtime_status ON oms.function_runtime (ontology, status);
