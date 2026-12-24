-- Revert object state machine sync quarantine, collaborative scenarios, and approval vacation delegations.

DROP TABLE IF EXISTS indexer.sync_quarantine;
DROP TABLE IF EXISTS edits.approval_delegation;
DROP TABLE IF EXISTS edits.scenario_share;

ALTER TABLE edits.approval_decision
  DROP COLUMN IF EXISTS delegated_from;

ALTER TABLE edits.scenario_object_overlay
  DROP COLUMN IF EXISTS base_props;

DROP INDEX IF EXISTS edits.ix_scenario_org_parent;

ALTER TABLE edits.scenario
  DROP COLUMN IF EXISTS visibility,
  DROP COLUMN IF EXISTS parent_scenario_id;
