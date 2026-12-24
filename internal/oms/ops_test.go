package oms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

type fakeRow struct {
	vals []any
	err  error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.vals) {
		return fmt.Errorf("scan dest count %d != vals %d", len(dest), len(r.vals))
	}
	for i := range dest {
		if err := assignScan(dest[i], r.vals[i]); err != nil {
			return err
		}
	}
	return nil
}

func assignScan(dst, val any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return errors.New("dest must be non-nil pointer")
	}
	elem := rv.Elem()
	if val == nil {
		elem.Set(reflect.Zero(elem.Type()))
		return nil
	}
	vv := reflect.ValueOf(val)
	if elem.Kind() == reflect.Ptr && vv.Kind() != reflect.Ptr {
		ptr := reflect.New(elem.Type().Elem())
		ptr.Elem().Set(vv.Convert(elem.Type().Elem()))
		elem.Set(ptr)
		return nil
	}
	elem.Set(vv.Convert(elem.Type()))
	return nil
}

type fakeRows struct {
	rows [][]any
	idx  int
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }
func (r *fakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRows) Scan(dest ...any) error {
	return fakeRow{vals: r.rows[r.idx-1]}.Scan(dest...)
}

type opsFakeDB struct {
	versions map[int64][]byte
	now      time.Time
}

func (d *opsFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (d *opsFakeDB) Begin(context.Context) (pgx.Tx, error)                  { return nil, errors.New("unused") }
func (d *opsFakeDB) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

func (d *opsFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM oms.ontology_version"):
		ver, _ := args[3].(int64)
		raw, ok := d.versions[ver]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{vals: []any{raw}}
	case strings.Contains(sql, "FROM edits.outbox"):
		return fakeRow{vals: []any{int64(120), int64(120)}}
	}
	return fakeRow{err: pgx.ErrNoRows}
}

func (d *opsFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "FROM oms.ontology"):
		return &fakeRows{rows: [][]any{{"default", "mro", "Aviation MRO", false, int64(2), d.now}}}, nil
	case strings.Contains(sql, "FROM indexer.sync_state"):
		return &fakeRows{rows: [][]any{{"object:WorkOrder", d.now, "WO-9", d.now, d.now, nil, []byte(`{"upserted":42}`), int64(2), nil, nil, int64(0), "0/16B3748", "onto_slot_mro_wo"}}}, nil
	case strings.Contains(sql, "FROM automate.dead_letter"):
		return &fakeRows{rows: [][]any{{"RETRYING", int64(2)}, {"PENDING", int64(1)}}}, nil
	case strings.Contains(sql, "FROM authz.sync_cursor"):
		return &fakeRows{rows: [][]any{{"default", int64(115), d.now}}}, nil
	case strings.Contains(sql, "FROM authz.derived_tuple"):
		return &fakeRows{rows: [][]any{{"WorkOrder", int64(30)}}}, nil
	case strings.Contains(sql, "FROM automate.partition_cursor"):
		return &fakeRows{rows: [][]any{{0, int64(118), "worker-1", d.now, d.now}}}, nil
	case strings.Contains(sql, "SELECT status, COUNT(*) FROM automate.run"):
		return &fakeRows{rows: [][]any{{"COMMITTED", int64(8)}, {"FAILED", int64(1)}}}, nil
	case strings.Contains(sql, "FROM edits.action_run WHERE org_id = $1 AND ontology = $2 GROUP BY status"):
		return &fakeRows{rows: [][]any{{"COMMITTED", int64(25)}, {"WRITEBACK_PENDING", int64(2)}}}, nil
	case strings.Contains(sql, "FROM edits.scenario"):
		return &fakeRows{rows: [][]any{{"PENDING_APPROVAL", int64(3)}, {"OPEN", int64(1)}}}, nil
	}
	return &fakeRows{}, nil
}

func TestOntologiesDiscoveryVersionDiffAndOpsStatus(t *testing.T) {
	v1 := &spec.CompiledOntology{
		APIName:     "mro",
		DisplayName: "MRO",
		Version:     1,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "status"},
				Properties: map[string]*spec.Property{
					"id":     {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"status": {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
	}
	v2 := &spec.CompiledOntology{
		APIName:     "mro",
		DisplayName: "MRO",
		Version:     2,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
				},
			},
		},
	}
	b1, _ := json.Marshal(v1)
	b2, _ := json.Marshal(v2)
	db := &opsFakeDB{
		versions: map[int64][]byte{1: b1, 2: b2},
		now:      time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC),
	}
	store := NewStore(db)
	svc := NewService(store)
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, nil)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	getJSON := func(path string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("X-Actor", "alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Ontology discovery endpoint.
	onts := getJSON("/api/v1/ontologies")["ontologies"].([]any)
	if len(onts) != 1 || onts[0].(map[string]any)["apiName"] != "mro" {
		t.Fatalf("ontologies = %v", onts)
	}

	// 2. Version diff & uncovered breaking migration check.
	diff := getJSON("/api/v1/ontologies/mro/versions/2/diff?against=1")
	if diff["baseVersion"] != float64(1) || diff["targetVersion"] != float64(2) {
		t.Fatalf("diff versions = %v", diff)
	}
	uncovered, _ := diff["uncovered"].([]any)
	if len(uncovered) == 0 {
		t.Errorf("dropping WorkOrder.status without dropProperty migration must report uncovered breaking change: %v", diff)
	}

	// 3. Operational health snapshot across Indexer, FGA, Automate, Writebacks, and Scenarios.
	ops := getJSON("/api/v1/ontologies/mro/ops/status")
	if ops["outbox"].(map[string]any)["headId"] != float64(120) {
		t.Errorf("outbox = %v", ops["outbox"])
	}
	fgaCursors := ops["fga"].(map[string]any)["cursors"].([]any)
	if len(fgaCursors) != 1 || fgaCursors[0].(map[string]any)["lag"] != float64(5) {
		t.Errorf("fga cursors = %v", fgaCursors)
	}
	parts := ops["automate"].(map[string]any)["partitions"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["lag"] != float64(2) {
		t.Errorf("automate partitions = %v", parts)
	}
	if ops["scenarios"].(map[string]any)["PENDING_APPROVAL"] != float64(3) {
		t.Errorf("scenarios = %v", ops["scenarios"])
	}
}
