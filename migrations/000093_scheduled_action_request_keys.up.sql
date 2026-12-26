-- A scheduled action remembers which call created it, so that a repeated call does not schedule the action again.

ALTER TABLE edits.scheduled_action
  ADD COLUMN IF NOT EXISTS request_key  TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS request_hash TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN edits.scheduled_action.request_key IS
  'The idempotency key of the call that scheduled the action; empty if it had none or if the action needs approval, whose request keeps the key';
COMMENT ON COLUMN edits.scheduled_action.request_hash IS
  'What that call asked for: the action, its parameters and its time';

CREATE UNIQUE INDEX IF NOT EXISTS ux_edits_scheduled_action_key
  ON edits.scheduled_action (org_id, ontology, action_type, actor_id, request_key) WHERE request_key <> '';
