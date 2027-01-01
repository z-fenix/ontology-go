-- Cross-ontology linked Copy-on-Write Scenario metadata & indexing (strict tenant RLS).
ALTER TABLE edits.scenario
  ADD COLUMN IF NOT EXISTS parent_scenario_id TEXT,
  ADD COLUMN IF NOT EXISTS parent_ontology TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS is_cross_ontology_child BOOLEAN NOT NULL DEFAULT FALSE;

CREATE UNIQUE INDEX IF NOT EXISTS idx_scenario_cross_ontology_child_unique
  ON edits.scenario (org_id, parent_scenario_id, ontology)
  WHERE parent_scenario_id IS NOT NULL AND is_cross_ontology_child = TRUE;

CREATE INDEX IF NOT EXISTS idx_scenario_parent_cross_children
  ON edits.scenario (org_id, parent_ontology, parent_scenario_id)
  WHERE parent_scenario_id IS NOT NULL AND is_cross_ontology_child = TRUE;

ALTER TABLE edits.scenario ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.scenario FORCE ROW LEVEL SECURITY;

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.scenario TO onto_tenant_rls;
  END IF;
END $$;
