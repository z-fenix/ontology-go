ALTER TABLE edits.scenario_action DROP COLUMN IF EXISTS on_behalf_of, DROP COLUMN IF EXISTS requires_approval;
ALTER TABLE edits.approval_decision DROP COLUMN IF EXISTS satisfies;
