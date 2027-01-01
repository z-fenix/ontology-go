-- Roll back episodic memory, MediaSet golden evaluation suites, pipeline min_eval_f1 columns, and LOGIC_BLOCK spans.

DELETE FROM agent.execution_span WHERE span_kind = 'LOGIC_BLOCK';
ALTER TABLE agent.execution_span
  DROP CONSTRAINT IF EXISTS execution_span_span_kind_check;
ALTER TABLE agent.execution_span
  ADD CONSTRAINT execution_span_span_kind_check
  CHECK (span_kind IN ('PROMPT_RENDER', 'LLM_CALL', 'RAG_RETRIEVE', 'TOOL_CALL', 'SUBAGENT_DELEGATE', 'GUARDRAIL'));

ALTER TABLE media.extraction_pipeline
  DROP COLUMN IF EXISTS eval_suite_id,
  DROP COLUMN IF EXISTS min_eval_f1;

DROP TABLE IF EXISTS media.extraction_eval_run;
DROP TABLE IF EXISTS media.extraction_eval_case;
DROP TABLE IF EXISTS media.extraction_eval_suite;
DROP TABLE IF EXISTS agent.episodic_memory;
