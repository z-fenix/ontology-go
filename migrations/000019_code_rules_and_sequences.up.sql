-- Business code rules and atomic sequence watermarks for deterministic object numbering.
CREATE TABLE IF NOT EXISTS oms.code_rule (
  ontology     TEXT        NOT NULL REFERENCES oms.ontology(api_name) ON DELETE CASCADE,
  api_name     TEXT        NOT NULL,
  display_name TEXT        NOT NULL DEFAULT '',
  description  TEXT        NOT NULL DEFAULT '',
  i18n         JSONB       NOT NULL DEFAULT '{}'::jsonb,
  reset_policy TEXT        NOT NULL DEFAULT 'NEVER'
               CHECK (reset_policy IN ('NEVER','DAILY','MONTHLY','YEARLY')),
  timezone     TEXT        NOT NULL DEFAULT 'Asia/Shanghai',
  scope_fields JSONB       NOT NULL DEFAULT '[]'::jsonb,
  segments     JSONB       NOT NULL,
  enabled      BOOLEAN     NOT NULL DEFAULT true,
  source       TEXT        NOT NULL DEFAULT 'spec'
               CHECK (source IN ('spec','console')),
  updated_by   TEXT        NOT NULL DEFAULT 'system',
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ontology, api_name)
);

CREATE TABLE IF NOT EXISTS oms.code_sequence (
  ontology     TEXT        NOT NULL,
  rule_name    TEXT        NOT NULL,
  scope_key    TEXT        NOT NULL DEFAULT 'default',
  period_key   TEXT        NOT NULL DEFAULT 'ALL',
  current_val  BIGINT      NOT NULL DEFAULT 0,
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ontology, rule_name, scope_key, period_key)
);

CREATE INDEX IF NOT EXISTS ix_oms_code_sequence_rule
  ON oms.code_sequence (ontology, rule_name, updated_at DESC);
