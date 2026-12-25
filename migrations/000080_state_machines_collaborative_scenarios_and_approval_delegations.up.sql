-- Object state machine sync quarantine, collaborative Copy-on-Write Scenarios (sharing, forking, 3-way rebase base snapshots),
-- and single-hop approval vacation delegations with decision delegation audit.
-- Rolling-upgrade safe: all added columns are nullable or defaulted, and all new tables enforce strict PostgreSQL 19 RLS.

-- 1. Collaborative Scenarios: fork parent linkage, visibility, 3-way rebase base snapshot, and per-subject sharing
ALTER TABLE edits.scenario
  ADD COLUMN IF NOT EXISTS parent_scenario_id TEXT,
  ADD COLUMN IF NOT EXISTS visibility         TEXT NOT NULL DEFAULT 'PRIVATE'
    CHECK (visibility IN ('PRIVATE', 'SHARED', 'ORG'));

CREATE INDEX IF NOT EXISTS ix_scenario_org_parent
  ON edits.scenario (org_id, parent_scenario_id)
  WHERE parent_scenario_id IS NOT NULL;

ALTER TABLE edits.scenario_object_overlay
  ADD COLUMN IF NOT EXISTS base_props JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS edits.scenario_share (
  id           TEXT PRIMARY KEY,
  org_id       TEXT NOT NULL DEFAULT 'default',
  scenario_id  TEXT NOT NULL REFERENCES edits.scenario(scenario_id) ON DELETE CASCADE,
  subject_type TEXT NOT NULL CHECK (subject_type IN ('USER', 'GROUP')),
  subject_id   TEXT NOT NULL,
  role         TEXT NOT NULL CHECK (role IN ('VIEWER', 'CONTRIBUTOR', 'OWNER')),
  granted_by   TEXT NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, scenario_id, subject_type, subject_id)
);

CREATE INDEX IF NOT EXISTS ix_scenario_share_org_scenario
  ON edits.scenario_share (org_id, scenario_id, created_at ASC);

CREATE INDEX IF NOT EXISTS ix_scenario_share_org_subject
  ON edits.scenario_share (org_id, subject_type, subject_id);

-- 2. Approval vacation delegations (single-hop, non-transitive) & decision audit trail
CREATE TABLE IF NOT EXISTS edits.approval_delegation (
  id               TEXT PRIMARY KEY,
  org_id           TEXT NOT NULL DEFAULT 'default',
  delegator_id     TEXT NOT NULL,
  delegator_groups TEXT[] NOT NULL DEFAULT '{}',
  delegate_id      TEXT NOT NULL,
  ontologies       TEXT[] NOT NULL DEFAULT '{}',
  action_types     TEXT[] NOT NULL DEFAULT '{}',
  starts_at        TIMESTAMPTZ NOT NULL,
  ends_at          TIMESTAMPTZ NOT NULL,
  reason           TEXT NOT NULL DEFAULT '',
  status           TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'REVOKED')),
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  revoked_at       TIMESTAMPTZ,
  CHECK (delegator_id <> delegate_id),
  CHECK (ends_at > starts_at)
);

CREATE INDEX IF NOT EXISTS ix_approval_delegation_org_delegate
  ON edits.approval_delegation (org_id, delegate_id, status, ends_at DESC);

CREATE INDEX IF NOT EXISTS ix_approval_delegation_org_delegator
  ON edits.approval_delegation (org_id, delegator_id, status, ends_at DESC);

ALTER TABLE edits.approval_decision
  ADD COLUMN IF NOT EXISTS delegated_from TEXT NOT NULL DEFAULT '';

-- 3. Datasource sync quarantine for stateMachine enforceOnSync=BLOCK rows outside pipeline runs
CREATE TABLE IF NOT EXISTS indexer.sync_quarantine (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  ontology       TEXT NOT NULL,
  object_type    TEXT NOT NULL,
  source_id      TEXT NOT NULL DEFAULT '',
  row_pk         TEXT NOT NULL,
  from_state     TEXT NOT NULL DEFAULT '',
  to_state       TEXT NOT NULL DEFAULT '',
  row_payload    JSONB NOT NULL DEFAULT '{}'::jsonb,
  failure_reason TEXT NOT NULL,
  status         TEXT NOT NULL DEFAULT 'QUARANTINED' CHECK (status IN ('QUARANTINED', 'REPLAYED', 'DISCARDED')),
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_indexer_sync_quarantine_org_ont
  ON indexer.sync_quarantine (org_id, ontology, object_type, status, created_at DESC);

-- 4. Strict PostgreSQL 19 Row-Level Security & least-privilege onto_tenant_rls grants
ALTER TABLE edits.scenario_share ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.scenario_share FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.scenario_share;
CREATE POLICY tenant_isolation ON edits.scenario_share
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.approval_delegation ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.approval_delegation FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.approval_delegation;
CREATE POLICY tenant_isolation ON edits.approval_delegation
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE indexer.sync_quarantine ENABLE ROW LEVEL SECURITY;
ALTER TABLE indexer.sync_quarantine FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON indexer.sync_quarantine;
CREATE POLICY tenant_isolation ON indexer.sync_quarantine
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA edits, indexer TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.scenario_share, edits.approval_delegation, indexer.sync_quarantine TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA edits, indexer TO onto_tenant_rls;
  END IF;
END $$;
