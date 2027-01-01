//go:build integration

package indexer

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

type partFileRow struct {
	SN        string    `parquet:"part_sn"`
	Number    string    `parquet:"part_number"`
	Life      float64   `parquet:"remaining_life_hours"`
	UpdatedAt time.Time `parquet:"updated_at,timestamp"`
}

// observedDir is a directory of Parquet files that notes which files are read.
type observedDir struct {
	LocalParquetDir
	read   []string
	onRead func() // called once, after the next file has been read
}

func (d *observedDir) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	d.read = append(d.read, key)
	data, err := d.LocalParquetDir.GetObject(ctx, key, maxBytes)
	if fn := d.onRead; fn != nil {
		d.onRead = nil
		fn()
	}
	return data, err
}

// lake is a bucket whose files supply the Part objects of the example ontology.
type lake struct {
	t    *testing.T
	pool *pgxpool.Pool
	ont  *spec.CompiledOntology
	ix   *Indexer
	dir  *observedDir
}

func setupLake(t *testing.T) *lake {
	_, pool, ont, ix := setup(t)
	exec(t, pool, `TRUNCATE edits.outbox, obj_history.object_snapshot, indexer.sync_epoch_pk, indexer.file_sync_manifest`)
	ont.Connectors = maps.Clone(ont.Connectors)
	ont.Connectors["lake"] = spec.Connector{Kind: "s3_parquet"}
	ds := ont.ObjectTypes["Part"].Datasource
	ds.Connector, ds.Table, ds.SyncMode = "lake", "parts", spec.DatasourceSyncModeIncrementalFiles
	dir := &observedDir{LocalParquetDir: LocalParquetDir{Root: t.TempDir()}}
	ix.Sources, ix.RowSources = nil, map[string]RowSource{"lake": &ParquetSource{Storage: dir}}
	return &lake{t: t, pool: pool, ont: ont, ix: ix, dir: dir}
}

func (l *lake) path(name string) string { return filepath.Join(l.dir.Root, "parts", name) }

