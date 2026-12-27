-- Branch protection settings for OSDK consumer compatibility gate and AIP evaluation regression gate mode.

ALTER TABLE oms.branch_protection
  ADD COLUMN IF NOT EXISTS require_sdk_compat BOOLEAN NOT NULL DEFAULT TRUE,
  ADD COLUMN IF NOT EXISTS eval_gate_mode     TEXT    NOT NULL DEFAULT 'replay'
    CHECK (eval_gate_mode IN ('replay', 'live', 'off'));
