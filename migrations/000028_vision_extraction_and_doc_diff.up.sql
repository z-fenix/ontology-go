-- Multimodal Vision structured extraction drafts, raw binary preview storage,
-- and logical document versioning for cross-version line/section Diff.
-- All tables enforce multi-tenant PostgreSQL Row-Level Security (RLS).

-- 1. Extend media.document with logical_doc_key, version_num, and optional raw binary preview bytes.
ALTER TABLE media.document
  ADD COLUMN IF NOT EXISTS logical_doc_key TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS version_num     INT NOT NULL DEFAULT 1,
  ADD COLUMN IF NOT EXISTS raw_content     BYTEA;

UPDATE media.document
SET logical_doc_key = filename
WHERE logical_doc_key = '';

CREATE INDEX IF NOT EXISTS ix_media_document_logical_key
  ON media.document (org_id, ontology, media_set_id, logical_doc_key, version_num DESC);

-- 2. Immutable version snapshots for every ingested document revision (powers version timeline & Diff).
CREATE TABLE IF NOT EXISTS media.document_version (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  media_set_id    TEXT NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  document_id     TEXT NOT NULL REFERENCES media.document(id) ON DELETE CASCADE,
  ontology        TEXT NOT NULL,
  logical_doc_key TEXT NOT NULL,
  version_num     INT NOT NULL CHECK (version_num >= 1),
  filename        TEXT NOT NULL,
  content_type    TEXT NOT NULL DEFAULT 'application/octet-stream',
  file_ext        TEXT NOT NULL DEFAULT '',
  byte_size       BIGINT NOT NULL DEFAULT 0,
  sha256          TEXT NOT NULL DEFAULT '',
  page_count      INT NOT NULL DEFAULT 0,
  chunk_count     INT NOT NULL DEFAULT 0,
  text_snapshot   TEXT NOT NULL DEFAULT '',
  chunks_snapshot JSONB NOT NULL DEFAULT '[]'::jsonb,
  change_summary  TEXT NOT NULL DEFAULT '',
  uploaded_by     TEXT NOT NULL DEFAULT '',
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, media_set_id, logical_doc_key, version_num)
);

CREATE INDEX IF NOT EXISTS ix_media_document_version_doc
  ON media.document_version (org_id, ontology, document_id, version_num DESC);

CREATE INDEX IF NOT EXISTS ix_media_document_version_logical
  ON media.document_version (org_id, ontology, media_set_id, logical_doc_key, version_num DESC);

-- Backfill v1 snapshots for any pre-existing media.document records.
INSERT INTO media.document_version (
  id, org_id, media_set_id, document_id, ontology, logical_doc_key, version_num,
  filename, content_type, file_ext, byte_size, sha256, page_count, chunk_count,
  text_snapshot, chunks_snapshot, change_summary, uploaded_by, created_at
)
SELECT
  'dver_' || substr(md5(d.id || ':1'), 1, 16),
  d.org_id,
  d.media_set_id,
  d.id,
  d.ontology,
  COALESCE(NULLIF(d.logical_doc_key, ''), d.filename),
  d.version_num,
  d.filename,
  d.content_type,
  d.file_ext,
  d.byte_size,
  d.sha256,
  d.page_count,
  d.chunk_count,
  COALESCE((
    SELECT string_agg(c.content, E'\n\n' ORDER BY c.chunk_index)
    FROM media.chunk c
    WHERE c.document_id = d.id AND c.org_id = d.org_id
  ), ''),
  COALESCE((
    SELECT jsonb_agg(
      jsonb_build_object(
        'chunkIndex', c.chunk_index,
        'pageNumber', c.page_number,
        'sourceLocator', c.source_locator,
        'content', c.content
      ) ORDER BY c.chunk_index
    )
    FROM media.chunk c
    WHERE c.document_id = d.id AND c.org_id = d.org_id
  ), '[]'::jsonb),
  'initial backfill',
  d.uploaded_by,
  d.created_at
FROM media.document d
ON CONFLICT (org_id, media_set_id, logical_doc_key, version_num) DO NOTHING;

-- 3. Vision LLM / Multimodal Structured Extraction Drafts (human-in-the-loop review before Action commit).
CREATE TABLE IF NOT EXISTS media.extraction_draft (
  id                   TEXT PRIMARY KEY,
  org_id               TEXT NOT NULL DEFAULT 'default',
  ontology             TEXT NOT NULL,
  media_set_id         TEXT NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  document_id          TEXT NOT NULL REFERENCES media.document(id) ON DELETE CASCADE,
  document_version     INT NOT NULL DEFAULT 1,
  target_object_type   TEXT NOT NULL DEFAULT '',
  target_action_type   TEXT NOT NULL,
  provider_mode        TEXT NOT NULL CHECK (provider_mode IN ('live', 'replay')),
  provider_name        TEXT NOT NULL DEFAULT '',
  model_name           TEXT NOT NULL DEFAULT '',
  instructions         TEXT NOT NULL DEFAULT '',
  extracted_fields     JSONB NOT NULL DEFAULT '{}'::jsonb,
  field_citations      JSONB NOT NULL DEFAULT '[]'::jsonb,
  warnings             TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  status               TEXT NOT NULL DEFAULT 'PENDING_REVIEW'
                       CHECK (status IN ('PENDING_REVIEW', 'SUBMITTED', 'REJECTED')),
  submitted_action_rid TEXT NOT NULL DEFAULT '',
  action_response      JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_by           TEXT NOT NULL DEFAULT '',
  reviewer             TEXT NOT NULL DEFAULT '',
  review_notes         TEXT NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  submitted_at         TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_media_extraction_draft_org_ont
  ON media.extraction_draft (org_id, ontology, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_media_extraction_draft_doc
  ON media.extraction_draft (org_id, ontology, document_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_media_extraction_draft_status
  ON media.extraction_draft (org_id, ontology, status, created_at DESC);

-- 4. Enable & force PostgreSQL Row-Level Security on all new multi-tenant tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'media.document_version',
    'media.extraction_draft'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- 5. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA media TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA media TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA media TO onto_tenant_rls;
  END IF;
END $$;
