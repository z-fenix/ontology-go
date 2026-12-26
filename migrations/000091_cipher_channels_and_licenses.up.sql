-- Palantir Cipher column-level encryption/decryption licenses with strict PostgreSQL 19 RLS
-- and onto_tenant_rls role grants.

CREATE SCHEMA IF NOT EXISTS iam;

CREATE TABLE IF NOT EXISTS iam.cipher_license (
  id             TEXT        PRIMARY KEY,
  org_id         TEXT        NOT NULL DEFAULT 'default',
  ontology       TEXT        NOT NULL,
  channel        TEXT        NOT NULL,
  principal_kind TEXT        NOT NULL CHECK (principal_kind IN ('USER', 'GROUP')),
  principal_id   TEXT        NOT NULL,
  permissions    TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  description    TEXT        NOT NULL DEFAULT '',
  expires_at     TIMESTAMPTZ,
  granted_by     TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, channel, principal_kind, principal_id)
);

CREATE INDEX IF NOT EXISTS ix_iam_cipher_license_lookup
  ON iam.cipher_license (org_id, ontology, channel);

ALTER TABLE iam.cipher_license ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.cipher_license FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.cipher_license;
CREATE POLICY tenant_isolation ON iam.cipher_license
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.cipher_license TO onto_tenant_rls;
  END IF;
END $$;
