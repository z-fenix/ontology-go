-- Every organization has its own position in the changes that relationship tuples are derived from.

ALTER TABLE authz.sync_cursor DROP CONSTRAINT IF EXISTS sync_cursor_pkey;
ALTER TABLE authz.sync_cursor ADD CONSTRAINT sync_cursor_pkey PRIMARY KEY (org_id, name);
