-- Rollback Data Health circuit-breaker tables, columns, and constraint extensions.

DELETE FROM iam.checkpoint_policy
WHERE id = 'ckp_default_health_circuit_override'
   OR scope_kind = 'HEALTH_CIRCUIT_OVERRIDE';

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
    'ONTOLOGY_PROPOSAL_MERGE'
  ));

UPDATE pipeline.orchestration_event
SET status = 'FAILED'
WHERE status = 'SKIPPED_CIRCUIT_OPEN';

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
    'FAILED'
  ));

DROP TABLE IF EXISTS ops.health_circuit_override;

DROP INDEX IF EXISTS ops.ix_ops_health_check_circuit_open;

ALTER TABLE ops.health_check_result
  DROP COLUMN IF EXISTS circuit_open,
  DROP COLUMN IF EXISTS on_failure;

DELETE FROM ops.health_check_result
WHERE check_kind NOT IN ('FRESHNESS', 'COMPLETENESS', 'REFERENTIAL_INTEGRITY', 'UNIQUENESS');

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
  CHECK (check_kind IN ('FRESHNESS', 'COMPLETENESS', 'REFERENTIAL_INTEGRITY', 'UNIQUENESS'));
