DROP INDEX IF EXISTS automate.ix_automate_digest_bucket_claimed;
ALTER TABLE automate.digest_bucket DROP COLUMN IF EXISTS claimed_at;

DROP INDEX IF EXISTS edits.ix_edits_scheduled_action_claimed;
ALTER TABLE edits.scheduled_action DROP COLUMN IF EXISTS actor_on_behalf_of;
