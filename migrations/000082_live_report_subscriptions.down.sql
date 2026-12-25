-- Rollback scheduled Live Report subscriptions, tick claims, watermarked snapshots,
-- and REPORT_SUBSCRIPTION notification category.

DROP TABLE IF EXISTS query.live_report_snapshot;
DROP TABLE IF EXISTS query.live_report_subscription_tick;
DROP TABLE IF EXISTS query.live_report_subscription;

DO $$
BEGIN
  DELETE FROM notify.inbox_item WHERE category = 'REPORT_SUBSCRIPTION';
  DELETE FROM notify.user_preference WHERE category = 'REPORT_SUBSCRIPTION';

  ALTER TABLE notify.inbox_item DROP CONSTRAINT IF EXISTS chk_notify_inbox_item_category;
  ALTER TABLE notify.inbox_item
    ADD CONSTRAINT chk_notify_inbox_item_category
    CHECK (category IN (
      'ACTION_APPROVAL',
      'SCENARIO_APPROVAL',
      'AGENT_APPROVAL',
      'PROPOSAL_REVIEW',
      'ACTION_NOTIFY',
      'COMMENT_MENTION',
      'EXTRACTION_REVIEW'
    ));

  ALTER TABLE notify.user_preference DROP CONSTRAINT IF EXISTS chk_notify_user_preference_category;
  ALTER TABLE notify.user_preference
    ADD CONSTRAINT chk_notify_user_preference_category
    CHECK (category IN (
      'ACTION_APPROVAL',
      'SCENARIO_APPROVAL',
      'AGENT_APPROVAL',
      'PROPOSAL_REVIEW',
      'ACTION_NOTIFY',
      'COMMENT_MENTION',
      'EXTRACTION_REVIEW'
    ));
END $$;
