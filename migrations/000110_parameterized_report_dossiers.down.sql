-- Revert parameterized live report dossier templates and dossier job ledger.

DROP TABLE IF EXISTS query.live_report_dossier_job;

ALTER TABLE query.live_report_subscription
  DROP COLUMN IF EXISTS parameters_json;

ALTER TABLE query.live_report
  DROP COLUMN IF EXISTS parameters_json;
