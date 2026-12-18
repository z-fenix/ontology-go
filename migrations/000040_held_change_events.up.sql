-- Change events of a long transaction wait here and move to edits.outbox just before it commits. Consumers of the
-- outbox wait for every transaction that has written to it, so a pipeline run or a full sync that wrote its events
-- as it went would hold them up until it ends. Rows never outlive the transaction that wrote them.

CREATE UNLOGGED TABLE IF NOT EXISTS edits.held_event (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  org_id       TEXT NOT NULL DEFAULT 'default',
  ontology     TEXT NOT NULL DEFAULT '',
  aggregate    TEXT NOT NULL,
  aggregate_id TEXT NOT NULL,
  payload      JSONB NOT NULL
);

ALTER TABLE edits.held_event ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.held_event FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.held_event;
CREATE POLICY tenant_isolation ON edits.held_event
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.held_event TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA edits TO onto_tenant_rls;
  END IF;
END $$;
