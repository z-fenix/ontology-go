package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/acme/ontology/pipeline-runner/catalog"
	"github.com/acme/ontology/pipeline-runner/engine"
)

// entry is a row of a source. Its value stands as it is written in JSON or SQL.
type entry struct{ id, value string }

// incrementalRuns runs a pipeline again and again, each time from where the last run ended.
type incrementalRuns struct {
	eng      *engine.Engine
	job      engine.JobRequest
	progress *engine.Progress
	written  engine.MaterializeRequest
}

// newRuns returns the runs of a pipeline that reads the column at of a source and writes the rows as objects.
func newRuns(t *testing.T, eng *engine.Engine, job engine.JobRequest, source engine.NodeConfig, between ...engine.PipelineNode) *incrementalRuns {
	t.Helper()
	r := &incrementalRuns{eng: eng, job: job}
	oms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.written = engine.MaterializeRequest{}
		if err := json.NewDecoder(req.Body).Decode(&r.written); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(engine.MaterializeResult{Status: "SUCCEEDED", OutputRows: len(r.written.Rows)})
	}))
	t.Cleanup(oms.Close)
	r.job.RunID, r.job.OrgID, r.job.Ontology, r.job.Mode, r.job.CallbackURL = "run_watermark", "default", "mro", "RUN", oms.URL
	def := engine.PipelineDefinition{ID: "pipe_watermark", APIName: "watermark", WatermarkColumn: "at",
		Nodes: append([]engine.PipelineNode{{ID: "src", Kind: engine.NodeSource, Config: source}}, between...)}
	def.Nodes = append(def.Nodes, engine.PipelineNode{ID: "out", Kind: engine.NodeOutput, Config: engine.NodeConfig{TargetKind: "OBJECT_TYPE", TargetObjectType: "Order"}})
	for i := range def.Nodes[1:] {
		def.Edges = append(def.Edges, engine.PipelineEdge{ID: fmt.Sprint("e", i), Source: def.Nodes[i].ID, Target: def.Nodes[i+1].ID})
	}
	r.job.Definition = def
	return r
}

// run returns the ids of the rows that a run read.
func (r *incrementalRuns) run() (string, error) {
	job := r.job
	job.Progress = r.progress
	res, err := r.eng.Execute(context.Background(), job)
	if err != nil {
		return "", err
	}
	if res.Run.Status != "SUCCEEDED" {
		return "", fmt.Errorf("run = %s: %s", res.Run.Status, res.Run.ErrorMessage)
	}
	r.job.Definition.WatermarkValue, r.progress = res.Run.WatermarkAfter, res.Progress
	var ids []string
	for _, row := range r.written.Rows {
		ids = append(ids, fmt.Sprint(row["id"]))
	}
	slices.Sort(ids)
	return strings.Join(ids, " "), nil
}

func (r *incrementalRuns) want(t *testing.T, when, want string) {
	t.Helper()
	before := r.job.Definition.WatermarkValue
	got, err := r.run()
	if err != nil {
		t.Fatalf("%s, after %q: %v", when, before, err)
	}
	if got != want {
		t.Errorf("%s, after %q: read %q; want %q", when, before, got, want)
	}
}

// everyRowOnce adds the entries, which are in the order of their values, to a source one after the other, and at last
// one with the highest value once more. A run after each must read the new one only.
func everyRowOnce(t *testing.T, entries []entry, add func(entry), runs *incrementalRuns) {
	t.Helper()
	for _, e := range append(entries, entry{"same", entries[len(entries)-1].value}) {
		add(e)
		runs.want(t, "with a new row", e.id)
	}
	runs.want(t, "without a new row", "")
}

// lateRows are values of one type: the first row, one that arrives late, one that is too late, and one that comes next.
type lateRows struct{ lookback, first, late, tooLate, next string }

func (l lateRows) check(t *testing.T, add func(entry), runs *incrementalRuns) {
	t.Helper()
	runs.job.Definition.WatermarkLookback = l.lookback
	add(entry{"first", l.first})
	runs.want(t, "at first", "first")
	add(entry{"late", l.late})
	add(entry{"too late", l.tooLate})
	runs.want(t, "with a late row", "late")
	runs.want(t, "without a new row", "")
	add(entry{"next", l.next})
	add(entry{"later", l.first})
	runs.want(t, "with a new and a late row", "later next")
	runs.want(t, "without a new row", "")
}

