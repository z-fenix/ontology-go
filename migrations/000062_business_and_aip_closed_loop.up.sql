-- Document-to-Object Extraction Pipelines, Extraction Draft confidence/provenance columns,
-- Object-level Collaboration Comments with @mentions, and expanded Notification categories.
-- All multi-tenant tables enforce PostgreSQL 19 Row-Level Security (RLS).

-- 1. Automated Document-to-Object Extraction Pipelines bound to a Media Set.
CREATE TABLE IF NOT EXISTS media.extraction_pipeline (
  id                    TEXT PRIMARY KEY,
  org_id                TEXT NOT NULL DEFAULT 'default',
  ontology              TEXT NOT NULL,
  media_set_id          TEXT NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  name                  TEXT NOT NULL,
  enabled               BOOLEAN NOT NULL DEFAULT TRUE,
  trigger_on_ingest     BOOLEAN NOT NULL DEFAULT TRUE,
  target_object_type    TEXT NOT NULL DEFAULT '',
  target_action_type    TEXT NOT NULL,
  attachment_param      TEXT NOT NULL DEFAULT '',
  provider_mode         TEXT NOT NULL DEFAULT 'live'
                        CHECK (provider_mode IN ('live', 'replay')),
  model_name            TEXT NOT NULL DEFAULT '',
  instructions          TEXT NOT NULL DEFAULT '',
  auto_commit_enabled   BOOLEAN NOT NULL DEFAULT FALSE,
  auto_commit_threshold DOUBLE PRECISION NOT NULL DEFAULT 0.90
                        CHECK (auto_commit_threshold >= 0.50 AND auto_commit_threshold <= 1.00),
  reviewer_groups       TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  reviewer_users        TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  created_by            TEXT NOT NULL DEFAULT '',
  updated_by            TEXT NOT NULL DEFAULT '',
  created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, media_set_id, name)
);

CREATE INDEX IF NOT EXISTS ix_media_extraction_pipeline_lookup
  ON media.extraction_pipeline (org_id, ontology, media_set_id, enabled);

-- 2. Extend media.extraction_draft for dual-track confidence gating and provenance attachment binding.
ALTER TABLE media.extraction_draft
  ADD COLUMN IF NOT EXISTS pipeline_id         TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS min_confidence      DOUBLE PRECISION NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS bound_attachment_id TEXT NOT NULL DEFAULT '';

DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'media'
      AND t.relname = 'extraction_draft'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%PENDING_REVIEW%'
  LOOP
    EXECUTE format('ALTER TABLE media.extraction_draft DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE media.extraction_draft
    ADD CONSTRAINT chk_media_extraction_draft_status
    CHECK (status IN ('PENDING_REVIEW', 'AUTO_COMMITTED', 'SUBMITTED', 'REJECTED'));
END $$;

CREATE INDEX IF NOT EXISTS ix_media_extraction_draft_pipeline
  ON media.extraction_draft (org_id, ontology, pipeline_id, created_at DESC)
  WHERE pipeline_id <> '';

-- 3. Object-level collaboration comments with threaded replies and @mentions.
CREATE TABLE IF NOT EXISTS oms.object_comment (
  id          TEXT PRIMARY KEY,
  org_id      TEXT NOT NULL DEFAULT 'default',
  ontology    TEXT NOT NULL,
  object_type TEXT NOT NULL,
  object_pk   TEXT NOT NULL,
  parent_id   TEXT NOT NULL DEFAULT '',
  author_id   TEXT NOT NULL,
  author_name TEXT NOT NULL DEFAULT '',
  body        TEXT NOT NULL,
  mentions    TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  edited_at   TIMESTAMPTZ,
  deleted_at  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_oms_object_comment_lookup
  ON oms.object_comment (org_id, ontology, object_type, object_pk, created_at ASC)
  WHERE deleted_at IS NULL;

-- 4. Expand Notification Center category constraints for COMMENT_MENTION and EXTRACTION_REVIEW.
DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'notify'
      AND t.relname = 'inbox_item'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%ACTION_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE notify.inbox_item DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE notify.inbox_item
    ADD CONSTRAINT chk_notify_inbox_item_category
    CHECK (category IN (
      'ACTION_APPROVAL',
      'SCENARIO_APPROVAL',
      'AGENT_APPROVAL',
      'PROPOSAL_REVIEW',
      'ACTION_NOTIFY',
      'COMMENT_MENTION',
      'EXTRACTION_REVIEW'
    ));

  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'notify'
      AND t.relname = 'user_preference'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%ACTION_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE notify.user_preference DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE notify.user_preference
    ADD CONSTRAINT chk_notify_user_preference_category
    CHECK (category IN (
      'ACTION_APPROVAL',
      'SCENARIO_APPROVAL',
      'AGENT_APPROVAL',
      'PROPOSAL_REVIEW',
      'ACTION_NOTIFY',
      'COMMENT_MENTION',
      'EXTRACTION_REVIEW'
    ));
END $$;

-- 5. Enable & force PostgreSQL Row-Level Security on all new multi-tenant tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'media.extraction_pipeline',
    'oms.object_comment'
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
    GRANT SELECT, INSERT, UPDATE, DELETE ON media.extraction_pipeline TO onto_tenant_rls;
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON oms.object_comment TO onto_tenant_rls;
  END IF;
END $$;
