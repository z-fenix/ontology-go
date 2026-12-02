DROP TABLE IF EXISTS oms.branch;
DROP TABLE IF EXISTS oms.ontology_version_file;
ALTER TABLE oms.ontology_version DROP CONSTRAINT IF EXISTS ontology_version_branch_checksum_key;
ALTER TABLE oms.ontology_version ADD CONSTRAINT ontology_version_ontology_checksum_key UNIQUE (ontology, checksum);
ALTER TABLE oms.ontology_version DROP CONSTRAINT IF EXISTS ontology_version_pkey;
ALTER TABLE oms.ontology_version ADD PRIMARY KEY (ontology, version);
ALTER TABLE oms.ontology_version DROP COLUMN IF EXISTS branch;
