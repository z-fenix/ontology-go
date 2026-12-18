-- Native pgvector extension, Media Sets document RAG tables, built-in PgVector object embeddings,
-- AES-256-GCM tenant Secrets Vault + audit log, and tenant outbound Egress Allowlist policy.
-- All tables enforce multi-tenant PostgreSQL Row-Level Security (RLS).

CREATE EXTENSION IF NOT EXISTS vector;

CREATE SCHEMA IF NOT EXISTS media;
CREATE SCHEMA IF NOT EXISTS obj_vector;
CREATE SCHEMA IF NOT EXISTS oms;

-- 1. Media Sets (governed unstructured document collections for RAG & multimodal bindings).
CREATE TABLE IF NOT EXISTS media.media_set (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  ontology       TEXT NOT NULL,
  api_name       TEXT NOT NULL,
  display_name   TEXT NOT NULL DEFAULT '',
  description    TEXT NOT NULL DEFAULT '',
  markings       TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  embedding_dim  INT NOT NULL DEFAULT 1024,
  created_by     TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, api_name)
);
CREATE INDEX IF NOT EXISTS ix_media_set_org_ont
  ON media.media_set (org_id, ontology, created_at DESC);

CREATE TABLE IF NOT EXISTS media.document (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  media_set_id   TEXT NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  ontology       TEXT NOT NULL,
  filename       TEXT NOT NULL,
  content_type   TEXT NOT NULL DEFAULT 'text/plain',
  file_ext       TEXT NOT NULL DEFAULT '',
  byte_size      BIGINT NOT NULL DEFAULT 0,
  sha256         TEXT NOT NULL DEFAULT '',
  storage_key    TEXT NOT NULL DEFAULT '',
  object_type    TEXT NOT NULL DEFAULT '',
  object_pk      TEXT NOT NULL DEFAULT '',
  markings       TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  page_count     INT NOT NULL DEFAULT 0,
  chunk_count    INT NOT NULL DEFAULT 0,
  embedding_mode TEXT NOT NULL DEFAULT 'live' CHECK (embedding_mode IN ('live','deterministic')),
  status         TEXT NOT NULL DEFAULT 'INDEXED' CHECK (status IN ('PENDING','INDEXED','FAILED')),
  error_message  TEXT NOT NULL DEFAULT '',
  metadata       JSONB NOT NULL DEFAULT '{}'::jsonb,
  uploaded_by    TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_media_document_set
  ON media.document (org_id, ontology, media_set_id, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_media_document_binding
  ON media.document (org_id, ontology, object_type, object_pk)
  WHERE object_type <> '';

CREATE TABLE IF NOT EXISTS media.chunk (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  media_set_id    TEXT NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  document_id     TEXT NOT NULL REFERENCES media.document(id) ON DELETE CASCADE,
  ontology        TEXT NOT NULL,
  chunk_index     INT NOT NULL,
  content         TEXT NOT NULL,
  token_estimate  INT NOT NULL DEFAULT 0,
  page_number     INT NOT NULL DEFAULT 0,
  sheet_name      TEXT NOT NULL DEFAULT '',
  row_range       TEXT NOT NULL DEFAULT '',
  source_locator  TEXT NOT NULL DEFAULT '',
  object_type     TEXT NOT NULL DEFAULT '',
  object_pk       TEXT NOT NULL DEFAULT '',
  markings        TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  embedding       vector(1024),
  tsv             tsvector GENERATED ALWAYS AS (to_tsvector('simple', coalesce(content, ''))) STORED,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (document_id, chunk_index)
);
CREATE INDEX IF NOT EXISTS ix_media_chunk_org_ont_set
  ON media.chunk (org_id, ontology, media_set_id);
CREATE INDEX IF NOT EXISTS ix_media_chunk_doc
  ON media.chunk (org_id, document_id, chunk_index);
CREATE INDEX IF NOT EXISTS ix_media_chunk_binding
  ON media.chunk (org_id, ontology, object_type, object_pk)
  WHERE object_type <> '';
CREATE INDEX IF NOT EXISTS ix_media_chunk_embedding_hnsw
  ON media.chunk USING hnsw (embedding vector_cosine_ops);
CREATE INDEX IF NOT EXISTS ix_media_chunk_tsv
  ON media.chunk USING gin (tsv);

-- 2. Built-in PgVector Object Embeddings (enables semantic/hybrid search without external OpenSearch).
CREATE TABLE IF NOT EXISTS obj_vector.object_embedding (
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  object_type     TEXT NOT NULL,
  pk              TEXT NOT NULL,
  property_name   TEXT NOT NULL DEFAULT '_default',
  source_text     TEXT NOT NULL DEFAULT '',
  embedding       vector(1024),
  embedding_mode  TEXT NOT NULL DEFAULT 'live' CHECK (embedding_mode IN ('live','deterministic')),
  tsv             tsvector GENERATED ALWAYS AS (to_tsvector('simple', coalesce(source_text, ''))) STORED,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, object_type, pk, property_name)
);
CREATE INDEX IF NOT EXISTS ix_obj_vector_embedding_hnsw
  ON obj_vector.object_embedding USING hnsw (embedding vector_cosine_ops);
CREATE INDEX IF NOT EXISTS ix_obj_vector_tsv
  ON obj_vector.object_embedding USING gin (tsv);
CREATE INDEX IF NOT EXISTS ix_obj_vector_lookup
  ON obj_vector.object_embedding (org_id, ontology, object_type, pk);

-- 3. Tenant-isolated AES-256-GCM Secrets Vault & Access Audit Log.
CREATE TABLE IF NOT EXISTS oms.tenant_secret (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  name           TEXT NOT NULL,
  description    TEXT NOT NULL DEFAULT '',
  scope          TEXT NOT NULL DEFAULT 'GLOBAL' CHECK (scope IN ('GLOBAL','CONNECTOR','WEBHOOK','LLM')),
  ciphertext     BYTEA NOT NULL,
  nonce          BYTEA NOT NULL,
  key_version    INT NOT NULL DEFAULT 1,
  masked_preview TEXT NOT NULL DEFAULT '****',
  metadata       JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_by     TEXT NOT NULL DEFAULT '',
  updated_by     TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, name)
);
CREATE INDEX IF NOT EXISTS ix_oms_tenant_secret_org
  ON oms.tenant_secret (org_id, name);

