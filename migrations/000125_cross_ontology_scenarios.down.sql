DROP INDEX IF EXISTS edits.idx_scenario_parent_cross_children;
DROP INDEX IF EXISTS edits.idx_scenario_cross_ontology_child_unique;
ALTER TABLE edits.scenario
  DROP COLUMN IF EXISTS is_cross_ontology_child,
  DROP COLUMN IF EXISTS parent_ontology;
