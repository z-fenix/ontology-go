ALTER TABLE media.extraction_draft
  DROP COLUMN IF EXISTS citation_bboxes;

ALTER TABLE media.chunk
  DROP COLUMN IF EXISTS bbox_json;
