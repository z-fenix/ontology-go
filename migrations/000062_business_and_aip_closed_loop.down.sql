-- Revert Document-to-Object Extraction Pipelines, Object Comments, and expanded Notification categories.

DROP TABLE IF EXISTS oms.object_comment;
DROP TABLE IF EXISTS media.extraction_pipeline;

DROP INDEX IF EXISTS media.ix_media_extraction_draft_pipeline;

DO $$
BEGIN
  UPDATE media.extraction_draft SET status = 'SUBMITTED' WHERE status = 'AUTO_COMMITTED';
  ALTER TABLE media.extraction_draft DROP CONSTRAINT IF EXISTS chk_media_extraction_draft_status;
  ALTER TABLE media.extraction_draft
    ADD CONSTRAINT chk_media_extraction_draft_status
    CHECK (status IN ('PENDING_REVIEW', 'SUBMITTED', 'REJECTED'));
END $$;

ALTER TABLE media.extraction_draft
  DROP COLUMN IF EXISTS bound_attachment_id,
  DROP COLUMN IF EXISTS min_confidence,
  DROP COLUMN IF EXISTS pipeline_id;

DO $$
BEGIN
  DELETE FROM notify.inbox_item WHERE category IN ('COMMENT_MENTION', 'EXTRACTION_REVIEW');
  DELETE FROM notify.user_preference WHERE category IN ('COMMENT_MENTION', 'EXTRACTION_REVIEW');

  ALTER TABLE notify.inbox_item DROP CONSTRAINT IF EXISTS chk_notify_inbox_item_category;
  ALTER TABLE notify.inbox_item
    ADD CONSTRAINT chk_notify_inbox_item_category
    CHECK (category IN ('ACTION_APPROVAL', 'SCENARIO_APPROVAL', 'AGENT_APPROVAL', 'PROPOSAL_REVIEW', 'ACTION_NOTIFY'));

  ALTER TABLE notify.user_preference DROP CONSTRAINT IF EXISTS chk_notify_user_preference_category;
  ALTER TABLE notify.user_preference
    ADD CONSTRAINT chk_notify_user_preference_category
    CHECK (category IN ('ACTION_APPROVAL', 'SCENARIO_APPROVAL', 'AGENT_APPROVAL', 'PROPOSAL_REVIEW', 'ACTION_NOTIFY'));
END $$;
