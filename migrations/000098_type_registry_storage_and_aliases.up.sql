-- Track physical storage table and historical API name aliases on oms.type_registry
-- so renameObjectType migrations keep physical obj.* tables, _edited_props, and RIDs intact
-- with zero table locks and zero rewrite of temporal history snapshots.

ALTER TABLE oms.type_registry
  ADD COLUMN IF NOT EXISTS storage_table TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS previous_api_names TEXT[] NOT NULL DEFAULT '{}';

UPDATE oms.type_registry tr
SET storage_table = COALESCE(
  NULLIF(
    (
      SELECT v.compiled->'objectTypes'->tr.api_name->>'tableName'
      FROM oms.ontology_version v
      WHERE v.org_id = tr.org_id
        AND v.ontology = tr.ontology
        AND v.branch = 'main'
        AND v.compiled->'objectTypes' ? tr.api_name
      ORDER BY v.version DESC
      LIMIT 1
    ),
    ''
  ),
  'obj.' || lower(regexp_replace(regexp_replace(tr.ontology, '([A-Z]+)([A-Z][a-z])', '\1_\2', 'g'), '([a-z0-9])([A-Z])', '\1_\2', 'g'))
    || '__' || lower(regexp_replace(regexp_replace(tr.api_name, '([A-Z]+)([A-Z][a-z])', '\1_\2', 'g'), '([a-z0-9])([A-Z])', '\1_\2', 'g'))
)
WHERE tr.kind = 'object-type'
  AND tr.storage_table = '';
