-- Revert oms.studio_audit action constraint to pre-HyperAuto governance actions.
DELETE FROM oms.studio_audit WHERE action IN ('HYPERAUTO_DISCOVER', 'HYPERAUTO_BOOTSTRAP');
ALTER TABLE oms.studio_audit DROP CONSTRAINT IF EXISTS studio_audit_action_check;
ALTER TABLE oms.studio_audit
  ADD CONSTRAINT studio_audit_action_check
  CHECK (action IN (
    'BRANCH_CREATE', 'BRANCH_SAVE', 'BRANCH_EXPORT', 'BRANCH_MERGE', 'BRANCH_CLOSE',
    'BRANCH_SYNC', 'BRANCH_CONFLICT_RESOLVED', 'PROTECTION_UPDATE',
    'PROPOSAL_CREATE', 'PROPOSAL_SUBMIT', 'PROPOSAL_REVIEW', 'PROPOSAL_REVIEW_DISMISS',
    'PROPOSAL_MERGE', 'PROPOSAL_CLOSE'
  ));
