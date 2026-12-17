-- Rollback governance health checks, action approvals, and scenario link overlay props.
DROP TABLE IF EXISTS edits.approval_decision;
DROP TABLE IF EXISTS edits.approval_request;
DROP TABLE IF EXISTS ops.health_alert;
DROP TABLE IF EXISTS ops.health_check_result;
ALTER TABLE edits.scenario_link_overlay DROP COLUMN IF EXISTS props;
