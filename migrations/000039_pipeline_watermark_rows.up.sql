-- Which source rows a pipeline has already processed at its watermark itself, so that rows written later with the
-- same watermark value are still read. definition.watermark_rows_at is the watermark these rows belong to; after a
-- change of watermark_value by hand, or before the first run on this version, they do not count.

ALTER TABLE pipeline.definition ADD COLUMN IF NOT EXISTS watermark_rows_at TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS pipeline.watermark_row (
  org_id      TEXT NOT NULL DEFAULT 'default',
  pipeline_id TEXT NOT NULL REFERENCES pipeline.definition(id) ON DELETE CASCADE,
  node_id     TEXT NOT NULL,
  digest      UUID NOT NULL, -- md5 of the source row as text
  PRIMARY KEY (pipeline_id, node_id, digest)
);

ALTER TABLE pipeline.watermark_row ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.watermark_row FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON pipeline.watermark_row;
CREATE POLICY tenant_isolation ON pipeline.watermark_row
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON pipeline.watermark_row TO onto_tenant_rls;
  END IF;
END $$;
