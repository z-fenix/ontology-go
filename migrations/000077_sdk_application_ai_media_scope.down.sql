ALTER TABLE oms.sdk_application
  DROP COLUMN IF EXISTS include_media_sets,
  DROP COLUMN IF EXISTS agent_types;
