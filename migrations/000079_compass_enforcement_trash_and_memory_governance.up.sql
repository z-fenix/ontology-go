-- Compass resource-level enforcement, 30-day soft-delete trash, and governed DomainMemory lifecycle/erasure.
-- Rolling-upgrade safe: nullable columns, defaulted columns, and widened CHECK constraints remain compatible with v0.7.0.

-- 1. Compass folders: soft-delete trash metadata & partial unique index for active slugs
ALTER TABLE oms.project
  ADD COLUMN IF NOT EXISTS trashed_at  TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS trashed_by  TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS purge_after TIMESTAMPTZ;

ALTER TABLE oms.project
  DROP CONSTRAINT IF EXISTS project_org_id_slug_key;

CREATE UNIQUE INDEX IF NOT EXISTS ux_oms_project_org_active_slug
  ON oms.project (org_id, slug)
  WHERE trashed_at IS NULL;

CREATE INDEX IF NOT EXISTS ix_oms_project_trashed
  ON oms.project (org_id, trashed_at, purge_after)
  WHERE trashed_at IS NOT NULL;

-- 2. Compass mounted resources: allow LIVE_REPORT, add trash columns, and fast lookup index for runtime guard
ALTER TABLE oms.project_resource
  DROP CONSTRAINT IF EXISTS project_resource_resource_kind_check;

ALTER TABLE oms.project_resource
  ADD CONSTRAINT project_resource_resource_kind_check
  CHECK (resource_kind IN (
    'ONTOLOGY', 'PIPELINE', 'WORKSHOP_APP', 'AGENT_WORKFLOW', 'MEDIA_SET', 'QUIVER_ANALYSIS', 'LIVE_REPORT'
  ));

ALTER TABLE oms.project_resource
  ADD COLUMN IF NOT EXISTS trashed_at  TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS trashed_by  TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS purge_after TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS ix_oms_project_resource_lookup
  ON oms.project_resource (org_id, resource_kind, resource_id);

-- 3. Agent DomainMemory: CBAC markings, human verification workflow, and TTL expiration
ALTER TABLE agent.domain_memory
  ADD COLUMN IF NOT EXISTS markings            TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  ADD COLUMN IF NOT EXISTS verification_status TEXT NOT NULL DEFAULT 'VERIFIED'
    CHECK (verification_status IN ('PROPOSED', 'VERIFIED', 'REJECTED')),
  ADD COLUMN IF NOT EXISTS verified_by         TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS verified_at         TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS expires_at          TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS ix_agent_domain_memory_markings
  ON agent.domain_memory USING gin (markings);

CREATE INDEX IF NOT EXISTS ix_agent_domain_memory_status
  ON agent.domain_memory (org_id, ontology, verification_status);

-- 4. Erasure receipts: allow direct physical erasure receipts for DOMAIN_MEMORY alongside OBJECT and USER
ALTER TABLE iam.erasure_receipt
  DROP CONSTRAINT IF EXISTS erasure_receipt_target_kind_check;

ALTER TABLE iam.erasure_receipt
  ADD CONSTRAINT erasure_receipt_target_kind_check
  CHECK (target_kind IN ('OBJECT', 'USER', 'DOMAIN_MEMORY'));
