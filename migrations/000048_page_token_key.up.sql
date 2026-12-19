-- The key that encrypts the page tokens of query-service. All replicas share it; the first one to start creates it.
CREATE TABLE IF NOT EXISTS query.page_token_key (
  id         SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  key        BYTEA NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
