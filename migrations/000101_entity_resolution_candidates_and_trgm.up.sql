-- Scalable master data entity resolution: pg_trgm trigram extension and strict-RLS
-- candidate triage ledger with pair-fingerprint dismissal tracking.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE SCHEMA IF NOT EXISTS edits;

CREATE TABLE IF NOT EXISTS edits.entity_resolution_candidate (
  org_id           TEXT             NOT NULL DEFAULT 'default',
  ontology         TEXT             NOT NULL,
  object_type      TEXT             NOT NULL,
  left_pk          TEXT             NOT NULL,
  right_pk         TEXT             NOT NULL,
  score            DOUBLE PRECISION NOT NULL CHECK (score >= 0 AND score <= 1),
  field_scores     JSONB            NOT NULL DEFAULT '[]'::jsonb,
  status           TEXT             NOT NULL DEFAULT 'PENDING_REVIEW'
                   CHECK (status IN ('PENDING_REVIEW', 'MERGED', 'DISMISSED')),
  pair_fingerprint TEXT             NOT NULL,
  decided_by       TEXT             NOT NULL DEFAULT '',
  decided_at       TIMESTAMPTZ,
  decision_reason  TEXT             NOT NULL DEFAULT '',
  merge_id         TEXT             NOT NULL DEFAULT '',
  scanned_at       TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ      NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, object_type, left_pk, right_pk),
  CONSTRAINT entity_resolution_candidate_canonical_pair CHECK (left_pk < right_pk)
);

CREATE INDEX IF NOT EXISTS ix_edits_er_candidate_queue
  ON edits.entity_resolution_candidate (org_id, ontology, object_type, status, score DESC, left_pk, right_pk);

CREATE INDEX IF NOT EXISTS ix_edits_er_candidate_merge
  ON edits.entity_resolution_candidate (org_id, ontology, merge_id)
  WHERE merge_id <> '';

ALTER TABLE edits.entity_resolution_candidate ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.entity_resolution_candidate FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.entity_resolution_candidate;
CREATE POLICY tenant_isolation ON edits.entity_resolution_candidate
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.entity_resolution_candidate TO onto_tenant_rls;
  END IF;
END $$;