func (l *lake) write(name string, rows ...partFileRow) {
	l.t.Helper()
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[partFileRow](&buf, parquet.Compression(&parquet.Uncompressed))
	if _, err := w.Write(rows); err != nil {
		l.t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		l.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(l.path(name)), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(l.path(name), buf.Bytes(), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

// remove deletes a file. The returned function brings it back as it was.
func (l *lake) remove(name string) (restore func()) {
	l.t.Helper()
	away := filepath.Join(l.t.TempDir(), name)
	if err := os.Rename(l.path(name), away); err != nil {
		l.t.Fatal(err)
	}
	return func() {
		l.t.Helper()
		if err := os.Rename(away, l.path(name)); err != nil {
			l.t.Fatal(err)
		}
	}
}

func (l *lake) sync() (Result, error) {
	l.dir.read = nil
	return l.ix.SyncObjectType(l.t.Context(), l.ont, "Part", false)
}

func (l *lake) mustSync(mode string, want objstore.SyncStats) {
	l.t.Helper()
	res, err := l.sync()
	if err != nil || res.Mode != mode || res.Stats != want {
		l.t.Fatalf("sync = %s %+v, %v; want %s %+v", res.Mode, res.Stats, err, mode, want)
	}
}

// want compares the live objects, each as "<serial number> <part number> <remaining life>".
func (l *lake) want(what string, want ...string) {
	l.t.Helper()
	rows, err := l.pool.Query(l.t.Context(), `SELECT concat_ws(' ', "_pk", part_number, remaining_life_hours) FROM obj.mro__part WHERE NOT "_deleted" ORDER BY 1`)
	if err != nil {
		l.t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			l.t.Fatal(err)
		}
		got = append(got, s)
	}
	if err := rows.Err(); err != nil {
		l.t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		l.t.Fatalf("%s: objects %q, want %q", what, got, want)
	}
}

func (l *lake) wantRead(what string, names ...string) {
	l.t.Helper()
	var got []string
	for _, key := range l.dir.read {
		got = append(got, strings.TrimPrefix(key, "parts/"))
	}
	if !slices.Equal(got, names) {
		l.t.Fatalf("%s: read %q, want %q", what, got, names)
	}
}

// fullSyncIsDue lets the interval between two full syncs pass.
func (l *lake) fullSyncIsDue() {
	exec(l.t, l.pool, `UPDATE indexer.sync_state SET last_full_sync = last_full_sync - interval '1 day' WHERE source = 'object:Part'`)
}

func part(sn, number string, life float64) partFileRow {
	return partFileRow{SN: sn, Number: number, Life: life, UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
}

func TestIncrementalFilesReadsNewAndChangedFilesOnly(t *testing.T) {
	l := setupLake(t)
	l.write("a.parquet", part("P-1", "one", 1), part("P-2", "two", 2), part("P-3", "three", 3))
	l.ix.FullBatchSize = 2
	l.mustSync("full", objstore.SyncStats{Inserted: 3})
	l.wantRead("a full sync with several pages", "a.parquet")
	l.want("after the first sync", "P-1 one 1", "P-2 two 2", "P-3 three 3")

	l.mustSync("incremental_files", objstore.SyncStats{})
	l.wantRead("nothing has changed")

	l.write("b.parquet", part("P-4", "four", 4))
	l.write("c.parquet")
	l.mustSync("incremental_files", objstore.SyncStats{Inserted: 1})
	l.wantRead("two new files", "b.parquet", "c.parquet")

	l.write("a.parquet", part("P-1", "one", 1), part("P-2", "changed", 2), part("P-3", "three", 3))
	l.mustSync("incremental_files", objstore.SyncStats{Updated: 1, Unchanged: 2})
	l.wantRead("a changed file", "a.parquet")
	l.want("in the end", "P-1 one 1", "P-2 changed 2", "P-3 three 3", "P-4 four 4")
}

// Another value in the middle of a file changes neither its size nor its footer.
func TestIncrementalFilesNoticesAChangeThatTheFooterDoesNotShow(t *testing.T) {
	l := setupLake(t)
	l.ix.BatchSize = 1000
	rows := make([]partFileRow, 20000)
	for i := range rows {
		rows[i] = part(fmt.Sprintf("P-%05d", i), fmt.Sprintf("number %05d", i%10000), float64(i))
	}
	l.write("a.parquet", rows...)
	l.mustSync("full", objstore.SyncStats{Inserted: len(rows)})
	rows[1234].Life = 1234.5
	l.write("a.parquet", rows...)
	l.mustSync("incremental_files", objstore.SyncStats{Updated: 1, Unchanged: len(rows) - 1})
}

func TestIncrementalFilesDeletesWhatIsGoneWithTheNextFullSync(t *testing.T) {
	l := setupLake(t)
	l.write("a.parquet", part("P-1", "one", 1), part("P-2", "two", 2))
	l.write("b.parquet", part("P-3", "three", 3))
	l.mustSync("full", objstore.SyncStats{Inserted: 3})

	l.write("a.parquet", part("P-1", "one", 1))
	restore := l.remove("b.parquet")
	l.mustSync("incremental_files", objstore.SyncStats{Unchanged: 1})
	l.want("before the full sync", "P-1 one 1", "P-2 two 2", "P-3 three 3")

	l.fullSyncIsDue()
	l.mustSync("full", objstore.SyncStats{Unchanged: 1, Deleted: 2})
	l.want("after the full sync", "P-1 one 1")

	restore()
	l.mustSync("incremental_files", objstore.SyncStats{Updated: 1})
	l.want("after the file has come back", "P-1 one 1", "P-3 three 3")
}

func TestFullReconcileEveryRuns(t *testing.T) {
	l := setupLake(t)
	l.ont.ObjectTypes["Part"].Datasource.FullReconcileEveryRuns = 3
	l.write("a.parquet", part("P-1", "one", 1), part("P-2", "two", 2))
	l.mustSync("full", objstore.SyncStats{Inserted: 2})
	l.write("a.parquet", part("P-1", "one", 1))
	l.mustSync("incremental_files", objstore.SyncStats{Unchanged: 1})
	l.fullSyncIsDue() // by the time interval, which the number of runs replaces
	l.mustSync("incremental_files", objstore.SyncStats{})
	l.mustSync("full", objstore.SyncStats{Unchanged: 1, Deleted: 1})
	l.mustSync("incremental_files", objstore.SyncStats{})

	l.ont.ObjectTypes["Part"].Datasource.FullReconcileEveryRuns = 1
	l.mustSync("full", objstore.SyncStats{Unchanged: 1})
	l.mustSync("full", objstore.SyncStats{Unchanged: 1})
}

func TestIncrementalFilesFillsAPropertyThatIsAddedLater(t *testing.T) {
	l := setupLake(t)
	ot := l.ont.ObjectTypes["Part"]
	all, order := ot.Properties, ot.PropertyOrder
	ot.Properties = maps.Clone(all)
	delete(ot.Properties, "remainingLifeHours")
	ot.PropertyOrder = slices.DeleteFunc(slices.Clone(order), func(name string) bool { return name == "remainingLifeHours" })
	l.write("a.parquet", part("P-1", "one", 1), part("P-2", "two", 2))
	l.mustSync("full", objstore.SyncStats{Inserted: 2})
	l.want("without the property", "P-1 one", "P-2 two")

	ot.Properties, ot.PropertyOrder = all, order
	l.mustSync("incremental_files", objstore.SyncStats{Updated: 2})
	l.want("with the property", "P-1 one 1", "P-2 two 2")
	l.mustSync("incremental_files", objstore.SyncStats{})
	l.wantRead("the run after it")
}

func TestIncrementalFilesLoadsAFileThatArrivesDuringAFullSync(t *testing.T) {
	l := setupLake(t)
	l.write("a.parquet", part("P-1", "one", 1))
	l.dir.onRead = func() { l.write("b.parquet", part("P-2", "two", 2)) }
	l.mustSync("full", objstore.SyncStats{Inserted: 1})
	l.mustSync("incremental_files", objstore.SyncStats{Inserted: 1})
	l.want("after the next run", "P-1 one 1", "P-2 two 2")
}

// The full sync goes on after P-4. The file that has arrived in the meantime has a row before it.
func TestIncrementalFilesLoadsAFileThatArrivesWhileAFullSyncIsInterrupted(t *testing.T) {
	l := setupLake(t)
	l.ix.FullBatchSize = 2
	l.write("a.parquet", part("P-2", "two", 2), part("P-4", "four", 4), part("P-6", "six", 6), part("P-8", "eight", 8))
	goOn := failWhen(t, l.pool, "obj.mro__part", `NEW."_pk" = 'P-8'`)
	if res, err := l.sync(); err == nil {
		t.Fatalf("sync = %+v, want an error", res)
	}
	goOn()
	l.write("b.parquet", part("P-1", "one", 1), part("P-9", "nine", 9))
	l.mustSync("full", objstore.SyncStats{Inserted: 3})
	if res, err := l.sync(); err != nil || res.Mode != "incremental_files" || res.Stats.Inserted != 1 {
		t.Fatalf("sync = %+v, %v; want one new object", res, err)
	}
	l.want("after the next run", "P-1 one 1", "P-2 two 2", "P-4 four 4", "P-6 six 6", "P-8 eight 8", "P-9 nine 9")
	l.mustSync("incremental_files", objstore.SyncStats{})
	l.wantRead("the run after it")
}

func TestIncrementalFilesReadsAFileAgainAfterAnInterruption(t *testing.T) {
	for name, refuse := range map[string]struct{ table, cond string }{
		"while its rows are written":       {"obj.mro__part", `NEW."_pk" = 'P-6'`},
		"before the file counts as synced": {"indexer.file_sync_manifest", `NEW.file_key = 'parts/c.parquet'`},
	} {
		t.Run(name, func(t *testing.T) {
			l := setupLake(t)
			l.write("a.parquet", part("P-1", "one", 1))
			l.mustSync("full", objstore.SyncStats{Inserted: 1})
			l.write("b.parquet", part("P-2", "two", 2))
			l.write("c.parquet", part("P-3", "three", 3), part("P-4", "four", 4), part("P-5", "five", 5), part("P-6", "six", 6))
			goOn := failWhen(t, l.pool, refuse.table, refuse.cond)
			if res, err := l.sync(); err == nil {
				t.Fatalf("sync = %+v, want an error", res)
			}
			goOn()
			if _, err := l.sync(); err != nil {
				t.Fatal(err)
			}
			l.wantRead("after the interruption", "c.parquet")
			l.want("after the next run", "P-1 one 1", "P-2 two 2", "P-3 three 3", "P-4 four 4", "P-5 five 5", "P-6 six 6")
			l.mustSync("incremental_files", objstore.SyncStats{})
			l.wantRead("the run after it")
		})
	}
}

// A file that arrives late may have rows that are older than those of files read before.
func TestIncrementalFilesKeepsTheNewestRowOfAnObject(t *testing.T) {
	l := setupLake(t)
	l.ont.ObjectTypes["Part"].Datasource.TimestampColumn = "updated_at"
	at := func(day int, r partFileRow) partFileRow {
		r.UpdatedAt = time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)
		return r
	}
	l.write("b.parquet", at(5, part("P-1", "new", 1)), at(5, part("P-2", "same", 2)))
	l.mustSync("full", objstore.SyncStats{Inserted: 2})
	l.write("c.parquet", at(9, part("P-2", "same", 2)))
	l.mustSync("incremental_files", objstore.SyncStats{Unchanged: 1})
	l.write("a.parquet", at(1, part("P-1", "old", 1)), at(7, part("P-2", "old", 2)), at(1, part("P-3", "three", 3)))
	l.mustSync("incremental_files", objstore.SyncStats{Inserted: 1, Skipped: 2})
	l.want("after the late file", "P-1 new 1", "P-2 same 2", "P-3 three 3")
	l.fullSyncIsDue()
	l.mustSync("full", objstore.SyncStats{Unchanged: 3})
}

func TestIncrementalFilesRefusesASourceWithoutFiles(t *testing.T) {
	l := setupLake(t)
	l.ix.RowSources = map[string]RowSource{"lake": &PostgresSource{Q: l.pool}}
	l.ont.ObjectTypes["Part"].Datasource.Table = "public.parts"
	if res, err := l.sync(); err == nil || !strings.Contains(err.Error(), "incremental_files") {
		t.Fatalf("sync = %+v, %v; want an error that names the sync mode", res, err)
	}
}

// Both datasources take the files of the same table, each with other columns.
func TestIncrementalFilesOfTwoDatasourcesWithTheSameFiles(t *testing.T) {
	l := setupLake(t)
	ot := l.ont.ObjectTypes["Part"]
	ot.Datasource.TimestampColumn = "updated_at"
	first, second := *ot.Datasource, *ot.Datasource
	first.ID, first.Lifecycle = "numbers", spec.DatasourceLifecyclePrimary
	first.ColumnMapping = map[string]string{"partSerialNumber": "part_sn", "partNumber": "part_number"}
	second.ID, second.Lifecycle = "lives", spec.DatasourceLifecycleEnrichment
	second.ColumnMapping = map[string]string{"partSerialNumber": "part_sn", "remainingLifeHours": "remaining_life_hours"}
	ot.Datasources = []*spec.Datasource{&first, &second}
	sync := func(idx int, mode string, want objstore.SyncStats) {
		t.Helper()
		l.dir.read = nil
		res, err := l.ix.SyncObjectDatasource(t.Context(), l.ont, "Part", idx, false)
		if err != nil || res.Mode != mode || res.Stats != want {
			t.Fatalf("sync = %+v, %v; want %s %+v", res, err, mode, want)
		}
	}
	l.write("a.parquet", part("P-1", "one", 1))
	sync(0, "full", objstore.SyncStats{Inserted: 1})
	sync(1, "full", objstore.SyncStats{Updated: 1})
	l.write("b.parquet", part("P-2", "two", 2))
	sync(0, "incremental_files", objstore.SyncStats{Inserted: 1})
	sync(1, "incremental_files", objstore.SyncStats{Updated: 1})
	old := part("P-1", "old", 9)
	old.UpdatedAt = old.UpdatedAt.AddDate(0, 0, -1)
	l.write("c.parquet", old)
	sync(0, "incremental_files", objstore.SyncStats{Skipped: 1})
	sync(1, "incremental_files", objstore.SyncStats{Skipped: 1})
	l.want("with both", "P-1 one 1", "P-2 two 2")
	for idx := range ot.Datasources {
		sync(idx, "incremental_files", objstore.SyncStats{})
		l.wantRead("nothing has changed")
	}
}

// With the login that services have in production, for the default organization and for another one.
func TestIncrementalFilesOfOrganizations(t *testing.T) {
	l := setupLake(t)
	l.ix.DB = tenanttest.ServicePool(t, l.pool, "onto_incremental_files_test", "obj", "obj_history", "edits", "indexer", "oms", "ops", "pipeline")
	l.ix.Store = objstore.New(l.ix.DB)
	l.write("a.parquet", part("P-1", "one", 1))
	runs := []struct {
		mode string
		want objstore.SyncStats
	}{{"full", objstore.SyncStats{Inserted: 1}}, {"incremental_files", objstore.SyncStats{Inserted: 1}}, {"incremental_files", objstore.SyncStats{}}}
	for i, run := range runs {
		for _, ctx := range []context.Context{t.Context(), tenant.WithOrg(t.Context(), "acme")} {
			res, err := l.ix.SyncObjectType(ctx, l.ont, "Part", false)
			if err != nil || res.Mode != run.mode || res.Stats != run.want {
				t.Fatalf("run %d of %s = %+v, %v; want %+v", i+1, tenant.OrgFrom(ctx), res, err, run)
			}
		}
		l.write("b.parquet", part("P-2", "two", 2))
		if err := os.Chtimes(l.path("b.parquet"), time.Time{}, time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIncrementalFilesFromSFTP(t *testing.T) {
	l := setupLake(t)
	addr, fingerprint, shutdown := startTestSFTPServer(t, l.dir.Root, "ingest", "s3cr3t")
	defer shutdown()
	src, err := NewSFTPSource(SFTPConfig{Address: addr, User: "ingest", Password: "s3cr3t", HostKeyFingerprint: fingerprint})
	if err != nil {
		t.Fatal(err)
	}
	l.ix.RowSources = map[string]RowSource{"lake": src}
	csv := func(name, rows string, day int) {
		t.Helper()
		if err := os.WriteFile(l.path(name), []byte("part_sn,part_number,remaining_life_hours\n"+rows), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(l.path(name), time.Time{}, time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	l.write("a.parquet", part("P-1", "one", 1), part("P-2", "two", 2))
	if err := os.Chtimes(l.path("a.parquet"), time.Time{}, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	l.mustSync("full", objstore.SyncStats{Inserted: 2})
	csv("b.csv", "P-2,changed,2\nP-3,three,3\n", 7)
	csv("c.csv", "P-1,old,1\n", 1) // the file is older than the one with P-1
	l.mustSync("incremental_files", objstore.SyncStats{Inserted: 1, Updated: 1, Skipped: 1})
	l.want("after new files", "P-1 one 1", "P-2 changed 2", "P-3 three 3")
	l.mustSync("incremental_files", objstore.SyncStats{})

	l.remove("b.csv")
	l.fullSyncIsDue()
	l.mustSync("full", objstore.SyncStats{Updated: 1, Unchanged: 1, Deleted: 1})
	l.want("after the full sync", "P-1 one 1", "P-2 two 2")
}

func TestIncrementalFilesStreamingFullReconcileMultiFileBatches(t *testing.T) {
	l := setupLake(t)
	l.ix.DB = tenanttest.ServicePool(t, l.pool, "onto_stream_files_test", "obj", "obj_history", "edits", "indexer", "oms", "ops", "pipeline")
	l.ix.Store = objstore.New(l.ix.DB)
	l.ont.ObjectTypes["Part"].Datasource.TimestampColumn = "updated_at"
	l.ix.FullBatchSize = 3
	at := func(day int, sn, num string, life float64) partFileRow {
		r := part(sn, num, life)
		r.UpdatedAt = time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)
		return r
	}
	l.write("f1.parquet", at(3, "P-01", "v1", 10), at(2, "P-02", "v1", 20), at(3, "P-03", "v1", 30), at(1, "P-04", "old", 40))
	l.write("f2.parquet", at(5, "P-04", "v5", 45), at(4, "P-05", "v4", 50), at(2, "P-06", "v2", 60))
	l.write("f3.parquet", at(6, "P-07", "v6", 70), at(1, "P-01", "stale", 1))
	l.mustSync("full", objstore.SyncStats{Inserted: 7})
	l.want("after streaming multi-file full sync",
		"P-01 v1 10", "P-02 v1 20", "P-03 v1 30", "P-04 v5 45", "P-05 v4 50", "P-06 v2 60", "P-07 v6 70")

	var leftoverStage int
	if err := l.pool.QueryRow(t.Context(), `SELECT count(*) FROM indexer.file_reconcile_stage`).Scan(&leftoverStage); err != nil {
		t.Fatal(err)
	}
	if leftoverStage != 0 {
		t.Fatalf("expected file_reconcile_stage cleaned after full sync, got %d rows", leftoverStage)
	}

	l.remove("f3.parquet")
	l.fullSyncIsDue()
	l.mustSync("full", objstore.SyncStats{Unchanged: 6, Deleted: 1})
	l.want("after removing f3 and full reconcile",
		"P-01 v1 10", "P-02 v1 20", "P-03 v1 30", "P-04 v5 45", "P-05 v4 50", "P-06 v2 60")
}
