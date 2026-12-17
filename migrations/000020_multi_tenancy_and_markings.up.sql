-- Multi-tenant organization isolation (org_id + PostgreSQL Row-Level Security)
-- and multi-dimensional CBAC Markings schema.

-- 1. Dedicated non-superuser NOBYPASSRLS role for enforcing PostgreSQL RLS inside
--    transactions even when development pools connect as a superuser.
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    CREATE ROLE onto_tenant_rls NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END $$;

-- 2. IAM Multi-dimensional CBAC Markings
CREATE TABLE IF NOT EXISTS iam.marking (
  id           TEXT PRIMARY KEY,
  org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  category     TEXT NOT NULL CHECK (category IN ('CLASSIFICATION','COMPARTMENT','EXPORT_CONTROL','ORGANIZATION')),
  name         TEXT NOT NULL,
  display_name TEXT NOT NULL,
  description  TEXT NOT NULL DEFAULT '',
  color        TEXT NOT NULL DEFAULT '#2563EB',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, category, name)
);
CREATE INDEX IF NOT EXISTS ix_iam_marking_org ON iam.marking (org_id, category);

CREATE TABLE IF NOT EXISTS iam.principal_marking (
  marking_id   TEXT NOT NULL REFERENCES iam.marking(id) ON DELETE CASCADE,
  org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  subject_type TEXT NOT NULL CHECK (subject_type IN ('user','group')),
  subject_id   TEXT NOT NULL,
  granted_by   TEXT NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (marking_id, subject_type, subject_id)
);
CREATE INDEX IF NOT EXISTS ix_iam_principal_marking_subject
  ON iam.principal_marking (org_id, subject_type, subject_id);

-- 3. Control-plane OMS tables: add org_id (+ optional shared flag on oms.ontology) and composite keys.
ALTER TABLE oms.ontology ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.ontology ADD COLUMN IF NOT EXISTS shared BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE oms.ontology_version ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.ontology_version_file ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.type_registry ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.applied_migration ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.branch ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.function_runtime ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.code_rule ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE oms.code_sequence ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';

-- Re-key OMS tables cleanly to include org_id in PKs and FKs.
ALTER TABLE oms.ontology_version_file DROP CONSTRAINT IF EXISTS ontology_version_file_ontology_branch_version_fkey;
ALTER TABLE oms.ontology_version DROP CONSTRAINT IF EXISTS ontology_version_ontology_fkey;
ALTER TABLE oms.applied_migration DROP CONSTRAINT IF EXISTS applied_migration_ontology_fkey;
ALTER TABLE oms.branch DROP CONSTRAINT IF EXISTS branch_ontology_fkey;
ALTER TABLE oms.code_rule DROP CONSTRAINT IF EXISTS code_rule_ontology_fkey;

ALTER TABLE oms.ontology DROP CONSTRAINT IF EXISTS ontology_pkey;
ALTER TABLE oms.ontology ADD CONSTRAINT ontology_pkey PRIMARY KEY (org_id, api_name);

ALTER TABLE oms.ontology_version DROP CONSTRAINT IF EXISTS ontology_version_pkey;
ALTER TABLE oms.ontology_version ADD CONSTRAINT ontology_version_pkey PRIMARY KEY (org_id, ontology, branch, version);
ALTER TABLE oms.ontology_version DROP CONSTRAINT IF EXISTS ontology_version_branch_checksum_key;
ALTER TABLE oms.ontology_version ADD CONSTRAINT ontology_version_org_branch_checksum_key UNIQUE (org_id, ontology, branch, checksum);
ALTER TABLE oms.ontology_version
  ADD CONSTRAINT ontology_version_org_ontology_fkey
  FOREIGN KEY (org_id, ontology) REFERENCES oms.ontology (org_id, api_name);

ALTER TABLE oms.ontology_version_file DROP CONSTRAINT IF EXISTS ontology_version_file_pkey;
ALTER TABLE oms.ontology_version_file ADD CONSTRAINT ontology_version_file_pkey PRIMARY KEY (org_id, ontology, branch, version, path);
ALTER TABLE oms.ontology_version_file
  ADD CONSTRAINT ontology_version_file_org_ver_fkey
  FOREIGN KEY (org_id, ontology, branch, version) REFERENCES oms.ontology_version (org_id, ontology, branch, version);

