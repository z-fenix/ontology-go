-- Runtime semantic asset usage telemetry (daily rollup per asset, property, and consumer)
-- and main-branch clean-sunset proposal gate settings on oms.branch_protection.

CREATE SCHEMA IF NOT EXISTS oms;

CREATE TABLE IF NOT EXISTS oms.asset_usage_daily (
  org_id        TEXT        NOT NULL DEFAULT 'default',
  ontology      TEXT        NOT NULL,
  usage_date    DATE        NOT NULL DEFAULT CURRENT_DATE,
  asset_kind    TEXT        NOT NULL
                CHECK (asset_kind IN ('OBJECT_TYPE', 'PROPERTY', 'INTERFACE_TYPE', 'LINK_TYPE', 'ACTION_TYPE', 'FUNCTION_TYPE')),
  asset_name    TEXT        NOT NULL,
  property_name TEXT        NOT NULL DEFAULT '',
  consumer_id   TEXT        NOT NULL DEFAULT 'direct-api',
  read_count    BIGINT      NOT NULL DEFAULT 0 CHECK (read_count >= 0),
  write_count   BIGINT      NOT NULL DEFAULT 0 CHECK (write_count >= 0),
  error_count   BIGINT      NOT NULL DEFAULT 0 CHECK (error_count >= 0),
  last_seen_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, usage_date, asset_kind, asset_name, property_name, consumer_id)
);

CREATE INDEX IF NOT EXISTS ix_oms_asset_usage_daily_lookup
  ON oms.asset_usage_daily (org_id, ontology, usage_date DESC, asset_kind, asset_name);

ALTER TABLE oms.asset_usage_daily ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.asset_usage_daily FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.asset_usage_daily;
CREATE POLICY tenant_isolation ON oms.asset_usage_daily
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE oms.branch_protection
  ADD COLUMN IF NOT EXISTS require_clean_sunset BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE oms.branch_protection
  ADD COLUMN IF NOT EXISTS usage_lookback_days INT NOT NULL DEFAULT 14
  CHECK (usage_lookback_days BETWEEN 1 AND 365);

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON oms.asset_usage_daily TO onto_tenant_rls;
  END IF;
END $$;

-- Extend agent.security_event CHECK constraints for PII redaction & grounded citation verification guardrails.
ALTER TABLE agent.security_event
  DROP CONSTRAINT IF EXISTS security_event_category_check;
ALTER TABLE agent.security_event
  ADD CONSTRAINT security_event_category_check CHECK (category IN (
    'DIRECT_INJECTION',
    'INDIRECT_INJECTION',
    'TAINT_HITL_DOWNGRADE',
    'CANARY_EXFILTRATION',
    'SYSTEM_PROMPT_LEAK',
    'PII_REDACTED',
    'UNVERIFIED_CITATION'
  ));

ALTER TABLE agent.security_event
  DROP CONSTRAINT IF EXISTS security_event_action_taken_check;
ALTER TABLE agent.security_event
  ADD CONSTRAINT security_event_action_taken_check CHECK (action_taken IN (
    'AUDITED',
    'SANITIZED',
    'STRIPPED',
    'BLOCKED',
    'DOWNGRADED_HITL'
  ));
