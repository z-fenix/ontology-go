-- Revert automate mute/digest windows, step-indexed DLQ columns, and scheduled actions.

DROP TABLE IF EXISTS edits.scheduled_action;

ALTER TABLE automate.dead_letter
  DROP COLUMN IF EXISTS occasion_vars_json,
  DROP COLUMN IF EXISTS step_outputs_json,
  DROP COLUMN IF EXISTS failed_step_index;

DROP TABLE IF EXISTS automate.digest_bucket;
DROP TABLE IF EXISTS automate.mute_window;