CREATE TABLE IF NOT EXISTS oms.secret_audit (
  id           BIGSERIAL PRIMARY KEY,
  org_id       TEXT NOT NULL DEFAULT 'default',
  secret_name  TEXT NOT NULL,
  action       TEXT NOT NULL CHECK (action IN ('SET','ROTATE','DELETE','RESOLVE','DENIED')),
  actor        TEXT NOT NULL DEFAULT '',
  consumer     TEXT NOT NULL DEFAULT '',
  detail       TEXT NOT NULL DEFAULT '',
  recorded_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_oms_secret_audit_org
  ON oms.secret_audit (org_id, recorded_at DESC);

-- 4. Tenant Outbound Egress Allowlist Policy.
CREATE TABLE IF NOT EXISTS oms.egress_policy (
  org_id            TEXT PRIMARY KEY,
  mode              TEXT NOT NULL DEFAULT 'ALLOW_LIST' CHECK (mode IN ('PERMISSIVE','ALLOW_LIST')),
  allowed_hosts     TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  block_private_ips BOOLEAN NOT NULL DEFAULT false,
  require_https     BOOLEAN NOT NULL DEFAULT false,
  updated_by        TEXT NOT NULL DEFAULT '',
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 5. Enable & force PostgreSQL Row-Level Security on all new multi-tenant tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'media.media_set',
    'media.document',
    'media.chunk',
    'obj_vector.object_embedding',
    'oms.tenant_secret',
    'oms.secret_audit',
    'oms.egress_policy'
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

-- 6. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA media, obj_vector, oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA media, obj_vector, oms TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA media, obj_vector, oms TO onto_tenant_rls;
  END IF;
END $$;
