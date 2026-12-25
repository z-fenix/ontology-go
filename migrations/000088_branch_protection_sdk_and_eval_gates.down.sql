ALTER TABLE oms.branch_protection
  DROP COLUMN IF EXISTS eval_gate_mode,
  DROP COLUMN IF EXISTS require_sdk_compat;
