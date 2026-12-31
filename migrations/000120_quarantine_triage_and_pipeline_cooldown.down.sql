DELETE FROM oms.studio_audit WHERE action IN ('QUARANTINE_REPLAY', 'QUARANTINE_DISCARD');
ALTER TABLE oms.studio_audit DROP CONSTRAINT IF EXISTS studio_audit_action_check;
ALTER TABLE oms.studio_audit
  ADD CONSTRAINT studio_audit_action_check
  CHECK (action IN (
    'BRANCH_CREATE', 'BRANCH_SAVE', 'BRANCH_EXPORT', 'BRANCH_MERGE', 'BRANCH_CLOSE',
    'BRANCH_SYNC', 'BRANCH_CONFLICT_RESOLVED', 'PROTECTION_UPDATE',
    'PROPOSAL_CREATE', 'PROPOSAL_SUBMIT', 'PROPOSAL_REVIEW', 'PROPOSAL_REVIEW_DISMISS',
    'PROPOSAL_MERGE', 'PROPOSAL_CLOSE',
    'HYPERAUTO_DISCOVER', 'HYPERAUTO_BOOTSTRAP'
  ));

ALTER TABLE pipeline.quarantine_row
  DROP COLUMN IF EXISTS replayed_version,
  DROP COLUMN IF EXISTS resolved_at,
  DROP COLUMN IF EXISTS resolved_by,
  DROP COLUMN IF EXISTS resolution_reason,
  DROP COLUMN IF EXISTS patched_payload;

ALTER TABLE indexer.sync_quarantine
  DROP COLUMN IF EXISTS replayed_version,
  DROP COLUMN IF EXISTS resolved_at,
  DROP COLUMN IF EXISTS resolved_by,
  DROP COLUMN IF EXISTS resolution_reason,
  DROP COLUMN IF EXISTS patched_payload;

DROP INDEX IF EXISTS pipeline.ix_pipeline_trigger_sub_pending_cooldown;

ALTER TABLE pipeline.trigger_subscription
  DROP COLUMN IF EXISTS pending_event_token,
  DROP COLUMN IF EXISTS pending_after_cooldown;
