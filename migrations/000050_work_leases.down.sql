ALTER TABLE authz.sync_cursor DROP COLUMN IF EXISTS last_full_at;
DROP INDEX IF EXISTS authz.ix_derived_tuple_unconfirmed;
-- Earlier releases take every recorded tuple for one that exists. Without the record they write it again.
ALTER TABLE authz.derived_tuple NO FORCE ROW LEVEL SECURITY;
DELETE FROM authz.derived_tuple WHERE NOT confirmed;
ALTER TABLE authz.derived_tuple FORCE ROW LEVEL SECURITY;
ALTER TABLE authz.derived_tuple DROP COLUMN IF EXISTS confirmed;
DROP TABLE IF EXISTS ops.work_lease;
