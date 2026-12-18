DROP TABLE IF EXISTS pipeline.watermark_row;
ALTER TABLE pipeline.definition DROP COLUMN IF EXISTS watermark_rows_at;
