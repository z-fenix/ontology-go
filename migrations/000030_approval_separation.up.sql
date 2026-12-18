-- Separation of duties for Action approvals: what each vote stands for, who staged a scenario step and
-- whether that step needs approval. Also removes bearer tokens that were stored with the requester.

ALTER TABLE edits.approval_decision
  ADD COLUMN IF NOT EXISTS satisfies TEXT[] NOT NULL DEFAULT '{}';
COMMENT ON COLUMN edits.approval_decision.satisfies IS
  'Approver requirements of the stage (group:<name>, relation:<name>) this approver meets; used by mode ALL.';

ALTER TABLE edits.scenario_action
  ADD COLUMN IF NOT EXISTS requires_approval BOOLEAN,
  ADD COLUMN IF NOT EXISTS on_behalf_of TEXT NOT NULL DEFAULT '';
COMMENT ON COLUMN edits.scenario_action.requires_approval IS
  'Whether the action needed approval when it was staged. NULL is unknown and treated as needed when the action type declares an approval.';

-- The table owner is subject to forced row-level security and would only reach one tenant's rows.
ALTER TABLE edits.approval_request NO FORCE ROW LEVEL SECURITY;
UPDATE edits.approval_request SET actor = actor - 'RawAuthHeader' WHERE actor ? 'RawAuthHeader';
ALTER TABLE edits.approval_request FORCE ROW LEVEL SECURITY;

ALTER TABLE edits.action_run NO FORCE ROW LEVEL SECURITY;
UPDATE edits.action_run SET plan = plan #- '{actor,RawAuthHeader}' WHERE plan #> '{actor,RawAuthHeader}' IS NOT NULL;
ALTER TABLE edits.action_run FORCE ROW LEVEL SECURITY;
