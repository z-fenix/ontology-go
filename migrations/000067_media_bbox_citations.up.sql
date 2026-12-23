-- Normalized PDF/image bounding-box citation provenance on Media Set chunks and Vision extraction drafts.

ALTER TABLE media.chunk
  ADD COLUMN IF NOT EXISTS bbox_json JSONB NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE media.extraction_draft
  ADD COLUMN IF NOT EXISTS citation_bboxes JSONB NOT NULL DEFAULT '{}'::jsonb;
