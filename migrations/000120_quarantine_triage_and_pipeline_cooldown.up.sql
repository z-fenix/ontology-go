-- Quarantine triage audit columns for indexer.sync_quarantine & pipeline.quarantine_row,
-- plus trigger cooldown queuing columns on pipeline.trigger_subscription.

ALTER TABLE pipeline.trigger_subscription
  ADD COLUMN IF NOT EXISTS pending_after_cooldown BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS pending_event_token    TEXT    NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS ix_pipeline_trigger_sub_pending_cooldown
  ON pipeline.trigger_subscription (org_id, ontology, pending_after_cooldown, last_triggered_at)
  WHERE enabled AND pending_after_cooldown;

ALTER TABLE indexer.sync_quarantine
  ADD COLUMN IF NOT EXISTS patched_payload   JSONB,
  ADD COLUMN IF NOT EXISTS resolution_reason TEXT        NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS resolved_by       TEXT        NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS resolved_at       TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS replayed_version  BIGINT;

ALTER TABLE pipeline.quarantine_row
  ADD COLUMN IF NOT EXISTS patched_payload   JSONB,
  ADD COLUMN IF NOT EXISTS resolution_reason TEXT        NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS resolved_by       TEXT        NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS resolved_at       TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS replayed_version  BIGINT;

ALTER TABLE oms.studio_audit DROP CONSTRAINT IF EXISTS studio_audit_action_check;
ALTER TABLE oms.studio_audit
  ADD CONSTRAINT studio_audit_action_check
  CHECK (action IN (
    'BRANCH_CREATE', 'BRANCH_SAVE', 'BRANCH_EXPORT', 'BRANCH_MERGE', 'BRANCH_CLOSE',
    'BRANCH_SYNC', 'BRANCH_CONFLICT_RESOLVED', 'PROTECTION_UPDATE',
    'PROPOSAL_CREATE', 'PROPOSAL_SUBMIT', 'PROPOSAL_REVIEW', 'PROPOSAL_REVIEW_DISMISS',
    'PROPOSAL_MERGE', 'PROPOSAL_CLOSE',
    'HYPERAUTO_DISCOVER', 'HYPERAUTO_BOOTSTRAP',
    'QUARANTINE_REPLAY', 'QUARANTINE_DISCARD'
  ));
