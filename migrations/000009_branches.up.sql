-- Ontology branches (Spec 7.2): a branch is a second, independent version sequence for the same
-- ontology, used to edit and validate a change before merging it into main. Only main's publishes
-- ever touch obj.* DDL or activation; branches live entirely in the oms schema below until merged.

ALTER TABLE oms.ontology_version ADD COLUMN branch TEXT NOT NULL DEFAULT 'main';
ALTER TABLE oms.ontology_version DROP CONSTRAINT ontology_version_pkey;
ALTER TABLE oms.ontology_version ADD PRIMARY KEY (ontology, branch, version);
ALTER TABLE oms.ontology_version DROP CONSTRAINT ontology_version_ontology_checksum_key;
ALTER TABLE oms.ontology_version ADD CONSTRAINT ontology_version_branch_checksum_key UNIQUE (ontology, branch, checksum);

-- The raw source files of a published version, so a branch can be forked from one and a merge can
-- three-way-compare file sets. Populated going forward only: versions published before this
-- migration have no row here (CreateBranch reports a clear error for those).
CREATE TABLE oms.ontology_version_file (
  ontology TEXT NOT NULL,
  branch   TEXT NOT NULL,
  version  BIGINT NOT NULL,
  path     TEXT NOT NULL,
  content  TEXT NOT NULL,
  PRIMARY KEY (ontology, branch, version, path),
  FOREIGN KEY (ontology, branch, version) REFERENCES oms.ontology_version (ontology, branch, version)
);

CREATE TABLE oms.branch (
  ontology       TEXT NOT NULL REFERENCES oms.ontology (api_name),
  name           TEXT NOT NULL,
  parent_branch  TEXT NOT NULL DEFAULT 'main',
  base_version   BIGINT NOT NULL,
  head_version   BIGINT NOT NULL,
  status         TEXT NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN', 'MERGED', 'CLOSED')),
  merged_version BIGINT,
  created_by     TEXT NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (ontology, name),
  CHECK (name <> 'main')
);
