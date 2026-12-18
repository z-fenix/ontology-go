-- Visual Agent Workflow DAG definitions & checkpointed runs, Compass project spaces,
-- Checkpoints mandatory justification policies & SHA-256 hash-chained audit events,
-- and Just-In-Time (JIT) temporary privilege elevation with automatic expiry.
-- All tables enforce multi-tenant PostgreSQL Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS agent;
CREATE SCHEMA IF NOT EXISTS oms;
CREATE SCHEMA IF NOT EXISTS iam;

-- 1. Agent Workflow DAG Definitions & Checkpointed Runs
CREATE TABLE IF NOT EXISTS agent.workflow_def (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  api_name        TEXT NOT NULL,
  display_name    TEXT NOT NULL DEFAULT '',
  description     TEXT NOT NULL DEFAULT '',
  nodes           JSONB NOT NULL DEFAULT '[]'::jsonb,
  edges           JSONB NOT NULL DEFAULT '[]'::jsonb,
  default_inputs  JSONB NOT NULL DEFAULT '{}'::jsonb,
  status          TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'PAUSED', 'DRAFT')),
  created_by      TEXT NOT NULL DEFAULT '',
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, api_name)
);

CREATE INDEX IF NOT EXISTS ix_agent_workflow_def_org_ont
  ON agent.workflow_def (org_id, ontology, updated_at DESC);

CREATE TABLE IF NOT EXISTS agent.workflow_run (
  id                       TEXT PRIMARY KEY,
  org_id                   TEXT NOT NULL DEFAULT 'default',
  workflow_id              TEXT NOT NULL REFERENCES agent.workflow_def(id) ON DELETE CASCADE,
  ontology                 TEXT NOT NULL,
  workflow_name            TEXT NOT NULL DEFAULT '',
  status                   TEXT NOT NULL DEFAULT 'RUNNING'
                           CHECK (status IN ('RUNNING', 'WAITING_APPROVAL', 'SUCCEEDED', 'FAILED', 'CANCELLED')),
  provider_mode            TEXT NOT NULL DEFAULT 'live',
  inputs                   JSONB NOT NULL DEFAULT '{}'::jsonb,
  context_vars             JSONB NOT NULL DEFAULT '{}'::jsonb,
  node_states              JSONB NOT NULL DEFAULT '{}'::jsonb,
  pending_approval_node_id TEXT NOT NULL DEFAULT '',
  checkpoint_payload       JSONB NOT NULL DEFAULT '{}'::jsonb,
  final_output             JSONB NOT NULL DEFAULT '{}'::jsonb,
  error_message            TEXT NOT NULL DEFAULT '',
  triggered_by             TEXT NOT NULL DEFAULT '',
  resumed_by               TEXT NOT NULL DEFAULT '',
  started_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at              TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_agent_workflow_run_org_wf
  ON agent.workflow_run (org_id, workflow_id, started_at DESC);

CREATE INDEX IF NOT EXISTS ix_agent_workflow_run_org_status
  ON agent.workflow_run (org_id, ontology, status, started_at DESC);

-- 2. Compass Project Spaces & Resource Catalog
CREATE TABLE IF NOT EXISTS oms.project (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  slug           TEXT NOT NULL,
  display_name   TEXT NOT NULL,
  description    TEXT NOT NULL DEFAULT '',
  classification TEXT NOT NULL DEFAULT 'INTERNAL'
                 CHECK (classification IN ('PUBLIC', 'INTERNAL', 'CONFIDENTIAL', 'RESTRICTED')),
  markings       TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  members        JSONB NOT NULL DEFAULT '[]'::jsonb,
  created_by     TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, slug)
);

CREATE INDEX IF NOT EXISTS ix_oms_project_org
  ON oms.project (org_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS oms.project_resource (
  id            TEXT PRIMARY KEY,
  org_id        TEXT NOT NULL DEFAULT 'default',
  project_id    TEXT NOT NULL REFERENCES oms.project(id) ON DELETE CASCADE,
  resource_kind TEXT NOT NULL
                CHECK (resource_kind IN ('ONTOLOGY', 'PIPELINE', 'WORKSHOP_APP', 'AGENT_WORKFLOW', 'MEDIA_SET', 'QUIVER_ANALYSIS')),
  ontology      TEXT NOT NULL DEFAULT '',
  resource_id   TEXT NOT NULL,
  display_name  TEXT NOT NULL DEFAULT '',
  metadata      JSONB NOT NULL DEFAULT '{}'::jsonb,
  added_by      TEXT NOT NULL DEFAULT '',
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, project_id, resource_kind, resource_id)
);

CREATE INDEX IF NOT EXISTS ix_oms_project_resource_proj
  ON oms.project_resource (org_id, project_id, created_at DESC);

