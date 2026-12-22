-- Ontology change proposals (submit, review, approve, merge), configurable main branch protection,
-- and copy-on-write global branch overlay columns across pipelines, function runtimes, code rules,
-- and branch-bound scenarios.

-- 1. Per-ontology main branch protection and role governance policy.
CREATE TABLE IF NOT EXISTS oms.branch_protection (
  org_id                     TEXT        NOT NULL DEFAULT 'default',
  ontology                   TEXT        NOT NULL,
  mode                       TEXT        NOT NULL DEFAULT 'OPTIONAL' CHECK (mode IN ('OPTIONAL','PROTECTED')),
  min_approvals              INT         NOT NULL DEFAULT 1 CHECK (min_approvals >= 0),
  min_approvals_for_breaking INT         NOT NULL DEFAULT 2 CHECK (min_approvals_for_breaking >= 0),
  require_breaking_ack       BOOLEAN     NOT NULL DEFAULT true,
  disallow_self_approval     BOOLEAN     NOT NULL DEFAULT true,
  dismiss_stale_approvals    BOOLEAN     NOT NULL DEFAULT true,
  contributor_groups         TEXT[]      NOT NULL DEFAULT '{}'::text[],
  reviewer_groups            TEXT[]      NOT NULL DEFAULT '{}'::text[],
  merger_groups              TEXT[]      NOT NULL DEFAULT '{}'::text[],
  bypass_groups              TEXT[]      NOT NULL DEFAULT '{}'::text[],
  updated_by                 TEXT        NOT NULL DEFAULT '',
  updated_at                 TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology)
);

