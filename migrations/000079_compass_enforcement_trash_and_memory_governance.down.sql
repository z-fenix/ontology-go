-- Roll back Compass trash, LIVE_REPORT mount kind, and DomainMemory governance columns.

ALTER TABLE iam.erasure_receipt
  DROP CONSTRAINT IF EXISTS erasure_receipt_target_kind_check;
ALTER TABLE iam.erasure_receipt
  ADD CONSTRAINT erasure_receipt_target_kind_check
  CHECK (target_kind IN ('OBJECT', 'USER'));

DROP INDEX IF EXISTS agent.ix_agent_domain_memory_status;
DROP INDEX IF EXISTS agent.ix_agent_domain_memory_markings;
ALTER TABLE agent.domain_memory
  DROP COLUMN IF EXISTS expires_at,
  DROP COLUMN IF EXISTS verified_at,
  DROP COLUMN IF EXISTS verified_by,
  DROP COLUMN IF EXISTS verification_status,
  DROP COLUMN IF EXISTS markings;

DROP INDEX IF EXISTS oms.ix_oms_project_resource_lookup;
ALTER TABLE oms.project_resource
  DROP COLUMN IF EXISTS purge_after,
  DROP COLUMN IF EXISTS trashed_by,
  DROP COLUMN IF EXISTS trashed_at;
ALTER TABLE oms.project_resource
  DROP CONSTRAINT IF EXISTS project_resource_resource_kind_check;
ALTER TABLE oms.project_resource
  ADD CONSTRAINT project_resource_resource_kind_check
  CHECK (resource_kind IN (
    'ONTOLOGY', 'PIPELINE', 'WORKSHOP_APP', 'AGENT_WORKFLOW', 'MEDIA_SET', 'QUIVER_ANALYSIS'
  ));

DROP INDEX IF EXISTS oms.ix_oms_project_trashed;
DROP INDEX IF EXISTS oms.ux_oms_project_org_active_slug;
ALTER TABLE oms.project
  DROP COLUMN IF EXISTS purge_after,
  DROP COLUMN IF EXISTS trashed_by,
  DROP COLUMN IF EXISTS trashed_at;
ALTER TABLE oms.project
  ADD CONSTRAINT project_org_id_slug_key UNIQUE (org_id, slug);
