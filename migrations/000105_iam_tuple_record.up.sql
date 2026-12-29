-- Which tuples iam-service has written to OpenFGA for groups, roles and grants. It deletes those that no longer follow
-- from its tables, and never one that is not listed here: others were written by hand, or before this table existed.
-- A tuple is unconfirmed while it is written or deleted, and stays so if OpenFGA could not be reached.
--
-- The names of groups, roles and accounts in OpenFGA have no organization, so the rows do not have one either.
-- onto_tenant_rls gets no rights on the table for the same reason.
CREATE TABLE IF NOT EXISTS authz.iam_tuple (
  store_id   TEXT        NOT NULL, -- the OpenFGA store: group members are also in those of ONTO_FGA_STORES
  fga_user   TEXT        NOT NULL,
  relation   TEXT        NOT NULL,
  fga_object TEXT        NOT NULL,
  confirmed  BOOLEAN     NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, fga_user, relation, fga_object)
);
CREATE INDEX IF NOT EXISTS ix_iam_tuple_unconfirmed ON authz.iam_tuple (store_id) WHERE NOT confirmed;
