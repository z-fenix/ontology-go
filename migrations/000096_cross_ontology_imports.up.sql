CREATE TABLE IF NOT EXISTS oms.ontology_import_ref (
    org_id             TEXT        NOT NULL DEFAULT 'default',
    consumer_ontology  TEXT        NOT NULL,
    consumer_version   BIGINT      NOT NULL,
    provider_ontology  TEXT        NOT NULL,
    alias              TEXT        NOT NULL,
    min_version        BIGINT      NOT NULL DEFAULT 1,
    referenced_assets  JSONB       NOT NULL DEFAULT '{}'::jsonb,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, consumer_ontology, provider_ontology)
);

CREATE INDEX IF NOT EXISTS ix_ontology_import_ref_provider
    ON oms.ontology_import_ref (org_id, provider_ontology);

ALTER TABLE oms.ontology_import_ref ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.ontology_import_ref FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.ontology_import_ref;
CREATE POLICY tenant_isolation ON oms.ontology_import_ref
    USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
    WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
        GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
        GRANT SELECT, INSERT, UPDATE, DELETE ON oms.ontology_import_ref TO onto_tenant_rls;
    END IF;
END $$;
