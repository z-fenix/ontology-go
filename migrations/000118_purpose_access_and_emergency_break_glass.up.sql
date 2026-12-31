-- 000118: Purpose-Based Access Control (PBAC) catalog & grants, Break-Glass emergency access sessions,
-- PURPOSE_GRANT access recertification support, and purpose/emergency stamping on read & action audit ledgers.

-- 1. PBAC Access Purpose Catalog (strict PG 19 FORCE RLS).
CREATE TABLE IF NOT EXISTS iam.access_purpose (
  org_id             TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  code               TEXT        NOT NULL,
  display_name       TEXT        NOT NULL,
  description        TEXT        NOT NULL DEFAULT '',
  allowed_ontologies TEXT[]      NOT NULL DEFAULT '{}'::text[],
  allowed_markings   TEXT[]      NOT NULL DEFAULT '{}'::text[],
  status             TEXT        NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'DISABLED')),
  created_by         TEXT        NOT NULL DEFAULT '',
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, code)
);

ALTER TABLE iam.access_purpose ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.access_purpose FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON iam.access_purpose;
DROP POLICY IF EXISTS tenant_isolation ON iam.access_purpose;
CREATE POLICY tenant_isolation ON iam.access_purpose
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 2. PBAC Purpose Grants (strict PG 19 FORCE RLS, time-bounded & recertifiable).
CREATE TABLE IF NOT EXISTS iam.purpose_grant (
  id           TEXT        PRIMARY KEY,
  org_id       TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  purpose_code TEXT        NOT NULL,
  subject_type TEXT        NOT NULL CHECK (subject_type IN ('user', 'group')),
  subject_id   TEXT        NOT NULL,
  expires_at   TIMESTAMPTZ,
  approval_ref TEXT        NOT NULL DEFAULT '',
  granted_by   TEXT        NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, purpose_code) REFERENCES iam.access_purpose(org_id, code) ON DELETE CASCADE,
  UNIQUE (org_id, purpose_code, subject_type, subject_id)
);

CREATE INDEX IF NOT EXISTS ix_iam_purpose_grant_subject
  ON iam.purpose_grant (org_id, subject_type, subject_id);

CREATE INDEX IF NOT EXISTS ix_iam_purpose_grant_expires
  ON iam.purpose_grant (expires_at) WHERE expires_at IS NOT NULL;

ALTER TABLE iam.purpose_grant ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.purpose_grant FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON iam.purpose_grant;
DROP POLICY IF EXISTS tenant_isolation ON iam.purpose_grant;
CREATE POLICY tenant_isolation ON iam.purpose_grant
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 3. Break-Glass Emergency Access Sessions (strict PG 19 FORCE RLS, hard 15..120m cap, mandatory post-incident review).
CREATE TABLE IF NOT EXISTS iam.emergency_access_session (
  id                 TEXT        PRIMARY KEY,
  org_id             TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  responder_id       TEXT        NOT NULL,
  responder_username TEXT        NOT NULL,
  incident_ticket    TEXT        NOT NULL,
  justification      TEXT        NOT NULL,
  granted_markings   TEXT[]      NOT NULL DEFAULT '{}'::text[],
  granted_roles      TEXT[]      NOT NULL DEFAULT '{}'::text[],
  granted_purposes   TEXT[]      NOT NULL DEFAULT '{}'::text[],
  duration_minutes   INT         NOT NULL CHECK (duration_minutes BETWEEN 15 AND 120),
  expires_at         TIMESTAMPTZ NOT NULL,
  status             TEXT        NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'EXPIRED', 'REVOKED', 'REVIEWED')),
  revoked_by         TEXT        NOT NULL DEFAULT '',
  revoked_reason     TEXT        NOT NULL DEFAULT '',
  revoked_at         TIMESTAMPTZ,
  reviewer_id        TEXT        NOT NULL DEFAULT '',
  reviewer_username  TEXT        NOT NULL DEFAULT '',
  review_note        TEXT        NOT NULL DEFAULT '',
  reviewed_at        TIMESTAMPTZ,
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_emergency_access_org_status
  ON iam.emergency_access_session (org_id, status, expires_at);

CREATE INDEX IF NOT EXISTS ix_iam_emergency_access_responder
  ON iam.emergency_access_session (org_id, responder_username, status);

ALTER TABLE iam.emergency_access_session ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.emergency_access_session FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON iam.emergency_access_session;
DROP POLICY IF EXISTS tenant_isolation ON iam.emergency_access_session;
CREATE POLICY tenant_isolation ON iam.emergency_access_session
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.access_purpose, iam.purpose_grant, iam.emergency_access_session TO onto_tenant_rls;
  END IF;
END $$;

-- 4. Widen Access Recertification CHECK constraints to include PURPOSE_GRANT.
DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class r ON r.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = r.relnamespace
    WHERE n.nspname = 'iam' AND r.relname = 'access_review_campaign' AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%scope_kind%'
  LOOP
    EXECUTE format('ALTER TABLE iam.access_review_campaign DROP CONSTRAINT %I', con_name);
  END LOOP;
END $$;

ALTER TABLE iam.access_review_campaign
  ADD CONSTRAINT access_review_campaign_scope_kind_check
  CHECK (scope_kind IN ('MARKING', 'ROLE', 'GROUP', 'CIPHER_LICENSE', 'PURPOSE_GRANT', 'ALL_HIGH_SENSITIVITY'));

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class r ON r.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = r.relnamespace
    WHERE n.nspname = 'iam' AND r.relname = 'access_review_item' AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%grant_kind%'
  LOOP
    EXECUTE format('ALTER TABLE iam.access_review_item DROP CONSTRAINT %I', con_name);
  END LOOP;
END $$;

ALTER TABLE iam.access_review_item
  ADD CONSTRAINT access_review_item_grant_kind_check
  CHECK (grant_kind IN ('GROUP_MEMBER', 'ROLE_ASSIGNMENT', 'PRINCIPAL_MARKING', 'CIPHER_LICENSE', 'PURPOSE_GRANT'));

-- 5. Stamp compliance purpose & emergency Break-Glass session IDs on read and action audit ledgers.
ALTER TABLE audit.read_log
  ADD COLUMN IF NOT EXISTS purpose_id TEXT,
  ADD COLUMN IF NOT EXISTS emergency_session_id TEXT;

CREATE INDEX IF NOT EXISTS ix_read_log_org_purpose
  ON audit.read_log (org_id, purpose_id) WHERE purpose_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_read_log_org_emergency
  ON audit.read_log (org_id, emergency_session_id) WHERE emergency_session_id IS NOT NULL;

ALTER TABLE edits.action_run
  ADD COLUMN IF NOT EXISTS purpose_id TEXT,
  ADD COLUMN IF NOT EXISTS emergency_session_id TEXT;

CREATE INDEX IF NOT EXISTS ix_action_run_org_purpose
  ON edits.action_run (org_id, purpose_id) WHERE purpose_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_action_run_org_emergency
  ON edits.action_run (org_id, emergency_session_id) WHERE emergency_session_id IS NOT NULL;
