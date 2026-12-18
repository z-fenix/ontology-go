-- One position per name is left, the lowest: reading a change twice does no harm, skipping one does.
ALTER TABLE authz.sync_cursor NO FORCE ROW LEVEL SECURITY;
DELETE FROM authz.sync_cursor c USING authz.sync_cursor o
WHERE o.name = c.name AND (o.last_id, o.org_id) < (c.last_id, c.org_id);
ALTER TABLE authz.sync_cursor FORCE ROW LEVEL SECURITY;
ALTER TABLE authz.sync_cursor DROP CONSTRAINT IF EXISTS sync_cursor_pkey;
ALTER TABLE authz.sync_cursor ADD CONSTRAINT sync_cursor_pkey PRIMARY KEY (name);
