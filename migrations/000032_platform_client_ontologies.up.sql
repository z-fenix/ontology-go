-- Services now refuse a token for an ontology outside its application's allowed_ontologies. The console, the CLI
-- and the agent delegation client serve every ontology of the platform, but were created with a limit to the
-- example ontologies. Removes that limit where it was never changed.
UPDATE iam.application
   SET allowed_ontologies = '{}', updated_at = now()
 WHERE client_id IN ('ontology-console', 'ontology-cli', 'ontology-agent-delegator')
   AND allowed_ontologies = ARRAY['mro', 'supply_chain', 'enterprise_agent']::TEXT[];
