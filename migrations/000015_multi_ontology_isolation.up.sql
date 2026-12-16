-- Multi-ontology isolation across edits, outbox, authz derived tuples, and automate state.

-- 1. Action run idempotency scoped by ontology.
DROP INDEX IF EXISTS edits.action_run_idem;
CREATE UNIQUE INDEX action_run_idem
  ON edits.action_run (ontology, actor_id, action_type, idempotency_key)
  WHERE idempotency_key IS NOT NULL;

-- 2. Object edit audit log scoped by ontology.
ALTER TABLE edits.object_edit ADD COLUMN IF NOT EXISTS ontology TEXT NOT NULL DEFAULT '';
UPDATE edits.object_edit oe
SET ontology = ar.ontology
FROM edits.action_run ar
WHERE oe.action_rid = ar.action_rid AND oe.ontology = '';
CREATE INDEX IF NOT EXISTS object_edit_ont_obj
  ON edits.object_edit (ontology, object_type, object_pk, edit_id);

-- 3. Unified outbox scoped by ontology so fga-sync and automate-service never race across ontologies.
ALTER TABLE edits.outbox ADD COLUMN IF NOT EXISTS ontology TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS outbox_ont_id
  ON edits.outbox (ontology, id);

-- 4. OpenFGA derived tuples scoped by ontology.
ALTER TABLE authz.derived_tuple ADD COLUMN IF NOT EXISTS ontology TEXT NOT NULL DEFAULT '';
ALTER TABLE authz.derived_tuple DROP CONSTRAINT IF EXISTS derived_tuple_pkey;
ALTER TABLE authz.derived_tuple
  ADD CONSTRAINT derived_tuple_pkey PRIMARY KEY (ontology, object_type, object_pk, fga_user, relation);

-- 5. Automate partition cursors, schedule ticks, and runs scoped by ontology.
ALTER TABLE automate.partition_cursor ADD COLUMN IF NOT EXISTS ontology TEXT NOT NULL DEFAULT '';
ALTER TABLE automate.partition_cursor DROP CONSTRAINT IF EXISTS partition_cursor_pkey;
ALTER TABLE automate.partition_cursor
  ADD CONSTRAINT partition_cursor_pkey PRIMARY KEY (ontology, partition_id);

ALTER TABLE automate.schedule_tick ADD COLUMN IF NOT EXISTS ontology TEXT NOT NULL DEFAULT '';
ALTER TABLE automate.schedule_tick DROP CONSTRAINT IF EXISTS schedule_tick_pkey;
ALTER TABLE automate.schedule_tick
  ADD CONSTRAINT schedule_tick_pkey PRIMARY KEY (ontology, automation, scheduled_at);

ALTER TABLE automate.run ADD COLUMN IF NOT EXISTS ontology TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS run_ont_automation
  ON automate.run (ontology, automation, ran_at DESC);
