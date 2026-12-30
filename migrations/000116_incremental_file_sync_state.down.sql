-- The indexer reads every file again after this.
DELETE FROM indexer.file_sync_manifest;

ALTER TABLE indexer.file_sync_manifest
  DROP CONSTRAINT IF EXISTS file_sync_manifest_pkey;
ALTER TABLE indexer.file_sync_manifest
  DROP COLUMN IF EXISTS source_id;
ALTER TABLE indexer.file_sync_manifest
  ADD CONSTRAINT file_sync_manifest_pkey PRIMARY KEY (org_id, ontology, object_type, connector_name, file_key);

ALTER TABLE indexer.sync_state
  DROP COLUMN IF EXISTS runs_since_full_sync;

DROP POLICY IF EXISTS tenant_isolation ON indexer.file_sync_manifest;
DROP POLICY IF EXISTS org_isolation ON indexer.file_sync_manifest;
CREATE POLICY org_isolation ON indexer.file_sync_manifest
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));
