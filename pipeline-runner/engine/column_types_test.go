package engine_test

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/pipeline-runner/catalog"
	"github.com/acme/ontology/pipeline-runner/engine"
)

// datasetPipeline returns a function that runs source, the given nodes one after the other, and an output for a dataset.
func datasetPipeline(t *testing.T, eng *engine.Engine, job engine.JobRequest, source engine.NodeConfig, output engine.NodeConfig, between ...engine.PipelineNode) func() *engine.PipelineRun {
	job.RunID, job.OrgID, job.Ontology, job.CatalogNamespace, job.Mode = "run_types", "default", "mro", "default__mro", "RUN"
	output.TargetKind = "ICEBERG_DATASET"
	def := engine.PipelineDefinition{ID: "pipe_types", APIName: "types",
		Nodes: append([]engine.PipelineNode{{ID: "src", Kind: engine.NodeSource, Config: source}}, between...)}
	def.Nodes = append(def.Nodes, engine.PipelineNode{ID: "out", Kind: engine.NodeOutput, Config: output})
	for i := range def.Nodes[1:] {
		def.Edges = append(def.Edges, engine.PipelineEdge{ID: fmt.Sprint("e", i), Source: def.Nodes[i].ID, Target: def.Nodes[i+1].ID})
	}
	job.Definition = def
	return func() *engine.PipelineRun {
		t.Helper()
		res, err := eng.Execute(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		return res.Run
	}
}

// describe returns the columns of a dataset with their types, by name, and their values in the row with the id a.
func describe(t *testing.T, mgr *catalog.Manager, dataset string) (schema, row string) {
	t.Helper()
	res, err := mgr.ScanDataset(t.Context(), "default__mro", dataset, "main", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(res.Schema, func(a, b engine.DatasetSchemaField) int { return strings.Compare(a.Name, b.Name) })
	at := slices.IndexFunc(res.Rows, func(row map[string]any) bool { return row["id"] == "a" })
	var columns, values []string
	for _, f := range res.Schema {
		columns = append(columns, f.Name+":"+f.Type)
		if at >= 0 {
			values = append(values, fmt.Sprintf("%#v", res.Rows[at][f.Name]))
		}
	}
	return strings.Join(columns, " "), strings.Join(values, " ")
}

// The first run often finds no rows, or none with a value in some column. The dataset must take the numbers of later
// runs as numbers all the same.
func TestDatasetsHaveTheTypesOfTheResultLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_DB_DSN not set")
	}
	mgr, db := openCatalog(t), openSQL(t, "pgx", dsn)
	eng := &engine.Engine{Iceberg: mgr, Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn}}
	const table = "staging.column_types_check"
	drop := `DROP TABLE IF EXISTS ` + table
	t.Cleanup(func() { execSQL(t, db, drop) })
	execSQL(t, db, `CREATE SCHEMA IF NOT EXISTS staging`)

	const (
		schema = "at:string big:long day:string free:double id:string ok:boolean price:double ratio:double small:long total:double twice:long"
		values = `"2026-01-02T03:04:05.5Z" 10 "2026-01-02T00:00:00Z" 0.25 "a" true 9.5 0.5 9 19.5 18`
	)
	sums := engine.PipelineNode{ID: "sums", Kind: engine.NodeSQL, Config: engine.NodeConfig{SQL: "SELECT *, small * 2 AS twice, big + price AS total FROM src"}}
	rules := engine.PipelineNode{ID: "rules", Kind: engine.NodeExpectations, Config: engine.NodeConfig{Rules: []engine.QualityRule{{Name: "has_id", Kind: "NOT_NULL", Field: "id", Severity: "QUARANTINE"}}}}
	for name, first := range map[string]string{
		"values": `INSERT INTO ` + table + ` VALUES ('first', 1, 1, 1.5, 1.5, 1.5, false, '2026-01-01', '2026-01-01')`,
		"nulls":  `INSERT INTO ` + table + ` VALUES ('first')`,
		"none":   `SELECT 1`,
	} {
		for through, between := range map[string][]engine.PipelineNode{"sql": {sums}, "rules": {rules, {ID: "sums", Kind: engine.NodeSQL, Config: engine.NodeConfig{SQL: strings.Replace(sums.Config.SQL, "FROM src", "FROM rules", 1)}}}, "both": {sums, rules}} {
			t.Run(name+" "+through, func(t *testing.T) {
				execSQL(t, db, drop, `CREATE TABLE `+table+` (id text, small int, big bigint, price numeric(14,2), free numeric, ratio double precision, ok boolean, day date, at timestamptz)`, first)
				dataset := "types_" + name + "_" + through
				run := datasetPipeline(t, eng, engine.JobRequest{}, engine.NodeConfig{SourceKind: "PG_TABLE", TableName: table}, engine.NodeConfig{DatasetName: dataset}, between...)
				// Another pipeline reads the dataset right after the first run.
				follow := datasetPipeline(t, eng, engine.JobRequest{}, engine.NodeConfig{SourceKind: "ICEBERG_DATASET", DatasetName: dataset}, engine.NodeConfig{DatasetName: dataset + "_copy"})
				run()
				follow()
				execSQL(t, db, `INSERT INTO `+table+` VALUES ('a', 9, 10, 9.5, 0.25, 0.5, true, '2026-01-02', '2026-01-02 03:04:05.5+00')`)
				run()
				follow()
				for _, d := range []string{dataset, dataset + "_copy"} {
					if gotSchema, gotValues := describe(t, mgr, d); gotSchema != schema || gotValues != values {
						t.Errorf("%s:\n got %s\n     %s\nwant %s\n     %s", d, gotSchema, gotValues, schema, values)
					}
				}
			})
		}
	}

	t.Run("new column", func(t *testing.T) {
		execSQL(t, db, drop, `CREATE TABLE `+table+` (id text)`, `INSERT INTO `+table+` VALUES ('a')`)
		run := datasetPipeline(t, eng, engine.JobRequest{}, engine.NodeConfig{SourceKind: "PG_TABLE", TableName: table}, engine.NodeConfig{DatasetName: "types_added", SchemaEvolution: "ADD_COLUMNS", DatasetWriteMode: "OVERWRITE"})
		run()
		execSQL(t, db, `ALTER TABLE `+table+` ADD COLUMN price numeric(14,2)`)
		run()
		execSQL(t, db, `UPDATE `+table+` SET price = 9.5`)
		run()
		if schema, values := describe(t, mgr, "types_added"); schema != "id:string price:double" || values != `"a" 9.5` {
			t.Errorf("dataset = %s, row %s", schema, values)
		}
	})
}

