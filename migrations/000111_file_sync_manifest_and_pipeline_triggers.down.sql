ALTER TABLE oms.branch_protection
  DROP COLUMN IF EXISTS function_test_gate_mode;

DROP TABLE IF EXISTS indexer.file_sync_manifest;

ALTER TABLE pipeline.definition
  DROP COLUMN IF EXISTS triggers_json;

DROP TABLE IF EXISTS pipeline.trigger_subscription;
