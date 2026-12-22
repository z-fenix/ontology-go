-- Roll back ontology change proposals and global branch overlay extensions.

DROP TABLE IF EXISTS oms.proposal_comment;
DROP TABLE IF EXISTS oms.proposal_review;
DROP TABLE IF EXISTS oms.change_proposal;
DROP TABLE IF EXISTS oms.branch_protection;

DELETE FROM pipeline.definition WHERE branch <> 'main';
ALTER TABLE pipeline.definition DROP CONSTRAINT IF EXISTS pipeline_definition_org_ont_branch_api_key;
ALTER TABLE pipeline.definition
  DROP COLUMN IF EXISTS base_hash,
  DROP COLUMN IF EXISTS deleted_in_branch,
  DROP COLUMN IF EXISTS branch;
ALTER TABLE pipeline.definition ADD CONSTRAINT definition_org_id_ontology_api_name_key UNIQUE (org_id, ontology, api_name);

DELETE FROM oms.function_runtime WHERE branch <> 'main';
ALTER TABLE oms.function_runtime DROP CONSTRAINT IF EXISTS function_runtime_pkey;
ALTER TABLE oms.function_runtime
  DROP COLUMN IF EXISTS base_hash,
  DROP COLUMN IF EXISTS deleted_in_branch,
  DROP COLUMN IF EXISTS branch;
ALTER TABLE oms.function_runtime ADD CONSTRAINT function_runtime_pkey PRIMARY KEY (org_id, ontology, runtime_name);

DELETE FROM oms.code_rule WHERE branch <> 'main';
ALTER TABLE oms.code_rule DROP CONSTRAINT IF EXISTS code_rule_pkey;
ALTER TABLE oms.code_rule
  DROP COLUMN IF EXISTS base_hash,
  DROP COLUMN IF EXISTS deleted_in_branch,
  DROP COLUMN IF EXISTS branch;
ALTER TABLE oms.code_rule ADD CONSTRAINT code_rule_pkey PRIMARY KEY (org_id, ontology, api_name);

ALTER TABLE edits.scenario DROP COLUMN IF EXISTS branch_name;
ALTER TABLE edits.scenario DROP CONSTRAINT IF EXISTS edits_scenario_status_check;
ALTER TABLE edits.scenario
  ADD CONSTRAINT edits_scenario_status_check
  CHECK (status IN ('OPEN', 'PENDING_APPROVAL', 'COMMITTED', 'DISCARDED', 'SCHEMA_OUTDATED'));

DELETE FROM oms.studio_audit WHERE action NOT IN ('BRANCH_CREATE','BRANCH_SAVE','BRANCH_EXPORT','BRANCH_MERGE','BRANCH_CLOSE');
ALTER TABLE oms.studio_audit DROP CONSTRAINT IF EXISTS studio_audit_action_check;
ALTER TABLE oms.studio_audit
  ADD CONSTRAINT studio_audit_action_check
  CHECK (action IN ('BRANCH_CREATE','BRANCH_SAVE','BRANCH_EXPORT','BRANCH_MERGE','BRANCH_CLOSE'));
