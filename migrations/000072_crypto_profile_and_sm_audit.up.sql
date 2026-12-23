-- Dual-Mode Cryptographic Profile & Chinese Commercial Crypto (SM2/SM3/SM4) Audit Ledger Support.
-- Adds an append-only hash_alg column (default 'SHA256' for existing historical rows; 'SM3' when
-- ONTO_CRYPTO_PROFILE=gm is active) to every immutable audit ledger and compliance receipt table so
-- mixed-algorithm chains remain continuously verifiable across zero-downtime migrations.

ALTER TABLE iam.audit_log
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));

ALTER TABLE oms.secret_audit
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));

ALTER TABLE iam.checkpoint_event
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));

ALTER TABLE audit.read_log
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));

ALTER TABLE iam.audit_archive_receipt
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));

ALTER TABLE iam.erasure_receipt
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));

ALTER TABLE iam.organization_lifecycle_receipt
  ADD COLUMN IF NOT EXISTS hash_alg TEXT NOT NULL DEFAULT 'SHA256'
  CHECK (hash_alg IN ('SHA256', 'SM3'));
