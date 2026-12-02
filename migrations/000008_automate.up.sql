-- Automate (Spec 7.2): outbox cursor, cron de-duplication, and run history for AutomationType.
CREATE SCHEMA IF NOT EXISTS automate;

CREATE TABLE automate.cursor (
  id             INT PRIMARY KEY DEFAULT 1,
  last_outbox_id BIGINT NOT NULL DEFAULT 0,
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (id = 1)
);

CREATE TABLE automate.schedule_tick (
  automation   TEXT NOT NULL,
  scheduled_at TIMESTAMPTZ NOT NULL,
  claimed_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (automation, scheduled_at)
);

CREATE TABLE automate.run (
  id         BIGSERIAL PRIMARY KEY,
  automation TEXT NOT NULL,
  trigger    TEXT NOT NULL,
  action_rid TEXT,
  status     TEXT NOT NULL CHECK (status IN ('COMMITTED', 'FAILED', 'SKIPPED')),
  error      TEXT,
  ran_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX run_automation ON automate.run (automation, ran_at);
