-- Roll back Compute Modules, inbound EventSubscription consumer cursors, and scheduled ObjectSet run ledger.

DELETE FROM automate.dead_letter WHERE trigger_kind = 'PLATFORM_EVENT';
ALTER TABLE automate.dead_letter
  DROP CONSTRAINT IF EXISTS ck_automate_dead_letter_trigger_kind;
ALTER TABLE automate.dead_letter
  ADD CONSTRAINT ck_automate_dead_letter_trigger_kind
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES', 'GEOFENCE'));

DELETE FROM automate.run_history WHERE trigger_kind = 'PLATFORM_EVENT';
ALTER TABLE automate.run_history
  DROP CONSTRAINT IF EXISTS ck_automate_run_history_trigger_kind;
ALTER TABLE automate.run_history
  ADD CONSTRAINT ck_automate_run_history_trigger_kind
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES', 'GEOFENCE'));

DROP TABLE IF EXISTS automate.schedule_object_run;
DROP TABLE IF EXISTS eventsub.consumer_cursor;
DROP SCHEMA IF EXISTS eventsub;
DROP TABLE IF EXISTS oms.compute_module_replica;
DROP TABLE IF EXISTS oms.compute_module;
