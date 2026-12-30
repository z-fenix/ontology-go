-- 000116: What incremental_files synchronization has to remember about a datasource.

-- Two datasources of an object type may read the same files, each with other columns.
ALTER TABLE indexer.file_sync_manifest
  ADD COLUMN IF NOT EXISTS source_id TEXT NOT NULL DEFAULT '';
ALTER TABLE indexer.file_sync_manifest
  DROP CONSTRAINT IF EXISTS file_sync_manifest_pkey;
ALTER TABLE indexer.file_sync_manifest
  ADD CONSTRAINT file_sync_manifest_pkey PRIMARY KEY (org_id, ontology, object_type, source_id, connector_name, file_key);

-- The completed runs since the last full sync, for datasource.fullReconcileEveryRuns.
ALTER TABLE indexer.sync_state
  ADD COLUMN IF NOT EXISTS runs_since_full_sync INTEGER NOT NULL DEFAULT 0;

-- The sessions of the indexer do not name the default organization, as with the other tables of this schema.
DROP POLICY IF EXISTS org_isolation ON indexer.file_sync_manifest;
DROP POLICY IF EXISTS tenant_isolation ON indexer.file_sync_manifest;
CREATE POLICY tenant_isolation ON indexer.file_sync_manifest
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));
