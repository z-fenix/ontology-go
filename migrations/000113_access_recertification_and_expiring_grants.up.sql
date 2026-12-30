-- 000113: Expiring grants, periodic access recertification campaigns,
-- and WeCom / signed generic Webhook notification channels.

-- 1. Optional expires_at & partial expiry indexes on IAM membership, role, marking, and cipher grants.
ALTER TABLE iam.user_group
  ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS ix_iam_user_group_expires
  ON iam.user_group (expires_at) WHERE expires_at IS NOT NULL;

ALTER TABLE iam.role_assignment
  ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS ix_iam_role_assignment_expires
  ON iam.role_assignment (expires_at) WHERE expires_at IS NOT NULL;

ALTER TABLE iam.principal_marking
  ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS ix_iam_principal_marking_expires
  ON iam.principal_marking (expires_at) WHERE expires_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_iam_cipher_license_expires
  ON iam.cipher_license (expires_at) WHERE expires_at IS NOT NULL;

-- 2. Periodic Access Recertification Campaigns & Review Items (strict PG 19 FORCE RLS).
CREATE TABLE IF NOT EXISTS iam.access_review_campaign (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  name              TEXT        NOT NULL,
  description       TEXT        NOT NULL DEFAULT '',
  scope_kind        TEXT        NOT NULL CHECK (scope_kind IN ('MARKING', 'ROLE', 'GROUP', 'CIPHER_LICENSE', 'ALL_HIGH_SENSITIVITY')),
  scope_target      TEXT        NOT NULL DEFAULT '',
  status            TEXT        NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN', 'SEALED', 'CANCELLED')),
  due_at            TIMESTAMPTZ,
  created_by        TEXT        NOT NULL,
  sealed_by         TEXT        NOT NULL DEFAULT '',
  sealed_at         TIMESTAMPTZ,
  prev_receipt_hash TEXT        NOT NULL DEFAULT '',
  receipt_hash      TEXT        NOT NULL DEFAULT '',
  hash_algorithm    TEXT        NOT NULL DEFAULT 'SHA-256',
  revoked_count     INT         NOT NULL DEFAULT 0,
  kept_count        INT         NOT NULL DEFAULT 0,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_access_review_campaign_org_status
  ON iam.access_review_campaign (org_id, status, created_at DESC);

ALTER TABLE iam.access_review_campaign ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.access_review_campaign FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON iam.access_review_campaign;
DROP POLICY IF EXISTS tenant_isolation ON iam.access_review_campaign;
CREATE POLICY tenant_isolation ON iam.access_review_campaign
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

CREATE TABLE IF NOT EXISTS iam.access_review_item (
  id              TEXT        PRIMARY KEY,
  org_id          TEXT        NOT NULL DEFAULT 'default' REFERENCES iam.organization(id) ON DELETE CASCADE,
  campaign_id     TEXT        NOT NULL REFERENCES iam.access_review_campaign(id) ON DELETE CASCADE,
  grant_kind      TEXT        NOT NULL CHECK (grant_kind IN ('GROUP_MEMBER', 'ROLE_ASSIGNMENT', 'PRINCIPAL_MARKING', 'CIPHER_LICENSE')),
  target_id       TEXT        NOT NULL,
  target_label    TEXT        NOT NULL DEFAULT '',
  ontology        TEXT        NOT NULL DEFAULT '',
  subject_type    TEXT        NOT NULL,
  subject_id      TEXT        NOT NULL,
  expires_at      TIMESTAMPTZ,
  decision        TEXT        NOT NULL DEFAULT 'PENDING' CHECK (decision IN ('PENDING', 'KEEP', 'REVOKE')),
  decided_by      TEXT        NOT NULL DEFAULT '',
  decided_at      TIMESTAMPTZ,
  note            TEXT        NOT NULL DEFAULT '',
  revoked_applied BOOLEAN     NOT NULL DEFAULT false,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_access_review_item_campaign
  ON iam.access_review_item (org_id, campaign_id, decision);

ALTER TABLE iam.access_review_item ENABLE ROW LEVEL SECURITY;
ALTER TABLE iam.access_review_item FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON iam.access_review_item;
DROP POLICY IF EXISTS tenant_isolation ON iam.access_review_item;
CREATE POLICY tenant_isolation ON iam.access_review_item
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON iam.access_review_campaign, iam.access_review_item TO onto_tenant_rls;
  END IF;
END $$;

-- 3. Extend Notification Center external channels to support WeCom (WECOM) and signed generic Webhook (WEBHOOK).
ALTER TABLE notify.channel DROP CONSTRAINT IF EXISTS channel_kind_check;
ALTER TABLE notify.channel ADD CONSTRAINT channel_kind_check
  CHECK (kind = ANY (ARRAY['EMAIL_SMTP'::text, 'FEISHU'::text, 'DINGTALK'::text, 'WECOM'::text, 'WEBHOOK'::text]));

ALTER TABLE notify.delivery DROP CONSTRAINT IF EXISTS delivery_channel_kind_check;
ALTER TABLE notify.delivery ADD CONSTRAINT delivery_channel_kind_check
  CHECK (channel_kind = ANY (ARRAY['EMAIL_SMTP'::text, 'FEISHU'::text, 'DINGTALK'::text, 'WECOM'::text, 'WEBHOOK'::text]));

ALTER TABLE notify.user_preference
  ADD COLUMN IF NOT EXISTS wecom_enabled BOOLEAN NOT NULL DEFAULT true,
  ADD COLUMN IF NOT EXISTS webhook_enabled BOOLEAN NOT NULL DEFAULT true;
