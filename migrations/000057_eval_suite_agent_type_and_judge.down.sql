ALTER TABLE agent.eval_suite
  DROP COLUMN IF EXISTS llm_judge;

ALTER TABLE agent.eval_suite
  DROP CONSTRAINT IF EXISTS eval_suite_target_kind_check;

ALTER TABLE agent.eval_suite
  ADD CONSTRAINT eval_suite_target_kind_check
  CHECK (target_kind IN ('AIP_LOGIC', 'AGENT_SESSION'));
