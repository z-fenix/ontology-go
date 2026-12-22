-- Lightweight container function hosting (Docker / Rootless Podman + External dual-driver),
-- immutable versioned releases, canary traffic routing, automatic rollback, and audit trail.

-- 1. Function package registry: one logical runtime per (org, ontology, runtime_name).
CREATE TABLE IF NOT EXISTS oms.function_package (
  id                        TEXT             PRIMARY KEY,
  org_id                    TEXT             NOT NULL DEFAULT 'default',
  ontology                  TEXT             NOT NULL,
  runtime_name              TEXT             NOT NULL,
  driver                    TEXT             NOT NULL DEFAULT 'EXTERNAL'
                            CHECK (driver IN ('DOCKER', 'EXTERNAL')),
  language                  TEXT             NOT NULL DEFAULT 'go'
                            CHECK (language IN ('go', 'typescript', 'python', 'custom')),
  description               TEXT             NOT NULL DEFAULT '',
  runtime_token_enc         BYTEA,
  runtime_token_nonce       BYTEA,
  runtime_token_hint        TEXT             NOT NULL DEFAULT '',
  default_timeout_ms        INT              NOT NULL DEFAULT 10000 CHECK (default_timeout_ms > 0),
  default_max_concurrency   INT              NOT NULL DEFAULT 16 CHECK (default_max_concurrency >= 0),
  max_standby_releases      INT              NOT NULL DEFAULT 2 CHECK (max_standby_releases >= 0),
  auto_rollback_enabled     BOOLEAN          NOT NULL DEFAULT true,
  auto_rollback_error_rate  DOUBLE PRECISION NOT NULL DEFAULT 0.20
                            CHECK (auto_rollback_error_rate > 0 AND auto_rollback_error_rate <= 1),
  auto_rollback_min_samples INT              NOT NULL DEFAULT 10 CHECK (auto_rollback_min_samples >= 1),
  active_release_id         TEXT             NOT NULL DEFAULT '',
  canary_release_id         TEXT             NOT NULL DEFAULT '',
  canary_weight             INT              NOT NULL DEFAULT 0 CHECK (canary_weight >= 0 AND canary_weight <= 100),
  rollout_rules             JSONB            NOT NULL DEFAULT '[]'::jsonb,
  created_by                TEXT             NOT NULL DEFAULT '',
  updated_by                TEXT             NOT NULL DEFAULT '',
  created_at                TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at                TIMESTAMPTZ      NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, runtime_name)
);
CREATE INDEX IF NOT EXISTS ix_oms_function_package_org_ont
  ON oms.function_package (org_id, ontology, runtime_name);

-- 2. Immutable versioned function releases belonging to a function package.
CREATE TABLE IF NOT EXISTS oms.function_release (
  id                    TEXT        PRIMARY KEY,
  org_id                TEXT        NOT NULL DEFAULT 'default',
  package_id            TEXT        NOT NULL REFERENCES oms.function_package(id) ON DELETE CASCADE,
  ontology              TEXT        NOT NULL,
  runtime_name          TEXT        NOT NULL,
  version               TEXT        NOT NULL,
  seq                   BIGINT      NOT NULL,
  driver                TEXT        NOT NULL CHECK (driver IN ('DOCKER', 'EXTERNAL')),
  image_ref             TEXT        NOT NULL DEFAULT '',
  image_digest          TEXT        NOT NULL DEFAULT '',
  external_url          TEXT        NOT NULL DEFAULT '',
  container_port        INT         NOT NULL DEFAULT 9100 CHECK (container_port > 0 AND container_port <= 65535),
  replicas              INT         NOT NULL DEFAULT 1 CHECK (replicas >= 1 AND replicas <= 16),
  cpu_millicores        INT         NOT NULL DEFAULT 500 CHECK (cpu_millicores >= 50 AND cpu_millicores <= 16000),
  memory_mb             INT         NOT NULL DEFAULT 256 CHECK (memory_mb >= 32 AND memory_mb <= 32768),
  pids_limit            INT         NOT NULL DEFAULT 128 CHECK (pids_limit >= 16 AND pids_limit <= 4096),
  env_secret_refs       JSONB       NOT NULL DEFAULT '{}'::jsonb,
  status                TEXT        NOT NULL DEFAULT 'DEPLOYING'
                        CHECK (status IN ('DEPLOYING','READY','CANARY','ACTIVE','STANDBY','RETIRED','FAILED')),
  endpoints             JSONB       NOT NULL DEFAULT '[]'::jsonb,
  container_ids         JSONB       NOT NULL DEFAULT '[]'::jsonb,
  discovered_functions  JSONB       NOT NULL DEFAULT '[]'::jsonb,
  missing_contract_refs JSONB       NOT NULL DEFAULT '[]'::jsonb,
  health_status         TEXT        NOT NULL DEFAULT 'UNKNOWN',
  failure_reason        TEXT        NOT NULL DEFAULT '',
  notes                 TEXT        NOT NULL DEFAULT '',
  created_by            TEXT        NOT NULL DEFAULT '',
  created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  activated_at          TIMESTAMPTZ,
  retired_at            TIMESTAMPTZ,
  UNIQUE (org_id, package_id, version),
  UNIQUE (org_id, package_id, seq)
);
CREATE INDEX IF NOT EXISTS ix_oms_function_release_pkg_seq
  ON oms.function_release (org_id, package_id, seq DESC);

-- 3. Immutable function hosting lifecycle audit events.
CREATE TABLE IF NOT EXISTS oms.function_host_audit (
  id           BIGSERIAL   PRIMARY KEY,
  org_id       TEXT        NOT NULL DEFAULT 'default',
  ontology     TEXT        NOT NULL,
  runtime_name TEXT        NOT NULL,
  action       TEXT        NOT NULL CHECK (action IN (
    'PACKAGE_UPSERT', 'RELEASE_DEPLOY', 'RELEASE_FAILED', 'RELEASE_PROMOTE',
    'ROLLOUT_UPDATE', 'RELEASE_ROLLBACK', 'AUTO_ROLLBACK', 'RELEASE_RETIRE', 'TOKEN_ROTATE'
  )),
  actor        TEXT        NOT NULL DEFAULT '',
  from_version TEXT        NOT NULL DEFAULT '',
  to_version   TEXT        NOT NULL DEFAULT '',
  summary      TEXT        NOT NULL DEFAULT '',
  details      JSONB       NOT NULL DEFAULT '{}'::jsonb,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_oms_function_host_audit_org_ont
  ON oms.function_host_audit (org_id, ontology, runtime_name, created_at DESC);

-- 4. Allow draft branch overlays on oms.function_runtime to pin a candidate release version.
ALTER TABLE oms.function_runtime
  ADD COLUMN IF NOT EXISTS target_release_version TEXT NOT NULL DEFAULT '';

-- 5. Enable and force tenant Row-Level Security on all function hosting tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.function_package',
    'oms.function_release',
    'oms.function_host_audit'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- 6. Grant permissions to onto_tenant_rls role when configured.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      oms.function_package,
      oms.function_release,
      oms.function_host_audit
    TO onto_tenant_rls;
    GRANT USAGE, SELECT ON SEQUENCE oms.function_host_audit_id_seq TO onto_tenant_rls;
  END IF;
END $$;
