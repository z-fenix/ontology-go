-- A write-back sink delivers the changes made after its delivery started, so that enabling one (or upgrading)
-- does not push the recorded history to the external system. Sinks without a start begin at the next run.
ALTER TABLE edits.writeback_sink_cursor ADD COLUMN IF NOT EXISTS started_at TIMESTAMPTZ;
