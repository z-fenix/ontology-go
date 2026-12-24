-- Persist least-privilege AI AgentType allowlist and multimodal Media Sets flag
-- on registered SDK applications (oms.sdk_application already enforces strict PG 19 RLS).

ALTER TABLE oms.sdk_application
  ADD COLUMN IF NOT EXISTS agent_types TEXT[] NOT NULL DEFAULT '{}',
  ADD COLUMN IF NOT EXISTS include_media_sets BOOLEAN NOT NULL DEFAULT FALSE;
