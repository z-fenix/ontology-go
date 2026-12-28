ALTER TABLE oms.type_registry
  DROP COLUMN IF EXISTS previous_api_names,
  DROP COLUMN IF EXISTS storage_table;
