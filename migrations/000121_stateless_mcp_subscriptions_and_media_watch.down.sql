DROP POLICY IF EXISTS tenant_isolation ON media.s3_watch_cursor;
DROP TABLE IF EXISTS media.s3_watch_cursor;

ALTER TABLE media.media_set
  DROP COLUMN IF EXISTS redaction_policy,
  DROP COLUMN IF EXISTS s3_watch;

DROP POLICY IF EXISTS tenant_isolation ON mcp.resource_subscription;
DROP TABLE IF EXISTS mcp.resource_subscription;
DROP SCHEMA IF EXISTS mcp;
