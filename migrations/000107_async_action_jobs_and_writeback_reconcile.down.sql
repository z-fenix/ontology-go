DELETE FROM edits.side_effect_run WHERE mode = 'PRE_COMMIT';
ALTER TABLE edits.side_effect_run DROP CONSTRAINT IF EXISTS side_effect_run_mode_check;
ALTER TABLE edits.side_effect_run ADD CONSTRAINT side_effect_run_mode_check
  CHECK (mode IN ('WRITEBACK', 'SIDE_EFFECT', 'COMPENSATE'));

DROP TABLE IF EXISTS edits.writeback_drift_report;
DROP TABLE IF EXISTS edits.action_job;