// An empty answer of a REST source does not even name the columns.
func TestDatasetsWaitForTheColumnsOfTheSourceLive(t *testing.T) {
	mgr := openCatalog(t)
	s := newRESTSource(t)
	run := datasetPipeline(t, &engine.Engine{Iceberg: mgr, Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2}}, engine.JobRequest{
		Connectors: map[string]engine.ConnectorSecret{"erp": {Name: "erp", DeploymentAddress: true, Kind: "rest", BaseURL: s.URL}},
	}, engine.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: "/orders"}, engine.NodeConfig{DatasetName: "types_rest", DatasetWriteMode: "OVERWRITE"})
	if first := run(); first.Status != "SUCCEEDED" || len(first.IcebergCommits) != 0 {
		t.Errorf("first run = %s with commits %v; want none", first.Status, first.IcebergCommits)
	}
	var apiErr *engine.APIError
	if _, err := mgr.ScanDataset(t.Context(), "default__mro", "types_rest", "main", 0, 0); !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("dataset without columns: %v; want DATASET_NOT_FOUND", err)
	}
	s.add(entry{"a", "9"})
	run()
	if schema, values := describe(t, mgr, "types_rest"); schema != "at:long id:string" || values != `9 "a"` {
		t.Errorf("dataset = %s, row %s", schema, values)
	}
	s.rows = nil
	if last := run(); len(last.IcebergCommits) != 1 {
		t.Errorf("commits = %v; want one that empties the dataset", last.IcebergCommits)
	}
	if schema, values := describe(t, mgr, "types_rest"); values != "" || schema != "at:long id:string" {
		t.Errorf("dataset = %s, row %s; want no rows and the same columns", schema, values)
	}
}
