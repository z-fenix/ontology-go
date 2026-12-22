-- Roll back lightweight container function hosting tables and branch release pin column.

ALTER TABLE oms.function_runtime
  DROP COLUMN IF EXISTS target_release_version;

DROP TABLE IF EXISTS oms.function_host_audit;
DROP TABLE IF EXISTS oms.function_release;
DROP TABLE IF EXISTS oms.function_package;
