-- Sessions of autonomous runs and evaluations are marked, because nobody is there to answer a question of the agent.
ALTER TABLE agent.session DROP CONSTRAINT IF EXISTS session_surface_check;
ALTER TABLE agent.session
  ADD CONSTRAINT session_surface_check
  CHECK (surface IN ('web_workbench', 'web_console', 'cli', 'subagent', 'workshop', 'automation', 'evaluation'));
