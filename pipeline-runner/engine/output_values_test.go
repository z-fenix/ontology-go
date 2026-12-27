package engine_test

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/acme/ontology/pipeline-runner/engine"
)

// The driver returns UUIDs as 16 bytes. Those of these two only differ in bytes that are not valid text.
const firstUUID, secondUUID = "9f1c2b3a-0000-4000-8000-00000000a001", "9f1c2b3a-0000-4000-8000-00000000b001"

func TestObjectsAndDatasetsGetReadableValuesLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_DB_DSN not set")
	}
	mgr, db, rest := openCatalog(t), openSQL(t, "pgx", dsn), newRESTSource(t)
	eng := &engine.Engine{Iceberg: mgr, Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn}}
	const table = "staging.uuid_columns_check"
	drop := `DROP TABLE IF EXISTS ` + table
	t.Cleanup(func() { execSQL(t, db, drop) })
	execSQL(t, db, `CREATE SCHEMA IF NOT EXISTS staging`, drop, `CREATE TABLE `+table+` (id uuid PRIMARY KEY, at int, parts uuid[], names text[], opens time, _org_id text NOT NULL DEFAULT 'default', _deleted boolean NOT NULL DEFAULT false)`,
		fmt.Sprintf(`INSERT INTO %s VALUES ('%s', 1, '{%[2]s}', '{a,"b & c"}', '10:00'), ('%s', 1, '{%[2]s}', '{a,"b & c"}', '10:00')`, table, firstUUID, secondUUID))
	for _, id := range []string{firstUUID, secondUUID} {
		rest.rows = append(rest.rows, fmt.Sprintf(`{"id": %q, "at": 1, "parts": [%q], "names": ["a", "b & c"], "opens": "10:00:00"}`, id, firstUUID))
	}
	job := engine.JobRequest{
		CatalogNamespace: "default__mro",
		Connectors:       map[string]engine.ConnectorSecret{"erp": {Name: "erp", DeploymentAddress: true, Kind: "rest", BaseURL: rest.URL}},
		PythonTargets:    map[string]engine.PythonTarget{"py": {RuntimeName: "py", BaseURL: rest.URL}},
		ObjectSources: map[string]engine.ObjectSourceMeta{"Order": {ObjectType: "Order", TableName: table, PKColumn: "id",
			Columns: []string{"id", "at", "parts", "names", "opens"}, ColumnNames: map[string]string{"id": "id", "at": "at", "parts": "parts", "names": "names", "opens": "opens"}}},
	}
	rules := engine.PipelineNode{ID: "rules", Kind: engine.NodeExpectations, Config: engine.NodeConfig{Rules: []engine.QualityRule{
		{Name: "unique_id", Kind: "UNIQUE", Field: "id", Severity: "QUARANTINE"}}}}

	datasetPipeline(t, eng, job, engine.NodeConfig{SourceKind: "PG_TABLE", TableName: table}, engine.NodeConfig{DatasetName: "uuid_columns"})()
	for name, source := range map[string]engine.NodeConfig{
		"table":   {SourceKind: "PG_TABLE", TableName: table},
		"objects": {SourceKind: "OBJECT_TYPE", ObjectType: "Order"},
		"rest":    {SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: "/orders"},
		"dataset": {SourceKind: "ICEBERG_DATASET", DatasetName: "uuid_columns"},
	} {
		for through, between := range map[string][]engine.PipelineNode{"": nil, " through rules": {rules}, " through PYTHON": {transform}} {
			t.Run(name+through, func(t *testing.T) {
				runs := newRuns(t, eng, job, source, between...)
				runs.want(t, "with two rows", firstUUID+" "+secondUUID)
				// Datasets and some nodes keep arrays as JSON text.
				row := runs.written.Rows[0]
				parts, names := row["parts"], row["names"]
				if text, ok := parts.(string); ok {
					parts, names = decode(t, text), decode(t, names.(string))
				}
				if got := fmt.Sprintf("%q %q %q", parts, names, row["opens"]); got != `["`+firstUUID+`"] ["a" "b & c"] "10:00:00"` {
					t.Errorf("values = %s", got)
				}
				preview := runs.job
				preview.Mode, preview.Definition.WatermarkValue = "PREVIEW", ""
				res, err := eng.Execute(t.Context(), preview)
				if err != nil {
					t.Fatal(err)
				}
				if rows := res.Preview.PreviewRows; len(rows) != 2 || rows[0]["id"] != firstUUID && rows[0]["id"] != secondUUID {
					t.Errorf("preview = %q", rows)
				}
			})
		}
	}
	res, err := mgr.ScanDataset(t.Context(), "default__mro", "uuid_columns", "main", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range res.Rows {
		if id := row["id"]; id != firstUUID && id != secondUUID || row["parts"] != `["`+firstUUID+`"]` || row["names"] != `["a","b & c"]` || row["opens"] != "10:00:00" {
			t.Errorf("dataset has %q", row)
		}
	}
}

func decode(t *testing.T, text string) (list []any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Errorf("%q: %v", text, err)
	}
	return list
}
