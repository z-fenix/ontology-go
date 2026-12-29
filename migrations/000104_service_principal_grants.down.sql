-- Requests of the two kinds that the earlier constraint does not know stay: NOT VALID leaves existing rows alone.
ALTER TABLE iam.security_change_request DROP CONSTRAINT IF EXISTS security_change_request_change_kind_check;
ALTER TABLE iam.security_change_request ADD CONSTRAINT security_change_request_change_kind_check CHECK (change_kind IN (
  'MARKING_POLICY', 'RESTRICTED_VIEW', 'EGRESS_POLICY', 'SCIM_TOKEN', 'AUDIT_RETENTION', 'ROLE_BINDING'
)) NOT VALID;

DROP TABLE IF EXISTS iam.service_principal_grant;
