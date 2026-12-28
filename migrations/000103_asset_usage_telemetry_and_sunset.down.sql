DELETE FROM agent.security_event
 WHERE category IN ('PII_REDACTED', 'UNVERIFIED_CITATION')
    OR action_taken = 'STRIPPED';

ALTER TABLE agent.security_event
  DROP CONSTRAINT IF EXISTS security_event_action_taken_check;
ALTER TABLE agent.security_event
  ADD CONSTRAINT security_event_action_taken_check CHECK (action_taken IN (
    'AUDITED',
    'SANITIZED',
    'BLOCKED',
    'DOWNGRADED_HITL'
  ));

ALTER TABLE agent.security_event
  DROP CONSTRAINT IF EXISTS security_event_category_check;
ALTER TABLE agent.security_event
  ADD CONSTRAINT security_event_category_check CHECK (category IN (
    'DIRECT_INJECTION',
    'INDIRECT_INJECTION',
    'TAINT_HITL_DOWNGRADE',
    'CANARY_EXFILTRATION',
    'SYSTEM_PROMPT_LEAK'
  ));

ALTER TABLE oms.branch_protection
  DROP COLUMN IF EXISTS usage_lookback_days;

ALTER TABLE oms.branch_protection
  DROP COLUMN IF EXISTS require_clean_sunset;

DROP POLICY IF EXISTS tenant_isolation ON oms.asset_usage_daily;
DROP TABLE IF EXISTS oms.asset_usage_daily;
