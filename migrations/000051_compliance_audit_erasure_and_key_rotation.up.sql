-- Level-3 MLPS compliance baseline:
--   1. Read-access audit ledger (audit.read_log) with SHA-256 hash chain
--   2. Audit retention policy (>= 180 days hard floor) & DB-level immutability triggers across 5 compliance ledgers
--   3. Physical data erasure receipts (iam.erasure_receipt) & anti-resync tombstones (edits.erased_object)
--   4. Hash-chain columns on iam.audit_log & oms.secret_audit, ERASED user status, DATA_ERASURE checkpoint policy

CREATE SCHEMA IF NOT EXISTS audit;

-- 1. Tenant-isolated read-access audit ledger.
CREATE TABLE IF NOT EXISTS audit.read_log (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL DEFAULT '',
  channel         TEXT NOT NULL DEFAULT 'rest',
  operation       TEXT NOT NULL,
  actor           TEXT NOT NULL DEFAULT '',
  actor_roles     TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  ip_addr         TEXT NOT NULL DEFAULT '',
  object_type     TEXT NOT NULL DEFAULT '',
  object_pk       TEXT NOT NULL DEFAULT '',
  sensitivity     TEXT NOT NULL DEFAULT '',
  markings        TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  query_hash      TEXT NOT NULL DEFAULT '',
  returned_count  INT NOT NULL DEFAULT 0,
  sample_pks      TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  redacted_fields TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  outcome         TEXT NOT NULL DEFAULT 'ALLOWED' CHECK (outcome IN ('ALLOWED', 'DENIED')),
  metadata        JSONB NOT NULL DEFAULT '{}'::jsonb,
  prev_hash       TEXT NOT NULL DEFAULT '',
  entry_hash      TEXT NOT NULL DEFAULT '',
  recorded_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_audit_read_log_org_time
  ON audit.read_log (org_id, recorded_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS ix_audit_read_log_org_actor
  ON audit.read_log (org_id, actor, recorded_at DESC);
CREATE INDEX IF NOT EXISTS ix_audit_read_log_org_obj
  ON audit.read_log (org_id, object_type, object_pk, recorded_at DESC);

-- 2. Per-organization audit retention policy (hard DB minimum of 180 days / 6 months).
CREATE TABLE IF NOT EXISTS iam.audit_retention_policy (
  org_id            TEXT PRIMARY KEY,
  retention_days    INT NOT NULL DEFAULT 180 CHECK (retention_days >= 180),
  archive_s3_prefix TEXT NOT NULL DEFAULT '',
  read_audit_mode   TEXT NOT NULL DEFAULT 'sensitive' CHECK (read_audit_mode IN ('sensitive', 'all_sync')),
  updated_by        TEXT NOT NULL DEFAULT '',
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO iam.audit_retention_policy (org_id, retention_days, read_audit_mode, updated_by)
VALUES ('default', 180, 'sensitive', 'system')
ON CONFLICT (org_id) DO NOTHING;

-- 3. Immutable physical erasure receipts.
CREATE TABLE IF NOT EXISTS iam.erasure_receipt (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  target_kind     TEXT NOT NULL CHECK (target_kind IN ('OBJECT', 'USER')),
  ontology        TEXT NOT NULL DEFAULT '',
  object_type     TEXT NOT NULL DEFAULT '',
  target_id       TEXT NOT NULL,
  actor           TEXT NOT NULL DEFAULT '',
  justification   TEXT NOT NULL,
  suppress_resync BOOLEAN NOT NULL DEFAULT true,
  summary         JSONB NOT NULL DEFAULT '{}'::jsonb,
  receipt_sha256  TEXT NOT NULL,
  recorded_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_erasure_receipt_org_time
  ON iam.erasure_receipt (org_id, recorded_at DESC);

-- 4. Anti-resync tombstones preventing Indexer from re-importing physically erased objects.
CREATE TABLE IF NOT EXISTS edits.erased_object (
  org_id      TEXT NOT NULL DEFAULT 'default',
  ontology    TEXT NOT NULL,
  object_type TEXT NOT NULL,
  pk          TEXT NOT NULL,
  receipt_id  TEXT NOT NULL DEFAULT '',
  erased_by   TEXT NOT NULL DEFAULT '',
  erased_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, object_type, pk)
);

CREATE INDEX IF NOT EXISTS ix_edits_erased_object_lookup
  ON edits.erased_object (org_id, ontology, object_type);

-- 5. Hash-chain columns on iam.audit_log and oms.secret_audit.
ALTER TABLE iam.audit_log
  ADD COLUMN IF NOT EXISTS prev_hash TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS entry_hash TEXT NOT NULL DEFAULT '';

ALTER TABLE oms.secret_audit
  ADD COLUMN IF NOT EXISTS prev_hash TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS entry_hash TEXT NOT NULL DEFAULT '';

-- 6. Expand CHECK constraints for ERASED user status, DATA_ERASURE checkpoints, and KEK rotation audit.
DO $$
DECLARE
  cname TEXT;
BEGIN
  SELECT conname INTO cname FROM pg_constraint
   WHERE conrelid = 'iam.user'::regclass AND contype = 'c'
     AND pg_get_constraintdef(oid) LIKE '%status%' AND pg_get_constraintdef(oid) LIKE '%LOCKED%'
   LIMIT 1;
  IF cname IS NOT NULL THEN
    EXECUTE format('ALTER TABLE iam.user DROP CONSTRAINT %I', cname);
  END IF;
  ALTER TABLE iam.user ADD CONSTRAINT iam_user_status_check
    CHECK (status IN ('ACTIVE', 'DISABLED', 'LOCKED', 'ERASED'));

  SELECT conname INTO cname FROM pg_constraint
   WHERE conrelid = 'iam.checkpoint_policy'::regclass AND contype = 'c'
     AND pg_get_constraintdef(oid) LIKE '%scope_kind%'
   LIMIT 1;
  IF cname IS NOT NULL THEN
    EXECUTE format('ALTER TABLE iam.checkpoint_policy DROP CONSTRAINT %I', cname);
  END IF;
  ALTER TABLE iam.checkpoint_policy ADD CONSTRAINT iam_checkpoint_policy_scope_kind_check
    CHECK (scope_kind IN ('COMPLIANCE_EXPORT', 'ACTION_HIGH_RISK', 'SENSITIVE_READ', 'JIT_ELEVATION', 'SECRET_ACCESS', 'DATA_ERASURE'));

  SELECT conname INTO cname FROM pg_constraint
   WHERE conrelid = 'oms.secret_audit'::regclass AND contype = 'c'
     AND pg_get_constraintdef(oid) LIKE '%action%'
   LIMIT 1;
  IF cname IS NOT NULL THEN
    EXECUTE format('ALTER TABLE oms.secret_audit DROP CONSTRAINT %I', cname);
  END IF;
  ALTER TABLE oms.secret_audit ADD CONSTRAINT oms_secret_audit_action_check
    CHECK (action IN ('SET', 'ROTATE', 'ROTATE_KEK', 'DELETE', 'RESOLVE', 'DENIED', 'PURGE_ANCHOR'));
END $$;

INSERT INTO iam.checkpoint_policy (id, org_id, api_name, display_name, scope_kind, target_pattern, min_clearance, require_justification, min_length, enabled, updated_by)
VALUES ('ckp_default_data_erasure', 'default', 'data_erasure_gate', '物理数据擦除强制事由审计', 'DATA_ERASURE', '*', '', true, 12, true, 'system')
ON CONFLICT (org_id, api_name) DO NOTHING;

-- 7. Database-level immutability & >= 180-day retention enforcement trigger.
CREATE OR REPLACE FUNCTION audit.enforce_audit_immutability()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
  ts_col   TEXT := COALESCE(TG_ARGV[0], 'recorded_at');
  row_ts   TIMESTAMPTZ;
  row_org  TEXT;
  min_days INT := 180;
BEGIN
  IF TG_OP = 'UPDATE' THEN
    RAISE EXCEPTION 'AUDIT_LOG_IMMUTABLE: updates to compliance ledger %.% are prohibited',
      TG_TABLE_SCHEMA, TG_TABLE_NAME USING ERRCODE = '55000';
  END IF;

  IF TG_OP = 'DELETE' THEN
    IF COALESCE(current_setting('app.audit_purge_authorized', true), '') <> 'true' THEN
      RAISE EXCEPTION 'AUDIT_LOG_IMMUTABLE: direct deletion from compliance ledger %.% is prohibited',
        TG_TABLE_SCHEMA, TG_TABLE_NAME USING ERRCODE = '55000';
    END IF;

    row_org := COALESCE(NULLIF(to_jsonb(OLD)->>'org_id', ''), 'default');
    SELECT GREATEST(COALESCE(retention_days, 180), 180)
      INTO min_days
      FROM iam.audit_retention_policy
     WHERE org_id = row_org;
    IF min_days IS NULL OR min_days < 180 THEN
      min_days := 180;
    END IF;

    row_ts := (to_jsonb(OLD)->>ts_col)::timestamptz;
    IF row_ts IS NULL OR row_ts >= now() - make_interval(days => min_days) THEN
      RAISE EXCEPTION 'AUDIT_RETENTION_LOCKED: cannot purge record from %.% newer than % days (timestamp: %)',
        TG_TABLE_SCHEMA, TG_TABLE_NAME, min_days, row_ts USING ERRCODE = '55000';
    END IF;
    RETURN OLD;
  END IF;

  RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_iam_audit_log_immutable ON iam.audit_log;
CREATE TRIGGER trg_iam_audit_log_immutable
  BEFORE UPDATE OR DELETE ON iam.audit_log
  FOR EACH ROW EXECUTE FUNCTION audit.enforce_audit_immutability('created_at');

DROP TRIGGER IF EXISTS trg_oms_secret_audit_immutable ON oms.secret_audit;
CREATE TRIGGER trg_oms_secret_audit_immutable
  BEFORE UPDATE OR DELETE ON oms.secret_audit
  FOR EACH ROW EXECUTE FUNCTION audit.enforce_audit_immutability('recorded_at');

DROP TRIGGER IF EXISTS trg_iam_checkpoint_event_immutable ON iam.checkpoint_event;
CREATE TRIGGER trg_iam_checkpoint_event_immutable
  BEFORE UPDATE OR DELETE ON iam.checkpoint_event
  FOR EACH ROW EXECUTE FUNCTION audit.enforce_audit_immutability('recorded_at');

DROP TRIGGER IF EXISTS trg_audit_read_log_immutable ON audit.read_log;
CREATE TRIGGER trg_audit_read_log_immutable
  BEFORE UPDATE OR DELETE ON audit.read_log
  FOR EACH ROW EXECUTE FUNCTION audit.enforce_audit_immutability('recorded_at');

DROP TRIGGER IF EXISTS trg_iam_erasure_receipt_immutable ON iam.erasure_receipt;
CREATE TRIGGER trg_iam_erasure_receipt_immutable
  BEFORE UPDATE OR DELETE ON iam.erasure_receipt
  FOR EACH ROW EXECUTE FUNCTION audit.enforce_audit_immutability('recorded_at');

-- 8. Enable & force PostgreSQL Row-Level Security on all new tenant-scoped tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'audit.read_log',
    'iam.audit_retention_policy',
    'iam.erasure_receipt',
    'edits.erased_object'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- 9. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA audit, iam, edits, oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA audit, iam, edits, oms TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA audit, iam, edits, oms TO onto_tenant_rls;
  END IF;
END $$;
