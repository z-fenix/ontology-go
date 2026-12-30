-- Revert multi-entity subgraph extraction columns, structured clarification state,
-- cross-object invariant check_kind constraint, and multi-model x multi-prompt evaluation matrix runs.

DELETE FROM ops.health_check_result WHERE check_kind = 'CROSS_OBJECT_INVARIANT';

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

DROP TABLE IF EXISTS agent.eval_matrix_run;

UPDATE agent.session SET status = 'IDLE' WHERE status = 'WAITING_CLARIFICATION';
UPDATE agent.turn SET status = 'ABORTED' WHERE status = 'WAITING_CLARIFICATION';
UPDATE agent.tool_call SET decision = 'AUTO_ALLOW' WHERE decision = 'PENDING_CLARIFICATION';

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'agent'
      AND t.relname = 'session'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%WAITING_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE agent.session DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE agent.session
    ADD CONSTRAINT agent_session_status_check
    CHECK (status IN ('IDLE', 'RUNNING', 'WAITING_APPROVAL', 'ABORTED', 'COMPLETED', 'FAILED'));

  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'agent'
      AND t.relname = 'turn'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%WAITING_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE agent.turn DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE agent.turn
    ADD CONSTRAINT agent_turn_status_check
    CHECK (status IN ('RUNNING', 'WAITING_APPROVAL', 'COMPLETED', 'ABORTED', 'FAILED'));

  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'agent'
      AND t.relname = 'tool_call'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%PENDING_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE agent.tool_call DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE agent.tool_call
    ADD CONSTRAINT agent_tool_call_decision_check
    CHECK (decision IN ('AUTO_ALLOW', 'PENDING_APPROVAL', 'APPROVED', 'DENIED', 'BLOCKED_BY_HOOK', 'SCENARIO_STAGED'));
END $$;

ALTER TABLE agent.session
  DROP COLUMN IF EXISTS pending_clarification;

ALTER TABLE media.extraction_draft
  DROP CONSTRAINT IF EXISTS chk_media_extraction_draft_mode,
  DROP COLUMN IF EXISTS child_citation_bboxes,
  DROP COLUMN IF EXISTS subgraph_payload,
  DROP COLUMN IF EXISTS extraction_mode;

ALTER TABLE media.extraction_pipeline
  DROP CONSTRAINT IF EXISTS chk_media_extraction_pipeline_mode,
  DROP COLUMN IF EXISTS subgraph_blueprint,
  DROP COLUMN IF EXISTS extraction_mode;
