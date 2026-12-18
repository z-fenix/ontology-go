ALTER TABLE agent.prompt_version NO FORCE ROW LEVEL SECURITY;
UPDATE agent.prompt_version SET temperature = 0.1 WHERE temperature IS NULL;
ALTER TABLE agent.prompt_version FORCE ROW LEVEL SECURITY;
ALTER TABLE agent.prompt_version ALTER COLUMN temperature SET DEFAULT 0.1;
ALTER TABLE agent.prompt_version ALTER COLUMN temperature SET NOT NULL;
