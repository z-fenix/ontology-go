-- The indexes that the active ontology versions declare, and how far OMS is with creating them. Object tables are
-- shared by the organizations that use an ontology, so an index belongs to none of them.
CREATE TABLE IF NOT EXISTS oms.object_index (
  name            TEXT PRIMARY KEY,
  table_name      TEXT NOT NULL,
  status          TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'BUILDING', 'READY', 'FAILED')),
  error           TEXT NOT NULL DEFAULT '',
  attempts        INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  builder_pid     INTEGER,
  started_at      TIMESTAMPTZ,
  finished_at     TIMESTAMPTZ,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
