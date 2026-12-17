-- Rollback multi-tenant RLS policies and IAM Markings tables.
DROP TABLE IF EXISTS iam.principal_marking;
DROP TABLE IF EXISTS iam.marking;

DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.ontology',
    'oms.ontology_version',
    'oms.ontology_version_file',
    'oms.type_registry',
    'oms.applied_migration',
    'oms.branch',
    'oms.function_runtime',
    'oms.code_rule',
    'oms.code_sequence',
    'edits.action_run',
    'edits.object_edit',
    'edits.outbox',
    'edits.side_effect_run',
    'edits.scenario',
    'edits.scenario_action',
    'edits.scenario_object_overlay',
    'edits.scenario_link_overlay',
    'edits.attachment',
    'query.object_set',
    'authz.derived_tuple',
    'authz.sync_cursor',
    'automate.partition_cursor',
    'automate.schedule_tick',
    'automate.run',
    'indexer.sync_state',
    'indexer.search_state',
    'indexer.kafka_offset',
    'agent.session',
    'agent.turn',
    'agent.message',
    'agent.tool_call',
    'agent.approval',
    'agent.event',
    'agent.tool_spill',
    'agent.memory'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_select ON %s', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_write ON %s', tbl);
    EXECUTE format('ALTER TABLE %s NO FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s DISABLE ROW LEVEL SECURITY', tbl);
  END LOOP;
END $$;
