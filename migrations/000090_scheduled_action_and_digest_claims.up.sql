-- Claims of due scheduled actions and digests: when a worker stops before it recorded the result, another one takes
-- over. An agent's scheduled action also keeps the person the agent acts for.

ALTER TABLE edits.scheduled_action
  ADD COLUMN IF NOT EXISTS actor_on_behalf_of TEXT NOT NULL DEFAULT '';

COMMENT ON COLUMN edits.scheduled_action.actor_on_behalf_of IS
  'The person an agent scheduled the action for; empty for people and services';

CREATE INDEX IF NOT EXISTS ix_edits_scheduled_action_claimed
  ON edits.scheduled_action (org_id, ontology, scheduled_at)
  WHERE status = 'EXECUTING';

ALTER TABLE automate.digest_bucket
  ADD COLUMN IF NOT EXISTS claimed_at TIMESTAMPTZ;

COMMENT ON COLUMN automate.digest_bucket.claimed_at IS
  'When a worker took the digest on to send it; empty for digests taken on before claims were recorded';

CREATE INDEX IF NOT EXISTS ix_automate_digest_bucket_claimed
  ON automate.digest_bucket (org_id, ontology, window_end)
  WHERE status = 'FLUSHING';
