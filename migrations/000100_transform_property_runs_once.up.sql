-- A transformProperty runs once, however many versions declare it, and is recorded under its key. Release 1.0.0 ran it
-- with every publish and recorded each run as <key>@<version>, without the expression. One of these runs becomes the one
-- that counts, so that no later publish transforms the data once more: of those that did the same as the latest, one
-- that is complete, else the one that got furthest. The backfill jobs of the other runs would transform objects again
-- when a worker takes them up, so they are removed, and the records of these runs tell how far they got.

ALTER TABLE oms.applied_migration NO FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.migration_backfill_job NO FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.ontology_version NO FORCE ROW LEVEL SECURITY;

DO $$
DECLARE
  run RECORD;
BEGIN
  FOR run IN
    WITH runs AS (
      SELECT a.org_id, a.ontology, a.migration_key AS recorded, a.version, k.key, declared.expr,
        jsonb_build_array(a.object_type, a.details->'property', declared.expr) AS what,
        j.id AS job_id, COALESCE(j.status = 'SUCCEEDED', true) AS complete,
        j.processed_rows, j.processed_rows + j.skipped_edited_rows AS progress, j.last_pk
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
      LEFT JOIN oms.migration_backfill_job j
        ON j.org_id = a.org_id AND j.ontology = a.ontology AND j.migration_key = a.migration_key
      WHERE a.kind = 'transformProperty' AND a.migration_key LIKE '%@' || a.version AND NOT a.details ? 'expr'
    ), compared AS (
      SELECT *, what = first_value(what) OVER (PARTITION BY org_id, ontology, key ORDER BY version DESC) AS as_latest
      FROM runs
    )
    SELECT *, row_number() OVER (PARTITION BY org_id, ontology, key
        ORDER BY as_latest DESC, complete DESC, CASE WHEN complete THEN 0 ELSE progress END DESC, version DESC) = 1
      AND NOT EXISTS (SELECT 1 FROM oms.applied_migration o
        WHERE o.org_id = c.org_id AND o.ontology = c.ontology AND o.migration_key = c.key) AS counts
    FROM compared c
  LOOP
    IF run.counts THEN
      UPDATE oms.migration_backfill_job SET migration_key = run.key WHERE id = run.job_id;
      UPDATE oms.applied_migration SET migration_key = run.key, details = details || jsonb_build_object('expr', run.expr)
      WHERE org_id = run.org_id AND ontology = run.ontology AND migration_key = run.recorded;
    ELSIF run.complete THEN
      UPDATE oms.applied_migration SET details = details || jsonb_build_object('expr', run.expr)
      WHERE org_id = run.org_id AND ontology = run.ontology AND migration_key = run.recorded;
    ELSE
      DELETE FROM oms.migration_backfill_job WHERE id = run.job_id;
      UPDATE oms.applied_migration SET details = details || jsonb_build_object('expr', run.expr, 'status', 'SUPERSEDED',
        'processedRows', run.processed_rows, 'lastPk', run.last_pk)
      WHERE org_id = run.org_id AND ontology = run.ontology AND migration_key = run.recorded;
    END IF;
  END LOOP;
END $$;

ALTER TABLE oms.applied_migration FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.migration_backfill_job FORCE ROW LEVEL SECURITY;
ALTER TABLE oms.ontology_version FORCE ROW LEVEL SECURITY;
