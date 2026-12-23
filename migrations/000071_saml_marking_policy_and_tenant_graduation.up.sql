-- Enterprise SAML 2.0 SP, Organization-Scoped IdP Discovery, Tenant Quotas,
-- and Organization Lifecycle Graduation (onboard / suspend / resume / offboard).

-- 1. Extend iam.organization status & lifecycle metadata for full tenant lifecycle.
ALTER TABLE iam.organization
  DROP CONSTRAINT IF EXISTS organization_status_check;

ALTER TABLE iam.organization
  ADD CONSTRAINT organization_status_check
  CHECK (status IN ('ACTIVE', 'SUSPENDED', 'DISABLED', 'OFFBOARDED'));

ALTER TABLE iam.organization
  ADD COLUMN IF NOT EXISTS suspended_at     TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS suspended_reason TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS offboarded_at    TIMESTAMPTZ;

-- 2. Extend iam.identity_provider to support SAML 2.0 and email-domain discovery.
ALTER TABLE iam.identity_provider
  DROP CONSTRAINT IF EXISTS identity_provider_provider_type_check;

ALTER TABLE iam.identity_provider
  ADD CONSTRAINT identity_provider_provider_type_check
  CHECK (provider_type IN ('OIDC', 'SAML', 'GITHUB', 'WECOM', 'DINGTALK', 'FEISHU', 'LDAP'));

ALTER TABLE iam.identity_provider
  ADD COLUMN IF NOT EXISTS allowed_email_domains TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[];

CREATE INDEX IF NOT EXISTS ix_iam_identity_provider_domains
  ON iam.identity_provider USING GIN (allowed_email_domains);

-- 3. SAML 2.0 consumed AssertionID anti-replay table (strict tenant RLS).
CREATE TABLE IF NOT EXISTS iam.saml_consumed_assertion (
  provider_id TEXT NOT NULL REFERENCES iam.identity_provider(id) ON DELETE CASCADE,
  assertion_id TEXT NOT NULL,
  org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  subject      TEXT NOT NULL DEFAULT '',
  expires_at   TIMESTAMPTZ NOT NULL,
  consumed_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (provider_id, assertion_id)
);

CREATE INDEX IF NOT EXISTS ix_iam_saml_consumed_assertion_exp
  ON iam.saml_consumed_assertion (org_id, expires_at);

-- 4. Multi-tenant hard quotas & warning thresholds per organization (strict tenant RLS).
CREATE TABLE IF NOT EXISTS iam.organization_quota (
  org_id                  TEXT PRIMARY KEY REFERENCES iam.organization(id) ON DELETE CASCADE,
  max_objects             BIGINT NOT NULL DEFAULT 1000000 CHECK (max_objects >= 0),
  max_storage_bytes       BIGINT NOT NULL DEFAULT 10737418240 CHECK (max_storage_bytes >= 0),
  max_api_qps             INTEGER NOT NULL DEFAULT 200 CHECK (max_api_qps >= 0),
  max_users               INTEGER NOT NULL DEFAULT 500 CHECK (max_users >= 0),
  max_daily_llm_cost_cny  DOUBLE PRECISION NOT NULL DEFAULT 500.0 CHECK (max_daily_llm_cost_cny >= 0),
  warn_threshold_pct      INTEGER NOT NULL DEFAULT 80 CHECK (warn_threshold_pct BETWEEN 1 AND 100),
  updated_by              TEXT NOT NULL DEFAULT '',
  created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Seed default quota for any existing organizations idempotently.
INSERT INTO iam.organization_quota (org_id, updated_by)
SELECT id, 'migration' FROM iam.organization
ON CONFLICT (org_id) DO NOTHING;

-- 5. Append-only organization lifecycle compliance receipt ledger (survives offboarding erasure).
CREATE TABLE IF NOT EXISTS iam.organization_lifecycle_receipt (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL,
  org_name        TEXT NOT NULL DEFAULT '',
  action          TEXT NOT NULL CHECK (action IN ('ONBOARD', 'SUSPEND', 'RESUME', 'OFFBOARD')),
  actor_id        TEXT NOT NULL DEFAULT '',
  justification   TEXT NOT NULL DEFAULT '',
  erased_summary  JSONB NOT NULL DEFAULT '{}'::jsonb,
  receipt_hash    TEXT NOT NULL,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_org_lifecycle_receipt_org_time
  ON iam.organization_lifecycle_receipt (org_id, created_at DESC, id DESC);

-- Prevent modification or deletion of immutable lifecycle receipts.
CREATE OR REPLACE FUNCTION iam.forbid_lifecycle_receipt_mutation()
RETURNS TRIGGER AS $$
BEGIN
  RAISE EXCEPTION 'iam.organization_lifecycle_receipt is append-only and cannot be modified or deleted';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_forbid_lifecycle_receipt_mutation ON iam.organization_lifecycle_receipt;
CREATE TRIGGER trg_forbid_lifecycle_receipt_mutation
  BEFORE UPDATE OR DELETE ON iam.organization_lifecycle_receipt
  FOR EACH ROW EXECUTE FUNCTION iam.forbid_lifecycle_receipt_mutation();

-- 6. Enable & force PostgreSQL Row-Level Security on all new tenant-scoped tables.
ALTER TABLE iam.saml_consumed_assertion ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.saml_consumed_assertion FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.saml_consumed_assertion;
CREATE POLICY tenant_isolation ON iam.saml_consumed_assertion
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

ALTER TABLE iam.organization_quota ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.organization_quota FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.organization_quota;
CREATE POLICY tenant_isolation ON iam.organization_quota
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

ALTER TABLE iam.organization_lifecycle_receipt ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.organization_lifecycle_receipt FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.organization_lifecycle_receipt;
CREATE POLICY tenant_isolation ON iam.organization_lifecycle_receipt
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

-- 7. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.saml_consumed_assertion, iam.organization_quota TO onto_tenant_rls;
    GRANT SELECT, INSERT ON iam.organization_lifecycle_receipt TO onto_tenant_rls;
  END IF;
END $$;