ALTER TABLE oms.type_registry DROP CONSTRAINT IF EXISTS type_registry_pkey;
ALTER TABLE oms.type_registry ADD CONSTRAINT type_registry_pkey PRIMARY KEY (org_id, ontology, kind, api_name);
ALTER TABLE oms.type_registry DROP CONSTRAINT IF EXISTS type_registry_rid_key;
ALTER TABLE oms.type_registry ADD CONSTRAINT type_registry_org_rid_key UNIQUE (org_id, rid);

ALTER TABLE oms.applied_migration DROP CONSTRAINT IF EXISTS applied_migration_pkey;
ALTER TABLE oms.applied_migration ADD CONSTRAINT applied_migration_pkey PRIMARY KEY (org_id, ontology, migration_key);
ALTER TABLE oms.applied_migration
  ADD CONSTRAINT applied_migration_org_ontology_fkey
  FOREIGN KEY (org_id, ontology) REFERENCES oms.ontology (org_id, api_name);

ALTER TABLE oms.branch DROP CONSTRAINT IF EXISTS branch_pkey;
ALTER TABLE oms.branch ADD CONSTRAINT branch_pkey PRIMARY KEY (org_id, ontology, name);
ALTER TABLE oms.branch
  ADD CONSTRAINT branch_org_ontology_fkey
  FOREIGN KEY (org_id, ontology) REFERENCES oms.ontology (org_id, api_name);

ALTER TABLE oms.function_runtime DROP CONSTRAINT IF EXISTS function_runtime_pkey;
ALTER TABLE oms.function_runtime ADD CONSTRAINT function_runtime_pkey PRIMARY KEY (org_id, ontology, runtime_name);

ALTER TABLE oms.code_rule DROP CONSTRAINT IF EXISTS code_rule_pkey;
ALTER TABLE oms.code_rule ADD CONSTRAINT code_rule_pkey PRIMARY KEY (org_id, ontology, api_name);
ALTER TABLE oms.code_rule
  ADD CONSTRAINT code_rule_org_ontology_fkey
  FOREIGN KEY (org_id, ontology) REFERENCES oms.ontology (org_id, api_name) ON DELETE CASCADE;

ALTER TABLE oms.code_sequence DROP CONSTRAINT IF EXISTS code_sequence_pkey;
ALTER TABLE oms.code_sequence ADD CONSTRAINT code_sequence_pkey PRIMARY KEY (org_id, ontology, rule_name, scope_key, period_key);

-- 4. Edits, Scenarios, Attachments & Outbox tables
ALTER TABLE edits.action_run ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
DROP INDEX IF EXISTS edits.action_run_idem;
CREATE UNIQUE INDEX action_run_idem
  ON edits.action_run (org_id, ontology, actor_id, action_type, idempotency_key)
  WHERE idempotency_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_action_run_org_ont ON edits.action_run (org_id, ontology, created_at DESC);

ALTER TABLE edits.object_edit ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX IF NOT EXISTS ix_object_edit_org_ont_obj
  ON edits.object_edit (org_id, ontology, object_type, object_pk, edit_id);

ALTER TABLE edits.outbox ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX IF NOT EXISTS ix_outbox_org_ont_id ON edits.outbox (org_id, ontology, id);

ALTER TABLE edits.side_effect_run ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE edits.scenario ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX IF NOT EXISTS ix_scenario_org_ont ON edits.scenario (org_id, ontology, created_at DESC);
ALTER TABLE edits.scenario_action ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE edits.scenario_object_overlay ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE edits.scenario_link_overlay ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';

ALTER TABLE edits.attachment ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE edits.attachment ADD COLUMN IF NOT EXISTS markings TEXT[] NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS ix_attachment_org_bound
  ON edits.attachment (org_id, ontology, bound_object_type, bound_object_pk)
  WHERE status = 'BOUND';

-- 5. Query ObjectSet handles
ALTER TABLE query.object_set ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX IF NOT EXISTS ix_object_set_org_ont ON query.object_set (org_id, ontology, expires_at);

