-- Advanced Data Health check kinds (volumeDrift, numericBounds/distribution, customPredicate),
-- BLOCK_DOWNSTREAM circuit-breaker state, single-use admin circuit overrides, SKIPPED_CIRCUIT_OPEN
-- orchestration status, and HEALTH_CIRCUIT_OVERRIDE Checkpoints policy scope.

-- 1. Extend ops.health_check_result with new check kinds, on_failure policy, and circuit_open state.
DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'ops.health_check_result'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%check_kind%'
  LOOP
    EXECUTE format('ALTER TABLE ops.health_check_result DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE ops.health_check_result
  ADD CONSTRAINT ops_health_check_result_check_kind_check
  CHECK (check_kind IN (
    'FRESHNESS',
    'COMPLETENESS',
    'REFERENTIAL_INTEGRITY',
    'UNIQUENESS',
    'VOLUME_DRIFT',
    'NUMERIC_BOUNDS',
    'DISTRIBUTION',
    'CUSTOM_PREDICATE'
  ));

ALTER TABLE ops.health_check_result
  ADD COLUMN IF NOT EXISTS on_failure   TEXT    NOT NULL DEFAULT 'ALERT_ONLY'
    CHECK (on_failure IN ('ALERT_ONLY', 'BLOCK_DOWNSTREAM')),
  ADD COLUMN IF NOT EXISTS circuit_open BOOLEAN NOT NULL DEFAULT false;

CREATE INDEX IF NOT EXISTS ix_ops_health_check_circuit_open
  ON ops.health_check_result (org_id, ontology, object_type, checked_at DESC)
  WHERE circuit_open = true;

-- 2. Single-use emergency circuit override ledger (PostgreSQL 19 strict RLS).
CREATE TABLE IF NOT EXISTS ops.health_circuit_override (
  id              TEXT        PRIMARY KEY,
  org_id          TEXT        NOT NULL DEFAULT 'default',
  ontology        TEXT        NOT NULL,
  object_type     TEXT        NOT NULL,
  check_name      TEXT        NOT NULL DEFAULT '',
  target_kind     TEXT        NOT NULL DEFAULT '' CHECK (target_kind IN ('', 'PIPELINE', 'MATERIALIZATION')),
  target_id       TEXT        NOT NULL DEFAULT '',
  justification   TEXT        NOT NULL,
  checkpoint_id   TEXT        NOT NULL DEFAULT '',
  overridden_by   TEXT        NOT NULL,
  consumed_at     TIMESTAMPTZ,
  consumed_by_run TEXT        NOT NULL DEFAULT '',
  expires_at      TIMESTAMPTZ NOT NULL,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_ops_health_circuit_override_active
  ON ops.health_circuit_override (org_id, ontology, object_type, consumed_at, expires_at DESC);

ALTER TABLE ops.health_circuit_override ENABLE ROW LEVEL SECURITY;
ALTER TABLE ops.health_circuit_override FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS tenant_isolation ON ops.health_circuit_override;
CREATE POLICY tenant_isolation ON ops.health_circuit_override
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA ops TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ops.health_circuit_override TO onto_tenant_rls;
  END IF;
END $$;

-- 3. Allow SKIPPED_CIRCUIT_OPEN in pipeline.orchestration_event status check.
DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'pipeline.orchestration_event'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%SKIPPED_COOLDOWN%'
  LOOP
    EXECUTE format('ALTER TABLE pipeline.orchestration_event DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE pipeline.orchestration_event
  ADD CONSTRAINT pipeline_orchestration_event_status_check
  CHECK (status IN (
    'PENDING',
    'DISPATCHED',
    'SKIPPED_COOLDOWN',
    'SKIPPED_MAX_DEPTH',
    'SKIPPED_CIRCUIT_OPEN',
    'FAILED'
  ));

-- 4. Allow HEALTH_CIRCUIT_OVERRIDE scope in iam.checkpoint_policy and seed default policy.
DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'iam.checkpoint_policy'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%scope_kind%'
  LOOP
    EXECUTE format('ALTER TABLE iam.checkpoint_policy DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE iam.checkpoint_policy
  ADD CONSTRAINT iam_checkpoint_policy_scope_kind_check
  CHECK (scope_kind IN (
    'COMPLIANCE_EXPORT',
    'ACTION_HIGH_RISK',
    'SENSITIVE_READ',
    'JIT_ELEVATION',
    'SECRET_ACCESS',
    'DATA_ERASURE',
    'ONTOLOGY_PROPOSAL_MERGE',
    'HEALTH_CIRCUIT_OVERRIDE'
  ));

INSERT INTO iam.checkpoint_policy (
  id, org_id, api_name, display_name, scope_kind, target_pattern,
  min_clearance, require_justification, min_length, enabled, updated_by
) VALUES (
  'ckp_default_health_circuit_override',
  'default',
  'health_circuit_override_justification',
  '数据质检熔断应急放行强制事由核验',
  'HEALTH_CIRCUIT_OVERRIDE',
  '*',
  '',
  true,
  10,
  true,
  'system'
) ON CONFLICT (id) DO NOTHING;
