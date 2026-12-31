-- The newest snapshot of each branch of a dataset, by branch name. Pipelines with a trigger on a dataset react to the
-- snapshots of one branch, whereas last_snapshot_id is that of the latest write to any branch. The branch of the
-- snapshots so far is not recorded, so they count as main; their IDs are text because they exceed what JSON readers keep.

ALTER TABLE pipeline.dataset
  ADD COLUMN IF NOT EXISTS branch_snapshots JSONB NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE pipeline.dataset NO FORCE ROW LEVEL SECURITY;
UPDATE pipeline.dataset
SET branch_snapshots = jsonb_build_object('main', last_snapshot_id::text)
WHERE last_snapshot_id > 0 AND branch_snapshots = '{}'::jsonb;
ALTER TABLE pipeline.dataset FORCE ROW LEVEL SECURITY;
