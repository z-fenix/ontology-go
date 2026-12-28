-- A transformProperty runs once, however many versions declare it, and is recorded under its key. Release 1.0.0 ran it
-- with every publish and recorded each run as <key>@<version>, without the expression. The latest of these records, and
-- its backfill job, become the one that counts: otherwise the first publish after the upgrade would transform the data
-- once more. The records of the runs before it stay as they are.

ALTER TABLE oms.applied_migration NO FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.migration_backfill_job NO FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.ontology_version NO FORCE ROW LEVEL SECURITY;

WITH latest AS (
  SELECT DISTINCT ON (a.org_id, a.ontology, k.key) a.org_id, a.ontology, a.migration_key AS recorded, k.key, declared.expr
  FROM oms.applied_migration a
  CROSS JOIN LATERAL (SELECT left(a.migration_key, -length('@' || a.version)) AS key) k
  LEFT JOIN LATERAL (
    SELECT m->>'expr' AS expr
    FROM oms.ontology_version v, jsonb_path_query(v.compiled, '$.migrations[*] ? (@.type == "transformProperty")') m
    WHERE v.org_id = a.org_id AND v.ontology = a.ontology AND v.branch = 'main' AND v.version = a.version
      AND k.key = CASE WHEN m->>'id' <> '' THEN 'id:' || (m->>'id')
        ELSE format('transformProperty:%s:%s:%s:%s', m->>'objectType', m->>'property', m->>'from', m->>'to') END
    LIMIT 1
  ) declared ON true
  WHERE a.kind = 'transformProperty' AND a.migration_key LIKE '%@' || a.version AND NOT a.details ? 'expr'
  ORDER BY a.org_id, a.ontology, k.key, a.version DESC
), jobs AS (
  UPDATE oms.migration_backfill_job j SET migration_key = l.key
  FROM latest l
  WHERE j.org_id = l.org_id AND j.ontology = l.ontology AND j.migration_key = l.recorded
    AND NOT EXISTS (SELECT 1 FROM oms.migration_backfill_job o
      WHERE o.org_id = l.org_id AND o.ontology = l.ontology AND o.migration_key = l.key)
)
UPDATE oms.applied_migration a
SET migration_key = l.key, details = a.details || jsonb_build_object('expr', l.expr)
FROM latest l
WHERE a.org_id = l.org_id AND a.ontology = l.ontology AND a.migration_key = l.recorded
  AND NOT EXISTS (SELECT 1 FROM oms.applied_migration o
    WHERE o.org_id = l.org_id AND o.ontology = l.ontology AND o.migration_key = l.key);

ALTER TABLE oms.applied_migration FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.migration_backfill_job FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.ontology_version FORCE ROW LEVEL SECURITY;
