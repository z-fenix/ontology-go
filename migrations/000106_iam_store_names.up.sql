-- The OpenFGA stores in which the names of groups and roles include their organization, as in group:org~acme~ops. Up to
-- version 1.2.0 organizations shared the names. When iam-service first finds a store that is not listed here, it converts
-- the tuples that administrators wrote by hand. Afterwards a name without an organization always means the group or role
-- of the default organization.
--
-- The names in authz.iam_tuple include the organization too. onto_tenant_rls gets no rights on either table, because
-- they are about whole stores.
CREATE TABLE IF NOT EXISTS authz.iam_store (
  store_id     TEXT        PRIMARY KEY,
  converted_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
