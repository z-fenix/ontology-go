-- A prompt version names a temperature only if somebody chose one. The 0.1 stored so far was written by the console
-- without being shown, and no model ever received it.

ALTER TABLE agent.prompt_version ALTER COLUMN temperature DROP DEFAULT;
ALTER TABLE agent.prompt_version ALTER COLUMN temperature DROP NOT NULL;
ALTER TABLE agent.prompt_version NO FORCE ROW LEVEL SECURITY;
UPDATE agent.prompt_version SET temperature = NULL WHERE temperature = 0.1;
ALTER TABLE agent.prompt_version FORCE ROW LEVEL SECURITY;
