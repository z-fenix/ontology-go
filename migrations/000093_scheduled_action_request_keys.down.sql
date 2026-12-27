DROP INDEX IF EXISTS edits.ux_edits_scheduled_action_key;
ALTER TABLE edits.scheduled_action
  DROP COLUMN IF EXISTS request_hash,
  DROP COLUMN IF EXISTS request_key;