-- 6. Authz derived tuples & sync cursor
ALTER TABLE authz.derived_tuple ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE authz.derived_tuple DROP CONSTRAINT IF EXISTS derived_tuple_pkey;
ALTER TABLE authz.derived_tuple
  ADD CONSTRAINT derived_tuple_pkey PRIMARY KEY (org_id, ontology, object_type, object_pk, fga_user, relation);
ALTER TABLE authz.sync_cursor ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';

-- 7. Automate tables
ALTER TABLE automate.partition_cursor ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE automate.partition_cursor DROP CONSTRAINT IF EXISTS partition_cursor_pkey;
ALTER TABLE automate.partition_cursor
  ADD CONSTRAINT partition_cursor_pkey PRIMARY KEY (org_id, ontology, partition_id);

ALTER TABLE automate.schedule_tick ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE automate.schedule_tick DROP CONSTRAINT IF EXISTS schedule_tick_pkey;
ALTER TABLE automate.schedule_tick
  ADD CONSTRAINT schedule_tick_pkey PRIMARY KEY (org_id, ontology, automation, scheduled_at);

ALTER TABLE automate.run ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
CREATE INDEX IF NOT EXISTS ix_automate_run_org_ont ON automate.run (org_id, ontology, automation, ran_at DESC);

-- 8. Indexer state tables
ALTER TABLE indexer.sync_state ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE indexer.sync_state DROP CONSTRAINT IF EXISTS sync_state_pkey;
ALTER TABLE indexer.sync_state ADD CONSTRAINT sync_state_pkey PRIMARY KEY (org_id, ontology, source);

ALTER TABLE indexer.search_state ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE indexer.search_state DROP CONSTRAINT IF EXISTS search_state_pkey;
ALTER TABLE indexer.search_state ADD CONSTRAINT search_state_pkey PRIMARY KEY (org_id, ontology, object_type);

ALTER TABLE indexer.kafka_offset ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE indexer.kafka_offset DROP CONSTRAINT IF EXISTS kafka_offset_pkey;
ALTER TABLE indexer.kafka_offset
  ADD CONSTRAINT kafka_offset_pkey PRIMARY KEY (org_id, ontology, connector, topic, partition);

-- 9. Agent tables (org_id + propagated markings)
ALTER TABLE agent.session ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.session ADD COLUMN IF NOT EXISTS markings TEXT[] NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS ix_agent_session_org ON agent.session (org_id, ontology, updated_at DESC);

ALTER TABLE agent.turn ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.turn ADD COLUMN IF NOT EXISTS markings TEXT[] NOT NULL DEFAULT '{}';
ALTER TABLE agent.message ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.tool_call ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.approval ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.event ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.tool_spill ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.memory ADD COLUMN IF NOT EXISTS org_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE agent.memory DROP CONSTRAINT IF EXISTS memory_pkey;
ALTER TABLE agent.memory ADD CONSTRAINT memory_pkey PRIMARY KEY (org_id, user_id, ontology, scope, key);
CREATE INDEX IF NOT EXISTS ix_agent_memory_org ON agent.memory (org_id, ontology, scope, user_id);

-- 10. Upgrade any pre-existing materialized obj.* tables with _org_id, _markings, composite PKs & RLS.
DO $$
DECLARE
  rec RECORD;
  pk_name TEXT;
  rid_con TEXT;
