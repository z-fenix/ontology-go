-- Enterprise Compliance Ops & SCIM 2.0 Directory Sync:
--   1. Extend iam.audit_retention_policy with automatic cold-archive scheduling fields (>=180d floor unchanged)
--   2. Create iam.audit_archive_receipt with strict tenant RLS and per-(org, table, day) idempotency
--   3. Extend iam.user with external_id and per-org unique index for SCIM 2.0 directory sync
--   4. Create iam.scim_token with SHA-256 token hashing and strict tenant RLS (plus single-hash bearer lookup)

-- 1. Automatic cold-archive scheduling settings on iam.audit_retention_policy.
ALTER TABLE iam.audit_retention_policy
  ADD COLUMN IF NOT EXISTS auto_archive_enabled BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN IF NOT EXISTS archive_cron         TEXT NOT NULL DEFAULT '30 2 * * *',
  ADD COLUMN IF NOT EXISTS prune_after_archive  BOOLEAN NOT NULL DEFAULT TRUE;

-- 2. Tamper-evident cold-archive receipt ledger (Parquet + Manifest in S3).
CREATE TABLE IF NOT EXISTS iam.audit_archive_receipt (
  id               TEXT PRIMARY KEY,
  org_id           TEXT NOT NULL DEFAULT 'default',
  table_name       TEXT NOT NULL CHECK (table_name IN ('iam.audit_log', 'oms.secret_audit', 'iam.checkpoint_event', 'audit.read_log')),
  archive_date     DATE NOT NULL,
  row_count        BIGINT NOT NULL DEFAULT 0,
  byte_size        BIGINT NOT NULL DEFAULT 0,
  parquet_key      TEXT NOT NULL DEFAULT '',
  manifest_key     TEXT NOT NULL DEFAULT '',
  parquet_sha256   TEXT NOT NULL DEFAULT '',
  manifest_sha256  TEXT NOT NULL DEFAULT '',
  first_entry_hash TEXT NOT NULL DEFAULT '',
  last_entry_hash  TEXT NOT NULL DEFAULT '',
  chain_verified   BOOLEAN NOT NULL DEFAULT FALSE,
  pruned_rows      BIGINT NOT NULL DEFAULT 0,
  status           TEXT NOT NULL CHECK (status IN ('ARCHIVED', 'PRUNED', 'FAILED')),
  error_message    TEXT NOT NULL DEFAULT '',
  triggered_by     TEXT NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  verified_at      TIMESTAMPTZ,
  pruned_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_iam_audit_archive_receipt_org_time
  ON iam.audit_archive_receipt (org_id, created_at DESC, id DESC);

CREATE UNIQUE INDEX IF NOT EXISTS ux_iam_audit_archive_receipt_day
  ON iam.audit_archive_receipt (org_id, table_name, archive_date)
  WHERE status IN ('ARCHIVED', 'PRUNED');

-- 3. External directory identifier on iam.user for SCIM 2.0 (RFC 7643).
ALTER TABLE iam."user"
  ADD COLUMN IF NOT EXISTS external_id TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX IF NOT EXISTS ux_iam_user_org_external_id
  ON iam."user" (org_id, external_id)
  WHERE external_id <> '';

-- 4. Tenant-scoped SCIM 2.0 bearer tokens (SHA-256 hash only; plaintext shown once at creation).
CREATE TABLE IF NOT EXISTS iam.scim_token (
  id           TEXT PRIMARY KEY,
  org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  name         TEXT NOT NULL,
  token_prefix TEXT NOT NULL,
  token_hash   TEXT NOT NULL UNIQUE,
  description  TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'REVOKED')),
  expires_at   TIMESTAMPTZ,
  last_used_at TIMESTAMPTZ,
  created_by   TEXT NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  revoked_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_iam_scim_token_org_status
  ON iam.scim_token (org_id, status, created_at DESC);

-- 5. Enable & force PostgreSQL Row-Level Security on new tenant-scoped tables.
ALTER TABLE iam.audit_archive_receipt ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.audit_archive_receipt FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.audit_archive_receipt;
CREATE POLICY tenant_isolation ON iam.audit_archive_receipt
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

ALTER TABLE iam.scim_token ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.scim_token FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.scim_token;
CREATE POLICY tenant_isolation ON iam.scim_token
  USING (
    org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default')
    OR (
      NULLIF(current_setting('app.scim_token_lookup_hash', true), '') IS NOT NULL
      AND token_hash = current_setting('app.scim_token_lookup_hash', true)
    )
  )
  WITH CHECK (
    org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default')
  );

-- 6. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.audit_archive_receipt, iam.scim_token TO onto_tenant_rls;
  END IF;
END $$;
