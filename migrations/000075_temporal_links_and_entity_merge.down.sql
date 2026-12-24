-- Roll back temporal link snapshots and master data entity merge ledgers.

DROP TABLE IF EXISTS edits.object_merge_source;
DROP TABLE IF EXISTS edits.object_merge_ledger;
DROP TABLE IF EXISTS obj_history.link_snapshot;

ALTER TABLE obj_history.object_snapshot NO FORCE ROW LEVEL SECURITY;
UPDATE obj_history.object_snapshot SET source = 'ACTION' WHERE source = 'ENTITY_MERGE';
ALTER TABLE obj_history.object_snapshot FORCE ROW LEVEL SECURITY;

ALTER TABLE obj_history.object_snapshot
  DROP CONSTRAINT IF EXISTS object_snapshot_source_check;

ALTER TABLE obj_history.object_snapshot
  ADD CONSTRAINT object_snapshot_source_check
  CHECK (source IN ('ACTION','DATASOURCE','SCENARIO_COMMIT','MIGRATION','PIPELINE'));

ALTER TABLE obj_history.object_snapshot
  DROP COLUMN IF EXISTS after_markings;

ALTER TABLE obj_history.object_snapshot
  DROP COLUMN IF EXISTS before_markings;