func inOrder(values ...string) []entry {
	var out []entry
	for i, v := range values {
		out = append(out, entry{fmt.Sprintf("r%d", i), v})
	}
	return out
}

// restSource serves the rows as JSON, and also as a transform that returns its input.
type restSource struct {
	*httptest.Server
	rows []string
}

func newRESTSource(t *testing.T) *restSource {
	s := &restSource{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/transforms/") {
			var body struct {
				Rows json.RawMessage `json:"rows"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			fmt.Fprintf(w, `{"rows": %s}`, body.Rows)
			return
		}
		fmt.Fprintf(w, `[%s]`, strings.Join(s.rows, ","))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *restSource) add(e entry) {
	s.rows = append(s.rows, fmt.Sprintf(`{"id": %q, "at": %s}`, e.id, e.value))
}

func (s *restSource) runs(t *testing.T, between ...engine.PipelineNode) *incrementalRuns {
	return newRuns(t, &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2}}, engine.JobRequest{
		Connectors:    map[string]engine.ConnectorSecret{"erp": {Name: "erp", DeploymentAddress: true, Kind: "rest", BaseURL: s.URL}},
		PythonTargets: map[string]engine.PythonTarget{"py": {RuntimeName: "py", BaseURL: s.URL}},
	}, engine.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: "/orders"}, between...)
}

var transform = engine.PipelineNode{ID: "py", Kind: engine.NodePython, Config: engine.NodeConfig{RuntimeName: "py", FunctionRef: "same"}}

func TestIncrementalRESTSourcesReadEveryRowOnce(t *testing.T) {
	for name, tc := range map[string][]entry{
		"integers":             inOrder("-3", "8", "9", "10", "11", "100", "1000"),
		"integers, then other": inOrder("9", "10", "10.5", "11", "100.25"),
		"times":                inOrder(`"2026-01-01T00:00:00Z"`, `"2026-01-01T00:00:00.5Z"`, `"2026-01-01T02:00:01+02:00"`, `"2026-01-01T00:00:01.25Z"`, `"2026-01-01T01:00:00Z"`),
		"dates":                inOrder(`"2025-12-31"`, `"2026-01-01"`, `"2026-01-10"`),
		"text":                 inOrder(`"A"`, `"A "`, `"A-10"`, `"A-9"`, `"B-1"`, `"a-1"`, `"é"`),
	} {
		for via, between := range map[string][]engine.PipelineNode{"": nil, " through PYTHON": {transform}} {
			t.Run(name+via, func(t *testing.T) {
				s := newRESTSource(t)
				everyRowOnce(t, tc, s.add, s.runs(t, between...))
			})
		}
	}
}

func TestLateRowsOfRESTSourcesAreReadOnce(t *testing.T) {
	for name, tc := range map[string]lateRows{
		"integers": {"5", "10", "7", "4", "11"},
		"numbers":  {"0.5", "10", "9.5", "9.25", "10.25"},
		"times":    {"2h", `"2026-01-01T10:00:00Z"`, `"2026-01-01T08:00:00Z"`, `"2026-01-01T07:59:59Z"`, `"2026-01-01T10:30:00Z"`},
		"dates":    {"2d", `"2026-01-10"`, `"2026-01-08"`, `"2026-01-07"`, `"2026-01-11"`},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRESTSource(t)
			tc.check(t, s.add, s.runs(t))
		})
	}
}

// A column that some rows lack, or an answer without rows, must not make rows look new.
func TestRowsStayKnownWhenTheAnswerChangesItsShape(t *testing.T) {
	s := newRESTSource(t)
	runs := s.runs(t)
	s.rows = []string{`{"id": "a", "at": 9}`, `{"id": "b", "at": 9, "price": 5}`}
	runs.want(t, "at first", "a b")
	s.rows = append(s.rows, `{"note": "new column", "id": "c", "at": 9, "price": 5.5}`)
	runs.want(t, "with a new column", "c")
	rows := s.rows
	s.rows = nil
	runs.want(t, "without an answer", "")
	s.rows = rows
	runs.want(t, "with the answer back", "")
	s.rows[0] = `{"id": "a", "at": 9, "price": 1}`
	runs.want(t, "with a changed row", "a")
}

func TestAnEnlargedLookbackIsReadOnceInFull(t *testing.T) {
	s := newRESTSource(t)
	runs := s.runs(t)
	for _, seq := range []string{"3", "8", "10"} {
		s.add(entry{"r" + seq, seq})
	}
	runs.job.Definition.WatermarkValue = "8" // set by hand, so what lies up to it counts as read
	runs.want(t, "from 8", "r10")
	runs.job.Definition.WatermarkLookback = "5"
	runs.want(t, "with a look-back", "r10 r8")
	runs.want(t, "without a new row", "")
	runs.job.Definition.WatermarkLookback = "2"
	runs.want(t, "with a smaller look-back", "")
	runs.job.Definition.WatermarkLookback = ""
	s.add(entry{"r9", "9"})
	s.add(entry{"again", "10"})
	runs.want(t, "without a look-back", "again")
}

// Rows that are dropped or rejected on the way were read as well.
func TestTheWatermarkPassesRowsThatAreNotWritten(t *testing.T) {
	filter := engine.PipelineNode{ID: "cheap", Kind: engine.NodeFilter, Config: engine.NodeConfig{Field: "id", Op: "neq", Value: "dropped"}}
	rules := engine.PipelineNode{ID: "rules", Kind: engine.NodeExpectations, Config: engine.NodeConfig{
		Rules: []engine.QualityRule{{Name: "not_bad", Kind: "ENUM", Field: "id", AllowedValues: []string{"good"}, Severity: "QUARANTINE"}}}}
	for name, node := range map[string]engine.PipelineNode{"FILTER": filter, "EXPECTATIONS": rules} {
		t.Run(name, func(t *testing.T) {
			s := newRESTSource(t)
			runs := s.runs(t, node)
			s.add(entry{"good", "9"})
			s.add(entry{"dropped", "10"})
			runs.want(t, "at first", "good")
			if got := runs.job.Definition.WatermarkValue; got != "10" {
				t.Errorf("watermark = %q; want 10", got)
			}
		})
	}
}

// Totals are taken of all rows, so the watermark must not limit the next run to the new ones.
func TestTheWatermarkStaysWhenTheResultHasNoSuchColumn(t *testing.T) {
	s := newRESTSource(t)
	runs := s.runs(t, engine.PipelineNode{ID: "total", Kind: engine.NodeSQL, Config: engine.NodeConfig{SQL: "SELECT count(*) AS id FROM src"}})
	s.add(entry{"a", "9"})
	runs.want(t, "at first", "1")
	s.add(entry{"b", "10"})
	runs.want(t, "with a new row", "2")
	if got := runs.job.Definition.WatermarkValue; got != "" {
		t.Errorf("watermark = %q", got)
	}
}

// Of several versions of an object, the newest is written last.
func TestRowsForObjectsComeOldestFirst(t *testing.T) {
	for _, lookback := range []string{"", "50"} {
		s := newRESTSource(t)
		runs := s.runs(t)
		runs.job.Definition.WatermarkLookback = lookback
		s.add(entry{"v100", "100"})
		s.add(entry{"v9", "9"})
		s.add(entry{"v70.5", "70.5"})
		runs.want(t, "at first", "v100 v70.5 v9")
		var ids []string
		for _, row := range runs.written.Rows {
			ids = append(ids, fmt.Sprint(row["id"]))
		}
		if !slices.Equal(ids, []string{"v9", "v70.5", "v100"}) {
			t.Errorf("rows = %q", ids)
		}
		values, typ := strings.Join(runs.written.RowWatermarks, " "), runs.written.WatermarkType
		if lookback == "" && values+typ != "" || lookback != "" && (values != "9.0 70.5 100.0" || typ != "numeric") {
			t.Errorf("look-back %q: values = %q of type %q", lookback, values, typ)
		}
	}
}

func TestWatermarksFitTheColumnOrAreRefused(t *testing.T) {
	s := newRESTSource(t)
	from := func(watermark, lookback string) (*incrementalRuns, error) {
		runs := s.runs(t)
		runs.job.Definition.WatermarkValue, runs.job.Definition.WatermarkLookback = watermark, lookback
		_, err := runs.run()
		return runs, err
	}
	if runs, err := from("9", "24h"); err != nil || runs.job.Definition.WatermarkValue != "9" {
		t.Errorf("a source without rows, and so without columns: watermark %q, %v", runs.job.Definition.WatermarkValue, err)
	}
	s.add(entry{"r9", "9"})
	s.add(entry{"r10", "10"})
	for watermark, want := range map[string]string{"9": "10", "9.5": "10", "10.0": "10.0", "11": "11"} {
		if runs, err := from(watermark, ""); err != nil || runs.job.Definition.WatermarkValue != want {
			t.Errorf("after %q: watermark %q, %v; want %q", watermark, runs.job.Definition.WatermarkValue, err, want)
		}
	}
	for _, tc := range []struct{ watermark, lookback, code string }{
		{"WO-7", "", "WATERMARK_TYPE_MISMATCH"},
		{"2026-01-01", "", "WATERMARK_TYPE_MISMATCH"},
		{"9' OR true --", "", "WATERMARK_TYPE_MISMATCH"},
		{"9", "24h", "INVALID_WATERMARK_LOOKBACK"},
		{"", "24h", "INVALID_WATERMARK_LOOKBACK"}, // already on the first run
		{"9", "soon", "INVALID_WATERMARK_LOOKBACK"},
	} {
		_, err := from(tc.watermark, tc.lookback)
		var apiErr *engine.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != tc.code {
			t.Errorf("after %q with look-back %q: %v; want %s", tc.watermark, tc.lookback, err, tc.code)
		}
	}
}

// Each row is one value of its type; the next is higher.
var databaseValues = map[string][]string{
	"integer":          {"-3", "8", "9", "10", "11", "100", "1000"},
	"bigint":           {"9", "10", "9007199254740993", "9007199254740994"},
	"numeric(14,2)":    {"-1.5", "9.5", "10.25", "100"},
	"double precision": {"0.0000001", "0.1", "0.3", "9.5", "10", "1e20"},
	"date":             {"'2025-12-31'", "'2026-01-01'", "'2026-01-10'"},
	"varchar(10)":      {"'10'", "'9'", "'B'", "'a'", "'b'"},
}

var lateDatabaseRows = map[string]lateRows{
	"integer":          {"5", "10", "5", "4", "11"},
	"numeric(14,2)":    {"0.5", "10", "9.5", "9.49", "10.25"},
	"double precision": {"0.5", "10", "9.5", "9.25", "10.25"},
	"date":             {"2d", "'2026-01-10'", "'2026-01-08'", "'2026-01-07'", "'2026-01-11'"},
}

func TestIncrementalPostgresSourcesReadEveryRowOnceLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_DB_DSN not set")
	}
	db := openSQL(t, "pgx", dsn)
	execSQL(t, db, `CREATE SCHEMA IF NOT EXISTS staging`, `DROP TABLE IF EXISTS staging.watermark_check`, `DROP TYPE IF EXISTS staging.watermark_level`,
		`CREATE TYPE staging.watermark_level AS ENUM ('low', 'high', 'extra')`)
	t.Cleanup(func() {
		execSQL(t, db, `DROP TABLE IF EXISTS staging.watermark_check`, `DROP TYPE staging.watermark_level`)
	})
	table := func(t *testing.T, typ string) *incrementalRuns {
		execSQL(t, db, `DROP TABLE IF EXISTS staging.watermark_check`, `CREATE TABLE staging.watermark_check (id text, at `+typ+`)`)
		return newRuns(t, &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn}},
			engine.JobRequest{}, engine.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.watermark_check"})
	}
	add := func(e entry) {
		execSQL(t, db, fmt.Sprintf(`INSERT INTO staging.watermark_check VALUES ('%s', %s)`, e.id, e.value))
	}
	check := func(typ string, values []string) {
		t.Run(typ, func(t *testing.T) { everyRowOnce(t, inOrder(values...), add, table(t, typ)) })
	}
	for typ, values := range databaseValues {
		check(typ, values)
	}
	for typ, rows := range lateDatabaseRows {
		t.Run("late "+typ, func(t *testing.T) { rows.check(t, add, table(t, typ)) })
	}
	check("numeric", []string{"9.5", "10.25", "100.125"})
	check("real", []string{"0.1", "0.3", "9.5", "10"})
	check("uuid", []string{"'00000000-0000-0000-0000-000000000009'", "'00000000-0000-0000-0000-00000000000a'"})
	check("staging.watermark_level", []string{"'extra'", "'high'", "'low'"}) // by name
	check("timestamp", []string{"'2026-01-01 00:00'", "'2026-01-01 00:00:00.5'", "'2026-01-01 00:00:01'"})

	// When summer time ends, 02:30+02 comes before 02:10+01. The time zone of the service may also change.
	changes := []string{"'2026-10-25T00:30Z'", "'2026-10-25T00:30:00.25Z'", "'2026-10-25T01:10Z'", "'2026-10-25T02:00Z'", "'2026-10-25T03:00Z'"}
	for _, zones := range [][]string{{"UTC"}, {"Europe/Berlin"}, {"UTC", "Asia/Kolkata", "America/New_York"}} {
		t.Run("timestamptz in "+strings.Join(zones, ", "), func(t *testing.T) {
			var added int
			nextZone := func(e entry) {
				t.Setenv("TZ", zones[added%len(zones)])
				added++
				add(e)
			}
			runs := table(t, "timestamptz")
			everyRowOnce(t, inOrder(changes...), nextZone, runs)
			if got := runs.job.Definition.WatermarkValue; zones[0] == "Europe/Berlin" && got != "2026-10-25 04:00:00+01" {
				t.Errorf("watermark = %q; the time zone had no effect", got)
			}
			// An hour before 02:30+01, it was 02:30+02.
			lateRows{"1h", "'2026-10-25T01:30Z'", "'2026-10-25T00:30Z'", "'2026-10-25T00:29Z'", "'2026-10-25T01:31Z'"}.check(t, nextZone, table(t, "timestamptz"))
		})
	}
}

func TestIncrementalMySQLSourcesReadEveryRowOnceLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_TEST_MYSQL_ADDRESS")
	if dsn == "" {
		t.Skip("ONTO_TEST_MYSQL_ADDRESS not set")
	}
	db := openSQL(t, "duckdb", "")
	db.SetMaxOpenConns(1)
	execSQL(t, db, `SET extension_directory = '`+os.Getenv("ONTO_DUCKDB_EXTENSION_DIR")+`'`, `LOAD mysql`, `ATTACH '`+dsn+`' AS source (TYPE mysql)`)
	mysql := func(statement string) {
		t.Helper()
		execSQL(t, db, fmt.Sprintf(`CALL mysql_execute('source', '%s')`, strings.ReplaceAll(statement, "'", "''")))
	}
	t.Cleanup(func() { mysql(`DROP TABLE IF EXISTS watermark_check`) })
	eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR")}}
	add := func(e entry) { mysql(fmt.Sprintf(`INSERT INTO watermark_check VALUES ('%s', %s)`, e.id, e.value)) }
	table := func(t *testing.T, typ string) *incrementalRuns {
		mysql(`DROP TABLE IF EXISTS watermark_check`)
		mysql(`CREATE TABLE watermark_check (id varchar(10), at ` + typ + `)`)
		return newRuns(t, eng, engine.JobRequest{Connectors: map[string]engine.ConnectorSecret{"erp": {Name: "erp", DeploymentAddress: true, Kind: "mysql", DSN: dsn}}},
			engine.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: "watermark_check"})
	}
	check := func(typ string, values []string) {
		t.Run(typ, func(t *testing.T) { everyRowOnce(t, inOrder(values...), add, table(t, typ)) })
	}
	for typ, values := range databaseValues {
		check(typ, values)
	}
	for typ, rows := range lateDatabaseRows {
		t.Run("late "+typ, func(t *testing.T) { rows.check(t, add, table(t, typ)) })
	}
	check("bigint unsigned", []string{"9", "10", "18446744073709551614", "18446744073709551615"})
	check("datetime(6)", []string{"'2026-01-01 00:00:00'", "'2026-01-01 00:00:00.5'", "'2026-01-01 00:00:01'"})
	check("timestamp", []string{"'2026-10-25 00:30:00'", "'2026-10-25 01:10:00'", "'2026-10-25 02:00:00'"})
}

func TestIncrementalFilesReadEveryRowOnceLive(t *testing.T) {
	needExtensions(t)
	endpoint := os.Getenv("ONTO_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("ONTO_S3_ENDPOINT not set")
	}
	sec := engine.ConnectorSecret{Name: "erp", DeploymentAddress: true, Kind: "s3_parquet", S3Endpoint: endpoint, S3Bucket: "watermark-check", S3PathStyle: true,
		S3AccessKey: os.Getenv("ONTO_S3_ACCESS_KEY"), S3SecretKey: os.Getenv("ONTO_S3_SECRET_KEY")}
	createBucket(t, catalog.Config{S3Endpoint: endpoint, S3Region: "us-east-1", S3Bucket: sec.S3Bucket, S3AccessKey: sec.S3AccessKey, S3SecretKey: sec.S3SecretKey})
	client := s3.New(s3.Options{BaseEndpoint: aws.String(endpoint), Region: "us-east-1", UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(sec.S3AccessKey, sec.S3SecretKey, "")})
	eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR")}}
	add := func(files map[string]string, name string) func(entry) {
		return func(e entry) {
			if files[name] == "" {
				files[name] = "id,at\n"
			}
			files[name] += e.id + "," + e.value + "\n"
			if _, err := client.PutObject(t.Context(), &s3.PutObjectInput{Bucket: &sec.S3Bucket, Key: aws.String(name), Body: strings.NewReader(files[name])}); err != nil {
				t.Fatal(err)
			}
		}
	}
	runs := func(name string) *incrementalRuns {
		return newRuns(t, eng, engine.JobRequest{Connectors: map[string]engine.ConnectorSecret{"erp": sec}},
			engine.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: name})
	}
	files := map[string]string{}
	everyRowOnce(t, inOrder("9", "10", "10.5", "100"), add(files, "orders.csv"), runs("orders.csv"))
	lateRows{"5", "10", "5", "4", "10.5"}.check(t, add(files, "late.csv"), runs("late.csv"))
}

// A row that is written to one source while the next one is read must not fall below the watermark unread.
func TestSourcesOfThePlatformAreReadInOneSnapshotLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_DB_DSN not set")
	}
	db := openSQL(t, "pgx", dsn)
	drop := []string{`DROP VIEW IF EXISTS staging.snapshot_slow`, `DROP TABLE IF EXISTS staging.snapshot_first`, `DROP TABLE IF EXISTS staging.snapshot_second`}
	execSQL(t, db, drop...)
	t.Cleanup(func() { execSQL(t, db, drop...) })
	execSQL(t, db, `CREATE SCHEMA IF NOT EXISTS staging`,
		`CREATE TABLE staging.snapshot_first (id text, at int)`, `INSERT INTO staging.snapshot_first VALUES ('a1', 1)`,
		`CREATE TABLE staging.snapshot_second (id text, at int)`, `INSERT INTO staging.snapshot_second VALUES ('b2', 2)`,
		`CREATE VIEW staging.snapshot_slow AS SELECT f.* FROM staging.snapshot_first AS f, (SELECT pg_sleep(3)) AS snapshot_check`)

	runs := newRuns(t, &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn}},
		engine.JobRequest{}, engine.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.snapshot_slow"},
		engine.PipelineNode{ID: "both", Kind: engine.NodeUnion})
	def := &runs.job.Definition
	def.Nodes = append(def.Nodes, engine.PipelineNode{ID: "src2", Kind: engine.NodeSource, Config: engine.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.snapshot_second"}})
	def.Edges = append(def.Edges, engine.PipelineEdge{ID: "second", Source: "src2", Target: "both"})

	inserted := make(chan error, 1)
	go func() {
		inserted <- func() error {
			for range 200 {
				var reading bool
				if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND wait_event = 'PgSleep')`).Scan(&reading); err != nil {
					return err
				}
				if reading {
					_, err := db.Exec(`INSERT INTO staging.snapshot_first VALUES ('a3', 3); INSERT INTO staging.snapshot_second VALUES ('b4', 4)`)
					return err
				}
				time.Sleep(20 * time.Millisecond)
			}
			return errors.New("the first source was never read")
		}()
	}()
	runs.want(t, "while rows are written", "a1 b2")
	if err := <-inserted; err != nil {
		t.Fatal(err)
	}
	runs.want(t, "after that", "a3 b4")
	runs.want(t, "without a new row", "")
}