-- 3. Checkpoints Mandatory Justification Policies & Hash-Chained Audit Events
CREATE TABLE IF NOT EXISTS iam.checkpoint_policy (
  id                    TEXT PRIMARY KEY,
  org_id                TEXT NOT NULL DEFAULT 'default',
  api_name              TEXT NOT NULL,
  display_name          TEXT NOT NULL,
  scope_kind            TEXT NOT NULL
                        CHECK (scope_kind IN ('COMPLIANCE_EXPORT', 'ACTION_HIGH_RISK', 'SENSITIVE_READ', 'JIT_ELEVATION', 'SECRET_ACCESS')),
  target_pattern        TEXT NOT NULL DEFAULT '*',
  min_clearance         TEXT NOT NULL DEFAULT '',
  require_justification BOOLEAN NOT NULL DEFAULT true,
  min_length            INT NOT NULL DEFAULT 6 CHECK (min_length >= 0),
  enabled               BOOLEAN NOT NULL DEFAULT true,
  updated_by            TEXT NOT NULL DEFAULT '',
  created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, api_name)
);

CREATE INDEX IF NOT EXISTS ix_iam_checkpoint_policy_org
  ON iam.checkpoint_policy (org_id, scope_kind, enabled);

CREATE TABLE IF NOT EXISTS iam.checkpoint_event (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  policy_id      TEXT NOT NULL DEFAULT '',
  scope_kind     TEXT NOT NULL,
  actor          TEXT NOT NULL,
  actor_roles    TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  resource_type  TEXT NOT NULL DEFAULT '',
  resource_id    TEXT NOT NULL DEFAULT '',
  action_name    TEXT NOT NULL DEFAULT '',
  justification  TEXT NOT NULL,
  outcome        TEXT NOT NULL DEFAULT 'ALLOWED' CHECK (outcome IN ('ALLOWED', 'DENIED')),
  metadata       JSONB NOT NULL DEFAULT '{}'::jsonb,
  prev_hash      TEXT NOT NULL DEFAULT '',
  entry_hash     TEXT NOT NULL,
  recorded_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_checkpoint_event_org_time
  ON iam.checkpoint_event (org_id, recorded_at DESC);

-- Seed default compliance checkpoint policies for the default tenant.
INSERT INTO iam.checkpoint_policy
  (id, org_id, api_name, display_name, scope_kind, target_pattern, min_clearance, require_justification, min_length, enabled, updated_by)
VALUES
  ('ckp_default_export', 'default', 'compliance_export_justification', '合规审计包导出强制事由核验', 'COMPLIANCE_EXPORT', '*', '', true, 6, true, 'system'),
  ('ckp_default_jit', 'default', 'jit_elevation_justification', 'JIT 临时提权申请与审批事由核验', 'JIT_ELEVATION', '*', '', true, 6, true, 'system'),
  ('ckp_default_restricted', 'default', 'restricted_object_access', 'RESTRICTED 密级对象读取事由核验', 'SENSITIVE_READ', '*', 'RESTRICTED', true, 8, true, 'system')
ON CONFLICT (org_id, api_name) DO NOTHING;

-- 4. Just-In-Time (JIT) Temporary Privilege Elevation
CREATE TABLE IF NOT EXISTS iam.jit_elevation (
  id               TEXT PRIMARY KEY,
  org_id           TEXT NOT NULL DEFAULT 'default',
  requester_id     TEXT NOT NULL,
  requester_name   TEXT NOT NULL DEFAULT '',
  target_roles     TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  target_clearance TEXT NOT NULL DEFAULT '',
  target_markings  TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  duration_minutes INT NOT NULL DEFAULT 30 CHECK (duration_minutes >= 1 AND duration_minutes <= 1440),
  justification    TEXT NOT NULL,
  status           TEXT NOT NULL DEFAULT 'PENDING'
                   CHECK (status IN ('PENDING', 'ACTIVE', 'EXPIRED', 'REVOKED', 'REJECTED')),
  approver_id      TEXT NOT NULL DEFAULT '',
  decision_note    TEXT NOT NULL DEFAULT '',
  activated_at     TIMESTAMPTZ,
  expires_at       TIMESTAMPTZ,
  revoked_at       TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_iam_jit_elevation_org_status
  ON iam.jit_elevation (org_id, status, expires_at);

CREATE INDEX IF NOT EXISTS ix_iam_jit_elevation_requester
  ON iam.jit_elevation (org_id, requester_id, created_at DESC);

-- 5. Enable & force PostgreSQL Row-Level Security on all new multi-tenant tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'agent.workflow_def',
    'agent.workflow_run',
    'oms.project',
    'oms.project_resource',
    'iam.checkpoint_policy',
    'iam.checkpoint_event',
    'iam.jit_elevation'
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

-- 6. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA agent, oms, iam TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA agent, oms, iam TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA agent, oms, iam TO onto_tenant_rls;
  END IF;
END $$;