BEGIN
  FOR rec IN
    SELECT tablename FROM pg_tables WHERE schemaname = 'obj'
  LOOP
    EXECUTE format('ALTER TABLE obj.%I ADD COLUMN IF NOT EXISTS "_org_id" TEXT NOT NULL DEFAULT ''default''', rec.tablename);

    IF EXISTS (
      SELECT 1 FROM information_schema.columns
      WHERE table_schema = 'obj' AND table_name = rec.tablename AND column_name = '_pk'
    ) THEN
      EXECUTE format('ALTER TABLE obj.%I ADD COLUMN IF NOT EXISTS "_markings" TEXT[] NOT NULL DEFAULT ''{}''', rec.tablename);

      SELECT conname INTO pk_name
      FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
      JOIN pg_namespace n ON n.oid = t.relnamespace
      WHERE n.nspname = 'obj' AND t.relname = rec.tablename AND c.contype = 'p';

      IF pk_name IS NOT NULL THEN
        EXECUTE format('ALTER TABLE obj.%I DROP CONSTRAINT %I', rec.tablename, pk_name);
      END IF;
      EXECUTE format('ALTER TABLE obj.%I ADD PRIMARY KEY ("_org_id", "_pk")', rec.tablename);

      SELECT conname INTO rid_con
      FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
      JOIN pg_namespace n ON n.oid = t.relnamespace
      WHERE n.nspname = 'obj' AND t.relname = rec.tablename AND c.contype = 'u'
        AND pg_get_constraintdef(c.oid) = 'UNIQUE (_rid)';
      IF rid_con IS NOT NULL THEN
        EXECUTE format('ALTER TABLE obj.%I DROP CONSTRAINT %I', rec.tablename, rid_con);
      END IF;
      IF NOT EXISTS (
        SELECT 1 FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE n.nspname = 'obj' AND t.relname = rec.tablename AND c.contype = 'u'
          AND pg_get_constraintdef(c.oid) = 'UNIQUE (_org_id, _rid)'
      ) THEN
        EXECUTE format('ALTER TABLE obj.%I ADD UNIQUE ("_org_id", "_rid")', rec.tablename);
      END IF;

      EXECUTE format('CREATE INDEX IF NOT EXISTS %I ON obj.%I USING GIN ("_markings")',
        left('ix_' || rec.tablename || '_markings', 63), rec.tablename);
    ELSIF EXISTS (
      SELECT 1 FROM information_schema.columns
      WHERE table_schema = 'obj' AND table_name = rec.tablename AND column_name = 'from_pk'
    ) THEN
      SELECT conname INTO pk_name
      FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
      JOIN pg_namespace n ON n.oid = t.relnamespace
      WHERE n.nspname = 'obj' AND t.relname = rec.tablename AND c.contype = 'p';
      IF pk_name IS NOT NULL THEN
        EXECUTE format('ALTER TABLE obj.%I DROP CONSTRAINT %I', rec.tablename, pk_name);
      END IF;
      EXECUTE format('ALTER TABLE obj.%I ADD PRIMARY KEY ("_org_id", "from_pk", "to_pk")', rec.tablename);
    END IF;

    EXECUTE format('ALTER TABLE obj.%I ENABLE ROW LEVEL SECURITY', rec.tablename);
    EXECUTE format('ALTER TABLE obj.%I FORCE ROW LEVEL SECURITY', rec.tablename);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON obj.%I', rec.tablename);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON obj.%I USING ("_org_id" = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK ("_org_id" = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      rec.tablename
    );
  END LOOP;
END $$;

-- 11. Enable & force PostgreSQL Row-Level Security across all tenant-scoped control/audit/runtime tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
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
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- oms.ontology supports read-only visibility of shared platform ontologies across tenants while restricting writes to owner org.
ALTER TABLE oms.ontology ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.ontology FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_select ON oms.ontology;
DROP POLICY IF EXISTS tenant_write ON oms.ontology;
CREATE POLICY tenant_select ON oms.ontology FOR SELECT
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default') OR shared = true);
CREATE POLICY tenant_write ON oms.ontology FOR ALL
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

-- 12. Grant DML privileges to onto_tenant_rls role across all application schemas & future obj.* tables.
GRANT USAGE ON SCHEMA oms, edits, obj, query, authz, automate, indexer, agent, iam, ratelimit TO onto_tenant_rls;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA oms, edits, obj, query, authz, automate, indexer, agent, iam, ratelimit TO onto_tenant_rls;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA oms, edits, obj, query, authz, automate, indexer, agent, iam, ratelimit TO onto_tenant_rls;
ALTER DEFAULT PRIVILEGES IN SCHEMA obj GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO onto_tenant_rls;
ALTER DEFAULT PRIVILEGES IN SCHEMA obj GRANT USAGE, SELECT ON SEQUENCES TO onto_tenant_rls;
