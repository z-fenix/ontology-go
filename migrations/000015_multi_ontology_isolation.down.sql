DROP INDEX IF EXISTS automate.run_ont_automation;
ALTER TABLE automate.run DROP COLUMN IF EXISTS ontology;

ALTER TABLE automate.schedule_tick DROP CONSTRAINT IF EXISTS schedule_tick_pkey;
ALTER TABLE automate.schedule_tick DROP COLUMN IF EXISTS ontology;
ALTER TABLE automate.schedule_tick ADD CONSTRAINT schedule_tick_pkey PRIMARY KEY (automation, scheduled_at);

ALTER TABLE automate.partition_cursor DROP CONSTRAINT IF EXISTS partition_cursor_pkey;
ALTER TABLE automate.partition_cursor DROP COLUMN IF EXISTS ontology;
ALTER TABLE automate.partition_cursor ADD CONSTRAINT partition_cursor_pkey PRIMARY KEY (partition_id);

ALTER TABLE authz.derived_tuple DROP CONSTRAINT IF EXISTS derived_tuple_pkey;
ALTER TABLE authz.derived_tuple DROP COLUMN IF EXISTS ontology;
ALTER TABLE authz.derived_tuple ADD CONSTRAINT derived_tuple_pkey PRIMARY KEY (object_type, object_pk, fga_user, relation);

DROP INDEX IF EXISTS edits.outbox_ont_id;
ALTER TABLE edits.outbox DROP COLUMN IF EXISTS ontology;

DROP INDEX IF EXISTS edits.object_edit_ont_obj;
ALTER TABLE edits.object_edit DROP COLUMN IF EXISTS ontology;

DROP INDEX IF EXISTS edits.action_run_idem;
CREATE UNIQUE INDEX action_run_idem
  ON edits.action_run (actor_id, action_type, idempotency_key)
  WHERE idempotency_key IS NOT NULL;
