-- Which service accounts the functions of an ontology may read as. An administrator grants the account to the ontology,
-- so that whoever can publish the ontology cannot borrow the rights of any account by naming it.

CREATE TABLE IF NOT EXISTS iam.service_principal_grant (
  id           TEXT        PRIMARY KEY,
  org_id       TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  ontology     TEXT        NOT NULL,
  principal_id TEXT        NOT NULL REFERENCES iam."user"(id) ON DELETE CASCADE,
  description  TEXT        NOT NULL DEFAULT '',
  granted_by   TEXT        NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, principal_id)
);

ALTER TABLE iam.service_principal_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.service_principal_grant FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON iam.service_principal_grant;
CREATE POLICY tenant_isolation ON iam.service_principal_grant
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- Both grants can be put up for approval by a second administrator. CIPHER_LICENSE was missing here, so requests for
-- cipher licenses could not be stored.
ALTER TABLE iam.security_change_request DROP CONSTRAINT IF EXISTS security_change_request_change_kind_check;
ALTER TABLE iam.security_change_request ADD CONSTRAINT security_change_request_change_kind_check CHECK (change_kind IN (
  'MARKING_POLICY', 'RESTRICTED_VIEW', 'EGRESS_POLICY', 'SCIM_TOKEN', 'AUDIT_RETENTION', 'ROLE_BINDING',
  'CIPHER_LICENSE', 'SERVICE_PRINCIPAL_GRANT'
));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.service_principal_grant TO onto_tenant_rls;
  END IF;
END $$;