-- 2. Change proposals linking a draft ontology branch to main with structured review and merge audit.
CREATE TABLE IF NOT EXISTS oms.change_proposal (
  id                       TEXT        PRIMARY KEY,
  org_id                   TEXT        NOT NULL DEFAULT 'default',
  ontology                 TEXT        NOT NULL,
  number                   BIGINT      NOT NULL,
  title                    TEXT        NOT NULL,
  description              TEXT        NOT NULL DEFAULT '',
  source_branch            TEXT        NOT NULL,
  target_branch            TEXT        NOT NULL DEFAULT 'main',
  source_head_version      BIGINT      NOT NULL DEFAULT 1,
  base_main_version        BIGINT      NOT NULL DEFAULT 0,
  status                   TEXT        NOT NULL DEFAULT 'DRAFT'
                           CHECK (status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED','MERGED','CLOSED')),
  promote_iceberg_branches BOOLEAN     NOT NULL DEFAULT false,
  linked_iceberg_datasets  JSONB       NOT NULL DEFAULT '[]'::jsonb,
  author_id                TEXT        NOT NULL,
  merged_by                TEXT        NOT NULL DEFAULT '',
  merged_version           BIGINT,
  merged_at                TIMESTAMPTZ,
  breaking_acknowledged    BOOLEAN     NOT NULL DEFAULT false,
  justification            TEXT        NOT NULL DEFAULT '',
  created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, number)
);
CREATE INDEX IF NOT EXISTS ix_oms_change_proposal_org_ont
  ON oms.change_proposal (org_id, ontology, updated_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS ix_oms_change_proposal_active_branch
  ON oms.change_proposal (org_id, ontology, source_branch)
  WHERE status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED');

-- 3. Immutable reviewer votes bound to the exact branch head version reviewed.
CREATE TABLE IF NOT EXISTS oms.proposal_review (
  id                  TEXT        PRIMARY KEY,
  org_id              TEXT        NOT NULL DEFAULT 'default',
  proposal_id         TEXT        NOT NULL REFERENCES oms.change_proposal(id) ON DELETE CASCADE,
  branch_head_version BIGINT      NOT NULL DEFAULT 1,
  reviewer_id         TEXT        NOT NULL,
  decision            TEXT        NOT NULL CHECK (decision IN ('APPROVE','REQUEST_CHANGES','COMMENT')),
  body                TEXT        NOT NULL DEFAULT '',
  dismissed           BOOLEAN     NOT NULL DEFAULT false,
  dismissed_by        TEXT        NOT NULL DEFAULT '',
  dismissed_reason    TEXT        NOT NULL DEFAULT '',
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_oms_proposal_review_proposal
  ON oms.proposal_review (org_id, proposal_id, created_at ASC);

-- 4. Threaded review comments anchored globally, to a YAML file/line, or to a semantic asset.
CREATE TABLE IF NOT EXISTS oms.proposal_comment (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default',
  proposal_id       TEXT        NOT NULL REFERENCES oms.change_proposal(id) ON DELETE CASCADE,
  parent_comment_id TEXT        NOT NULL DEFAULT '',
  anchor_kind       TEXT        NOT NULL DEFAULT 'GENERAL' CHECK (anchor_kind IN ('GENERAL','FILE','ASSET')),
  file_path         TEXT        NOT NULL DEFAULT '',
  line_number       INT         NOT NULL DEFAULT 0,
  asset_ref         TEXT        NOT NULL DEFAULT '',
  author_id         TEXT        NOT NULL,
  body              TEXT        NOT NULL,
  status            TEXT        NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN','RESOLVED')),
  resolved_by       TEXT        NOT NULL DEFAULT '',
  resolved_at       TIMESTAMPTZ,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_oms_proposal_comment_proposal
  ON oms.proposal_comment (org_id, proposal_id, created_at ASC);

-- 5. Enable and force tenant Row-Level Security on all new change governance tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.branch_protection',
    'oms.change_proposal',
    'oms.proposal_review',
    'oms.proposal_comment'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- 6. Copy-on-Write global branch overlay columns for pipelines, function runtimes, and code rules.
ALTER TABLE pipeline.definition
  ADD COLUMN IF NOT EXISTS branch            TEXT    NOT NULL DEFAULT 'main',
  ADD COLUMN IF NOT EXISTS deleted_in_branch BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS base_hash         TEXT    NOT NULL DEFAULT '';

DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'pipeline.definition'::regclass
      AND contype = 'u'
      AND pg_get_constraintdef(oid) LIKE '%(org_id, ontology, api_name)%'
  LOOP
    EXECUTE format('ALTER TABLE pipeline.definition DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;
ALTER TABLE pipeline.definition
  DROP CONSTRAINT IF EXISTS pipeline_definition_org_ont_branch_api_key;
ALTER TABLE pipeline.definition
  ADD CONSTRAINT pipeline_definition_org_ont_branch_api_key UNIQUE (org_id, ontology, branch, api_name);
CREATE INDEX IF NOT EXISTS ix_pipeline_definition_branch
  ON pipeline.definition (org_id, ontology, branch, updated_at DESC);

ALTER TABLE oms.function_runtime
  ADD COLUMN IF NOT EXISTS branch            TEXT    NOT NULL DEFAULT 'main',
  ADD COLUMN IF NOT EXISTS deleted_in_branch BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS base_hash         TEXT    NOT NULL DEFAULT '';

ALTER TABLE oms.function_runtime DROP CONSTRAINT IF EXISTS function_runtime_pkey;
ALTER TABLE oms.function_runtime ADD CONSTRAINT function_runtime_pkey PRIMARY KEY (org_id, ontology, branch, runtime_name);

ALTER TABLE oms.code_rule
  ADD COLUMN IF NOT EXISTS branch            TEXT    NOT NULL DEFAULT 'main',
  ADD COLUMN IF NOT EXISTS deleted_in_branch BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS base_hash         TEXT    NOT NULL DEFAULT '';

ALTER TABLE oms.code_rule DROP CONSTRAINT IF EXISTS code_rule_pkey;
ALTER TABLE oms.code_rule ADD CONSTRAINT code_rule_pkey PRIMARY KEY (org_id, ontology, branch, api_name);

-- 7. Bind Copy-on-Write Scenarios to ontology branches for isolated branch write dry-runs.
ALTER TABLE edits.scenario
  ADD COLUMN IF NOT EXISTS branch_name TEXT NOT NULL DEFAULT 'main';
CREATE INDEX IF NOT EXISTS ix_scenario_org_ont_branch
  ON edits.scenario (org_id, ontology, branch_name, created_at DESC);

DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'edits.scenario'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE edits.scenario DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;
ALTER TABLE edits.scenario
  ADD CONSTRAINT edits_scenario_status_check
  CHECK (status IN ('OPEN', 'PENDING_APPROVAL', 'COMMITTED', 'DISCARDED', 'SCHEMA_OUTDATED', 'BRANCH_MERGED'));

-- 8. Allow ONTOLOGY_PROPOSAL_MERGE scope in iam.checkpoint_policy and new governance actions in oms.studio_audit.
DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'iam.checkpoint_policy'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%scope_kind%'
  LOOP
    EXECUTE format('ALTER TABLE iam.checkpoint_policy DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;
ALTER TABLE iam.checkpoint_policy
  ADD CONSTRAINT iam_checkpoint_policy_scope_kind_check
  CHECK (scope_kind IN (
    'COMPLIANCE_EXPORT', 'ACTION_HIGH_RISK', 'SENSITIVE_READ',
    'JIT_ELEVATION', 'SECRET_ACCESS', 'DATA_ERASURE', 'ONTOLOGY_PROPOSAL_MERGE'
  ));

DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'oms.studio_audit'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%action%'
  LOOP
    EXECUTE format('ALTER TABLE oms.studio_audit DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;
ALTER TABLE oms.studio_audit
  ADD CONSTRAINT studio_audit_action_check
  CHECK (action IN (
    'BRANCH_CREATE', 'BRANCH_SAVE', 'BRANCH_EXPORT', 'BRANCH_MERGE', 'BRANCH_CLOSE',
    'BRANCH_SYNC', 'BRANCH_CONFLICT_RESOLVED', 'PROTECTION_UPDATE',
    'PROPOSAL_CREATE', 'PROPOSAL_SUBMIT', 'PROPOSAL_REVIEW', 'PROPOSAL_REVIEW_DISMISS',
    'PROPOSAL_MERGE', 'PROPOSAL_CLOSE'
  ));

-- 9. Grant permissions to onto_tenant_rls role when configured.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      oms.branch_protection,
      oms.change_proposal,
      oms.proposal_review,
      oms.proposal_comment
    TO onto_tenant_rls;
  END IF;
END $$;
