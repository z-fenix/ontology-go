-- Revert Automate real-time geofence membership state ledger and trigger_kind constraint expansion.

UPDATE automate.run_history SET trigger_kind = 'EVENT' WHERE trigger_kind = 'GEOFENCE';

ALTER TABLE automate.run_history
  DROP CONSTRAINT IF EXISTS ck_automate_run_history_trigger_kind;

ALTER TABLE automate.run_history
  ADD CONSTRAINT run_history_trigger_kind_check
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES'));

UPDATE automate.dead_letter SET trigger_kind = 'EVENT' WHERE trigger_kind = 'GEOFENCE';

ALTER TABLE automate.dead_letter
  DROP CONSTRAINT IF EXISTS ck_automate_dead_letter_trigger_kind;

ALTER TABLE automate.dead_letter
  ADD CONSTRAINT dead_letter_trigger_kind_check
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES'));

DROP TABLE IF EXISTS automate.geofence_membership;
