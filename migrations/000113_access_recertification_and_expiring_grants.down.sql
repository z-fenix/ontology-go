-- Rollback 000113: Remove WeCom/Webhook channel constraints, access recertification tables, and expiring grant columns.

ALTER TABLE notify.user_preference
  DROP COLUMN IF EXISTS webhook_enabled,
  DROP COLUMN IF EXISTS wecom_enabled;

DELETE FROM notify.delivery WHERE channel_kind IN ('WECOM', 'WEBHOOK');
DELETE FROM notify.channel WHERE kind IN ('WECOM', 'WEBHOOK');

ALTER TABLE notify.delivery DROP CONSTRAINT IF EXISTS delivery_channel_kind_check;
ALTER TABLE notify.delivery ADD CONSTRAINT delivery_channel_kind_check
  CHECK (channel_kind = ANY (ARRAY['EMAIL_SMTP'::text, 'FEISHU'::text, 'DINGTALK'::text]));

ALTER TABLE notify.channel DROP CONSTRAINT IF EXISTS channel_kind_check;
ALTER TABLE notify.channel ADD CONSTRAINT channel_kind_check
  CHECK (kind = ANY (ARRAY['EMAIL_SMTP'::text, 'FEISHU'::text, 'DINGTALK'::text]));

DROP TABLE IF EXISTS iam.access_review_item;
DROP TABLE IF EXISTS iam.access_review_campaign;

DROP INDEX IF EXISTS iam.ix_iam_cipher_license_expires;
DROP INDEX IF EXISTS iam.ix_iam_principal_marking_expires;
DROP INDEX IF EXISTS iam.ix_iam_role_assignment_expires;
DROP INDEX IF EXISTS iam.ix_iam_user_group_expires;

ALTER TABLE iam.principal_marking DROP COLUMN IF EXISTS expires_at;
ALTER TABLE iam.role_assignment DROP COLUMN IF EXISTS expires_at;
ALTER TABLE iam.user_group DROP COLUMN IF EXISTS expires_at;
