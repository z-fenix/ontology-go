DROP TABLE IF EXISTS query.saved_object_set_acl;
DROP TABLE IF EXISTS query.saved_object_set;

DROP INDEX IF EXISTS edits.ux_action_run_undone_by;
DROP INDEX IF EXISTS edits.ix_action_run_reverted;

ALTER TABLE edits.object_edit
  DROP COLUMN IF EXISTS before_link_props,
  DROP COLUMN IF EXISTS after_markings,
  DROP COLUMN IF EXISTS before_markings,
  DROP COLUMN IF EXISTS after_version,
  DROP COLUMN IF EXISTS before_version;

ALTER TABLE edits.action_run
  DROP COLUMN IF EXISTS undo_reason,
  DROP COLUMN IF EXISTS undone_by_rid,
  DROP COLUMN IF EXISTS reverted_action_rid;
