-- Late rows of a pipeline: rows written after a run whose watermark value is lower than the one the run stored.
-- definition.watermark_lookback is how far back a run looks for them, as a number or a duration such as 24h.
-- watermark_rows_lookback is the look-back with which pipeline.watermark_row was recorded: after the look-back has
-- been enlarged, the recorded rows do not cover all of it.

ALTER TABLE pipeline.definition ADD COLUMN IF NOT EXISTS watermark_lookback TEXT NOT NULL DEFAULT '';
ALTER TABLE pipeline.definition ADD COLUMN IF NOT EXISTS watermark_rows_lookback TEXT NOT NULL DEFAULT '';

-- The watermark value of the newest row written to each object, while it lies within the look-back. A late row that
-- is older than that must not overwrite the object.
CREATE TABLE IF NOT EXISTS pipeline.watermark_object (
  org_id      TEXT NOT NULL DEFAULT 'default',
  pipeline_id TEXT NOT NULL REFERENCES pipeline.definition(id) ON DELETE CASCADE,
  pk          TEXT NOT NULL,
  value       TEXT NOT NULL,
  PRIMARY KEY (pipeline_id, pk)
);

ALTER TABLE pipeline.watermark_object ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.watermark_object FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON pipeline.watermark_object;
CREATE POLICY tenant_isolation ON pipeline.watermark_object
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON pipeline.watermark_object TO onto_tenant_rls;
  END IF;
END $$;
