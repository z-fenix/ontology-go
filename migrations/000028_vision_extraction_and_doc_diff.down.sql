DROP TABLE IF EXISTS media.extraction_draft;
DROP TABLE IF EXISTS media.document_version;
DROP INDEX IF EXISTS media.ix_media_document_logical_key;
ALTER TABLE media.document
  DROP COLUMN IF EXISTS raw_content,
  DROP COLUMN IF EXISTS version_num,
  DROP COLUMN IF EXISTS logical_doc_key;
