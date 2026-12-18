DROP TABLE IF EXISTS pipeline.watermark_object;
ALTER TABLE pipeline.definition DROP COLUMN IF EXISTS watermark_rows_lookback;
ALTER TABLE pipeline.definition DROP COLUMN IF EXISTS watermark_lookback;
