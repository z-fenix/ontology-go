-- The agent that started a workflow run for a person, if any: whoever continues the run after an approval gets that
-- agent's rights, not all of the person's. NULL marks runs from before this was recorded.

ALTER TABLE agent.workflow_run ADD COLUMN IF NOT EXISTS started_via TEXT;
