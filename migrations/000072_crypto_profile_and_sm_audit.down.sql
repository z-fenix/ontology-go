ALTER TABLE iam.organization_lifecycle_receipt DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE iam.erasure_receipt                DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE iam.audit_archive_receipt          DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE audit.read_log                     DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE iam.checkpoint_event               DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE oms.secret_audit                   DROP COLUMN IF EXISTS hash_alg;
ALTER TABLE iam.audit_log                      DROP COLUMN IF EXISTS hash_alg;
