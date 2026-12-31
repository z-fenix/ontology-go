-- Revert 000118: purpose-based access control, Break-Glass emergency access, and audit stamping.

DROP INDEX IF EXISTS edits.ix_action_run_org_emergency;
DROP INDEX IF EXISTS edits.ix_action_run_org_purpose;
ALTER TABLE edits.action_run
  DROP COLUMN IF EXISTS emergency_session_id,
  DROP COLUMN IF EXISTS purpose_id;

DROP INDEX IF EXISTS audit.ix_read_log_org_emergency;
DROP INDEX IF EXISTS audit.ix_read_log_org_purpose;
ALTER TABLE audit.read_log
  DROP COLUMN IF EXISTS emergency_session_id,
  DROP COLUMN IF EXISTS purpose_id;

ALTER TABLE iam.access_review_item NO FORCE ROW LEVEL SECURITY;
DELETE FROM iam.access_review_item WHERE grant_kind = 'PURPOSE_GRANT';
ALTER TABLE iam.access_review_item FORCE ROW LEVEL SECURITY;

ALTER TABLE iam.access_review_campaign NO FORCE ROW LEVEL SECURITY;
DELETE FROM iam.access_review_campaign WHERE scope_kind = 'PURPOSE_GRANT';
ALTER TABLE iam.access_review_campaign FORCE ROW LEVEL SECURITY;

ALTER TABLE iam.access_review_item DROP CONSTRAINT IF EXISTS access_review_item_grant_kind_check;
ALTER TABLE iam.access_review_item
  ADD CONSTRAINT access_review_item_grant_kind_check
  CHECK (grant_kind IN ('GROUP_MEMBER', 'ROLE_ASSIGNMENT', 'PRINCIPAL_MARKING', 'CIPHER_LICENSE'));

ALTER TABLE iam.access_review_campaign DROP CONSTRAINT IF EXISTS access_review_campaign_scope_kind_check;
ALTER TABLE iam.access_review_campaign
  ADD CONSTRAINT access_review_campaign_scope_kind_check
  CHECK (scope_kind IN ('MARKING', 'ROLE', 'GROUP', 'CIPHER_LICENSE', 'ALL_HIGH_SENSITIVITY'));

DROP TABLE IF EXISTS iam.emergency_access_session;
DROP TABLE IF EXISTS iam.purpose_grant;
DROP TABLE IF EXISTS iam.access_purpose;
