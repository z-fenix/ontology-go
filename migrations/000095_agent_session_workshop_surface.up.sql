-- Allow Workshop embedded AIP Agent widgets to persist durable 'workshop' surface sessions.
ALTER TABLE agent.session DROP CONSTRAINT IF EXISTS session_surface_check;
ALTER TABLE agent.session
  ADD CONSTRAINT session_surface_check
  CHECK (surface IN ('web_workbench', 'web_console', 'cli', 'subagent', 'workshop'));
