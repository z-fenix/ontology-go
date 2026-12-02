-- PostgreSQL-backed rate limiting (internal/action/ratelimit_postgres.go), an alternative to
-- Redis when ONTO_RATE_LIMIT_STORE=postgres. UNLOGGED: a crash loses every bucket's count, which
-- just resets limits to full rather than corrupting anything, so skipping WAL is a safe trade for
-- the extra write throughput.
CREATE SCHEMA IF NOT EXISTS ratelimit;

CREATE UNLOGGED TABLE IF NOT EXISTS ratelimit.bucket (
  key        TEXT PRIMARY KEY,
  tokens     DOUBLE PRECISION NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
