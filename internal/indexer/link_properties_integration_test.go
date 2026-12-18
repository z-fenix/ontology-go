//go:build integration

package indexer

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// mapLinkColumns makes the example link read its edge properties from columns of the join table.
func mapLinkColumns(ont *spec.CompiledOntology) *spec.LinkType {
	lt := ont.LinkTypes["aircraftParts"]
	lt.JoinTable.ColumnMapping = map[string]string{"quantity": "qty", "installPosition": "pos", "unitCost": "cost"}
	return lt
}

// linkRows describes the stored links, one per line, NULL as "-".
func linkRows(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(t.Context(), `
SELECT COALESCE(string_agg(concat_ws(' ', from_pk, to_pk, COALESCE(quantity::text, '-'), COALESCE(install_position, '-'), COALESCE(unit_cost::text, '-'),
  _source, CASE WHEN _deleted THEN 'deleted' END), E'\n' ORDER BY from_pk, to_pk), '')
FROM obj.mro__link_aircraft_parts`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func syncLinks(t *testing.T, ix *Indexer, ont *spec.CompiledOntology) objstore.SyncStats {
	t.Helper()
	res, err := ix.SyncLinkType(t.Context(), ont, "aircraftParts")
	if err != nil {
		t.Fatal(err)
	}
	return res.Stats
}

func wantLinks(t *testing.T, pool *pgxpool.Pool, when string, want ...string) {
	t.Helper()
	if got := linkRows(t, pool); got != strings.Join(want, "\n") {
		t.Fatalf("%s:\n%s\nwant:\n%s", when, got, strings.Join(want, "\n"))
	}
}

func TestLinkPropertiesFollowTheSourceUntilEdited(t *testing.T) {
	_, pool, ont, ix := setup(t)
	mapLinkColumns(ont)
	exec(t, pool, `ALTER TABLE public.aircraft_parts ADD qty int, ADD pos text, ADD cost numeric(12,2)`)
	exec(t, pool, `INSERT INTO public.aircraft VALUES ('B-1','A320','ACTIVE',1,'SIN')`)
	exec(t, pool, `INSERT INTO public.parts VALUES ('P-1','PN','d',1), ('P-2','PN','d',1), ('P-3','PN','d',1), ('P-4','PN','d',1)`)
	for _, typ := range []string{"Aircraft", "Part"} {
		if _, err := ix.SyncObjectType(t.Context(), ont, typ, false); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, pool, `INSERT INTO public.aircraft_parts VALUES ('B-1','P-1',1,'LEFT',10.5), ('B-1','P-2',2,'RIGHT',20), ('B-1','P-3',3,NULL,NULL)`)
	if st := syncLinks(t, ix, ont); st.Inserted != 3 {
		t.Fatalf("first sync = %+v", st)
	}
	wantLinks(t, pool, "first sync",
		"B-1 P-1 1 LEFT 10.50 DATASOURCE", "B-1 P-2 2 RIGHT 20.00 DATASOURCE", "B-1 P-3 3 - - DATASOURCE")
	if st := syncLinks(t, ix, ont); st.Unchanged != 3 || st.Inserted+st.Updated+st.Deleted != 0 {
		t.Fatalf("a sync without changes = %+v", st)
	}

	link := func(op objstore.EditOp, part string, changes map[string]any) {
		t.Helper()
		userEdit(t, pool, ix, ont, objstore.Edit{Op: op, LinkType: "aircraftParts", Changes: changes,
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-1"}, Target: objstore.ObjectRef{Type: "Part", PK: part}})
	}
	link(objstore.OpUpdateLink, "P-1", map[string]any{"quantity": int64(9)})
	link(objstore.OpUnlink, "P-2", nil)
	link(objstore.OpLink, "P-4", map[string]any{"installPosition": "TAIL"})
	exec(t, pool, `UPDATE public.aircraft_parts SET qty = qty + 100, pos = 'NOSE', cost = 99`)
	if st := syncLinks(t, ix, ont); st.Updated != 2 || st.Inserted != 0 || st.Deleted != 0 {
		t.Fatalf("sync after edits = %+v", st)
	}
	wantLinks(t, pool, "the edited quantity stays, the removed link stays removed, the rest follows the source",
		"B-1 P-1 9 NOSE 99.00 EDIT", "B-1 P-2 2 RIGHT 20.00 EDIT deleted", "B-1 P-3 103 NOSE 99.00 DATASOURCE", "B-1 P-4 - TAIL - EDIT")

	// The source starts to list the link that a user created.
	exec(t, pool, `INSERT INTO public.aircraft_parts VALUES ('B-1','P-4',4,'NOSE',4)`)
	exec(t, pool, `DELETE FROM public.aircraft_parts WHERE part_sn IN ('P-1', 'P-3')`)
	if st := syncLinks(t, ix, ont); st.Updated != 1 || st.Deleted != 1 {
		t.Fatalf("sync after source changes = %+v", st)
	}
	wantLinks(t, pool, "only links of the source disappear with it",
		"B-1 P-1 9 NOSE 99.00 EDIT", "B-1 P-2 2 RIGHT 20.00 EDIT deleted", "B-1 P-3 103 NOSE 99.00 DATASOURCE deleted", "B-1 P-4 4 TAIL 4.00 EDIT")

	// Linking again starts a new link: what was edited on the removed one no longer counts.
	link(objstore.OpUnlink, "P-1", nil)
	link(objstore.OpLink, "P-1", nil)
	exec(t, pool, `INSERT INTO public.aircraft_parts VALUES ('B-1','P-1',5,'LEFT',5)`)
	syncLinks(t, ix, ont)
	if got := strings.Split(linkRows(t, pool), "\n")[0]; got != "B-1 P-1 5 LEFT 5.00 EDIT" {
		t.Fatalf("after linking again: %s", got)
	}
}

func TestLinkWithSeveralSourceRowsIsStable(t *testing.T) {
	_, pool, ont, ix := setup(t)
	mapLinkColumns(ont)
	exec(t, pool, `ALTER TABLE public.aircraft_parts ADD qty int, ADD pos text, ADD cost numeric(12,2)`)
	exec(t, pool, `INSERT INTO public.aircraft_parts VALUES ('B-1','P-1',1,'LEFT',1), ('B-1','P-1',2,'RIGHT',2)`)
	syncLinks(t, ix, ont)
	first := "B-1 P-1 1 LEFT 1.00 DATASOURCE"
	wantLinks(t, pool, "first sync", first)
	exec(t, pool, `DELETE FROM public.aircraft_parts WHERE qty = 1`)
	exec(t, pool, `INSERT INTO public.aircraft_parts VALUES ('B-1','P-1',1,'LEFT',1)`)
	if st := syncLinks(t, ix, ont); st.Updated != 0 || linkRows(t, pool) != first {
		t.Fatalf("stats = %+v, links = %s", st, linkRows(t, pool))
	}
}

func TestLinkPropertiesOfEveryType(t *testing.T) {
	_, pool, ont, ix := setup(t)
	lt := mapLinkColumns(ont)
	add := func(name string, typ spec.TypeRef) {
		lt.Properties[name] = &spec.Property{APIName: name, Type: typ}
		lt.PropertyOrder = append(lt.PropertyOrder, name)
		lt.JoinTable.ColumnMapping[name] = strings.ToLower(name)
	}
	add("serial", spec.TypeRef{Base: spec.TLong})
	add("weight", spec.TypeRef{Base: spec.TDouble})
	add("critical", spec.TypeRef{Base: spec.TBoolean})
	add("fitted", spec.TypeRef{Base: spec.TDate})
	add("seen", spec.TypeRef{Base: spec.TTimestamp})
	add("token", spec.TypeRef{Base: spec.TUUID})
	add("place", spec.TypeRef{Base: spec.TGeoPoint})
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ddl {
		exec(t, pool, s)
	}
	exec(t, pool, `ALTER TABLE public.aircraft_parts ADD qty int, ADD pos text, ADD cost numeric(12,2), ADD serial bigint, ADD weight float8,
  ADD critical bool, ADD fitted date, ADD seen timestamptz, ADD token uuid, ADD place text`)
	exec(t, pool, `INSERT INTO public.aircraft_parts VALUES ('B-1','P-1',1,'it''s "left"',1.5, 9007199254740993, 0.1, true, '2026-02-28',
  '2026-03-01T10:00:00.123456Z', '6f9619ff-8b86-4011-b42d-00c04fc964ff', '{"lat":1.35,"lon":103.99}')`)
	if st := syncLinks(t, ix, ont); st.Inserted != 1 {
		t.Fatalf("stats = %+v", st)
	}
	if st := syncLinks(t, ix, ont); st.Unchanged != 1 {
		t.Fatalf("second sync = %+v", st)
	}
	var got string
	if err := pool.QueryRow(t.Context(), `SELECT concat_ws('|', install_position, serial, weight, critical, fitted, seen AT TIME ZONE 'UTC', token, ST_AsText(place::geometry))
FROM obj.mro__link_aircraft_parts`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `it's "left"|9007199254740993|0.1|t|2026-02-28|2026-03-01 10:00:00.123456|6f9619ff-8b86-4011-b42d-00c04fc964ff|POINT(103.99 1.35)`; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestLinkPropertiesFromParquet(t *testing.T) {
	_, pool, ont, ix := setup(t)
	mapLinkColumns(ont).JoinTable.Connector = "lake"
	type row struct {
		Tail string   `parquet:"tail_no"`
		Part string   `parquet:"part_sn"`
		Qty  *int32   `parquet:"qty,optional"`
		Pos  string   `parquet:"pos"`
		Cost *float64 `parquet:"cost,optional"`
	}
	qty, cost := int32(2), 12.25
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[row](&buf)
	if _, err := w.Write([]row{{"B-1", "P-1", &qty, "LEFT", &cost}, {"B-1", "P-2", nil, "RIGHT", nil}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "aircraft_parts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "aircraft_parts", "part-0.parquet"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	ix.RowSources = map[string]RowSource{"lake": &ParquetSource{Storage: LocalParquetDir{Root: root}}}
	syncLinks(t, ix, ont)
	wantLinks(t, pool, "from parquet", "B-1 P-1 2 LEFT 12.25 DATASOURCE", "B-1 P-2 - RIGHT - DATASOURCE")

	ont.LinkTypes["aircraftParts"].JoinTable.ColumnMapping["quantity"] = "quantitty"
	if _, err := ix.SyncLinkType(t.Context(), ont, "aircraftParts"); err == nil {
		t.Error("a mapped column that no file has must fail the sync")
	}
}

func TestLinkPropertiesFromMySQL(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_MYSQL_DSN not set")
	}
	_, pool, ont, ix := setup(t)
	lt := mapLinkColumns(ont)
	lt.JoinTable.Connector, lt.JoinTable.Table = "erp", "aircraft_parts"
	src, err := NewMySQLSource(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	run := func(db *sql.DB, stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			if _, err := db.ExecContext(t.Context(), s); err != nil {
				t.Fatal(fmt.Errorf("%w\n%s", err, s))
			}
		}
	}
	run(src.DB, "DROP TABLE IF EXISTS aircraft_parts",
		"CREATE TABLE aircraft_parts (tail_no VARCHAR(20), part_sn VARCHAR(20), qty INT, pos VARCHAR(20), cost DECIMAL(12,2))",
		"INSERT INTO aircraft_parts VALUES ('B-1','P-1',2,'LEFT',12.25), ('B-1','P-2',NULL,'RIGHT',NULL), (NULL,'P-3',1,'X',1)")
	defer run(src.DB, "DROP TABLE aircraft_parts")
	ix.RowSources = map[string]RowSource{"erp": src}
	syncLinks(t, ix, ont)
	wantLinks(t, pool, "from MySQL", "B-1 P-1 2 LEFT 12.25 DATASOURCE", "B-1 P-2 - RIGHT - DATASOURCE")
}
