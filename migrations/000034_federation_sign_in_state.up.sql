-- Sign-ins started at an external identity provider, so any IAM replica can finish them. A row is deleted by the
-- callback that uses it. The state itself is not stored, only its hash.
CREATE TABLE IF NOT EXISTS iam.federation_state (
    state_hash   TEXT PRIMARY KEY,
    provider_id  TEXT NOT NULL REFERENCES iam.identity_provider(id) ON DELETE CASCADE,
    return_to    TEXT NOT NULL DEFAULT '',
    link_user_id TEXT NOT NULL DEFAULT '',
    link_session TEXT NOT NULL DEFAULT '',
    expires_at   TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_federation_state_exp ON iam.federation_state (expires_at);
COMMENT ON COLUMN iam.federation_state.link_session IS
  'Hash of the browser session that links the external identity to link_user_id; only that session may finish it.';

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.federation_state TO onto_tenant_rls;
  END IF;
END $$;
