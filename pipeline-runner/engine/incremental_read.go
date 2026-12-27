package engine

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// updatedAtColumn is when an object last changed. It is no property, so sources of objects do not list it.
const updatedAtColumn = "_updated_at"

// Progress is which rows of its sources a pipeline has read, as pipeline.watermark_row records them. Rows that were
// written late, with a value at the watermark or within the look-back from it, are told from the others by this.
type Progress struct {
	Watermark string              // the watermark of the run that recorded Rows
	Lookback  string              // the look-back it had
	Rows      map[string][]string // for each source node, digests of the rows from the look-back up to the watermark
}

// incrementalRead is how far a run reads the sources of its pipeline.
type incrementalRead struct {
	column   string // the watermark column of the pipeline
	value    string // the watermark that the run starts at
	lookback lookback
	jobDir   string

	before   Progress
	recorded bool // before has the rows at the watermark
	complete bool // and all of those within the look-back

	sources  []readSource
	empty    []string // nodes whose source had no rows at all
	timeType string   // type of the watermark column in the sources, if it holds times
}

// readSource is a source that is read incrementally.
type readSource struct {
	watermark
	node  string
	table string // the rows that the run reads, with the watermark column
	typ   string // type of the watermark column
	seen  string // table of the digests and watermark values of the rows up to the watermark; "" on the first run
}

func newIncrementalRead(req JobRequest, jobDir string) (*incrementalRead, error) {
	back, err := parseLookback(req.Definition.WatermarkLookback)
	if err != nil {
		return nil, err
	}
	r := &incrementalRead{column: strings.TrimSpace(req.Definition.WatermarkColumn), value: req.Definition.WatermarkValue, lookback: back, jobDir: jobDir}
	if strings.TrimSpace(r.value) == "" {
		r.value = ""
	}
	if req.Progress != nil && r.value != "" && req.Progress.Watermark == r.value {
		had, err := parseLookback(req.Progress.Lookback)
		if err != nil {
			return nil, err
		}
		r.before, r.recorded, r.complete = *req.Progress, true, had.covers(back)
	}
	return r, nil
}

// watermarkOf returns the watermark of a source node, whose own column takes precedence.
func (r *incrementalRead) watermarkOf(n *PipelineNode) watermark {
	name := strings.TrimSpace(n.Config.WatermarkColumn)
	if name == "" {
		name = r.column
	}
	if !reSafeIdent.MatchString(name) {
		return watermark{}
	}
	return watermark{column: name, value: r.value, lookback: r.lookback}
}

// copyUnread copies the rows of relation that meet the conditions and were not read before into a new table. named is
// the name that the watermark column of relation has there.
func (r *incrementalRead) copyUnread(ctx context.Context, db *sql.DB, node, table, columns, relation string, conditions []string, wm watermark, named string) error {
	if wm.column != "" && wm.value != "" {
		typ, err := columnType(ctx, db, relation, wm.column)
		if err != nil {
			return err
		}
		if typ == "" {
			return fmt.Errorf("the source has no watermark column %q", wm.column)
		}
		from, _, err := wm.limits(ctx, db, typ)
		if err != nil {
			return err
		}
		conditions = append(conditions, sortKey(wm.column, typ)+` >= `+from)
	}
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s FROM %s%s`, table, columns, relation, where)); err != nil {
		return err
	}
	if wm.column != "" {
		wm.column = named
	}
	return r.keepUnread(ctx, db, node, table, wm)
}

// keepUnread deletes the rows of a loaded source that were read before.
func (r *incrementalRead) keepUnread(ctx context.Context, db *sql.DB, node, table string, wm watermark) error {
	if wm.column == "" {
		return nil
	}
	if countTableRows(ctx, db, table) == 0 { // the types of its columns and even their names may be unknown
		r.empty = append(r.empty, node)
		return nil
	}
	typ, err := columnType(ctx, db, table, wm.column)
	if err != nil {
		return err
	}
	if typ == "" && wm.value == "" {
		return nil
	}
	if typ == "" {
		return fmt.Errorf("the source has no watermark column %q", wm.column)
	}
	from, to, err := wm.limits(ctx, db, typ)
	if err != nil {
		return err
	}
	src := readSource{watermark: wm, node: node, table: table, typ: typ}
	if wm.value != "" {
		src.seen = table + "_seen"
		if err := r.deleteRead(ctx, db, src, from, to); err != nil {
			return err
		}
	}
	r.sources = append(r.sources, src)
	return nil
}

func (r *incrementalRead) deleteRead(ctx context.Context, db *sql.DB, src readSource, from, to string) error {
	digest, err := rowDigest(ctx, db, src.table)
	if err != nil {
		return err
	}
	key := sortKey(src.column, src.typ)
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s AS digest, %s AS position FROM %s WHERE %[3]s >= %[5]s AND %[3]s <= %[6]s`,
		src.seen, digest, key, src.table, from, to)); err != nil {
		return err
	}
	unread := key + ` > ` + to // without a record, all other rows count as read
	switch {
	case r.complete:
		known := src.table + "_known"
		if err := r.loadDigests(ctx, db, known, r.before.Rows[src.node]); err != nil {
			return err
		}
		unread += fmt.Sprintf(` OR %s >= %s AND %s NOT IN (SELECT digest FROM %s)`, key, from, digest, known)
	case r.recorded: // the look-back was enlarged since, so all of it is read again
		unread = key + ` >= ` + from
	}
	_, err = db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE (%s) IS NOT TRUE`, src.table, unread))
	return err
}

// loadDigests writes digests into a new table.
func (r *incrementalRead) loadDigests(ctx context.Context, db *sql.DB, table string, digests []string) error {
	file := filepath.Join(r.jobDir, table+".csv")
	if err := os.WriteFile(file, []byte("digest\n"+strings.Join(digests, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT digest FROM read_csv('%s', header = true, columns = {'digest': 'VARCHAR'}) WHERE digest IS NOT NULL`,
		table, escLit(file)))
	return err
}

// noteTimes remembers the type of the watermark column of a source: nodes such as PYTHON return times as text.
func (r *incrementalRead) noteTimes(ctx context.Context, db *sql.DB, table, name string) error {
	if r.timeType != "" || name == "" {
		return nil
	}
	typ, err := columnType(ctx, db, table, name)
	if isTime(typ) {
		r.timeType = typ
	}
	return err
}

// valueIn returns the type and the sort key of the watermark column in the table of a node, or "" if it has none.
func (r *incrementalRead) valueIn(ctx context.Context, db *sql.DB, table string) (typ, key string, err error) {
	if !reSafeIdent.MatchString(r.column) {
		return "", "", nil
	}
	if typ, err = columnType(ctx, db, table, r.column); err != nil || typ == "" {
		return "", "", err
	}
	if typ == "VARCHAR" && r.timeType != "" {
		return r.timeType, fmt.Sprintf(`TRY_CAST(%s AS %s)`, qIdent(r.column), r.timeType), nil
	}
	return typ, sortKey(r.column, typ), nil
}

// next returns the watermark that the run ends at: the highest value among the rows read, but never less than before.
// It stays if the result does not have the column: totals, for example, must be taken of all rows again. All rows of a
// single source count. Those of several sources count only if they are in the result or in one of the tables checked by
// a rule: the values of one source may say nothing about another. Changes of objects do, and no result has them.
func (r *incrementalRead) next(ctx context.Context, db *sql.DB, sourceNodes int, result string, checked []string) (string, error) {
	if r.column == "" {
		return r.value, nil
	}
	inResult, _, err := r.valueIn(ctx, db, result)
	if err != nil {
		return "", err
	}
	var values []string
	add := func(table, key, typ string) error {
		_, to, err := watermark{column: r.column, value: r.value}.limits(ctx, db, typ)
		if err != nil && !isRefusal(err) {
			return err
		}
		where := ""
		if to != "" { // else the first run, or no source was compared with the watermark
			where = fmt.Sprintf(` WHERE %s > %s`, key, to)
		}
		values = append(values, fmt.Sprintf(`SELECT %s AS v FROM %s%s`, key, table, where))
		return nil
	}
	single := sourceNodes == 1 && len(r.sources) == 1 && (!r.sources[0].hidden || r.sources[0].column == r.column)
	for _, src := range r.sources {
		if src.hidden && src.column == r.column && r.column == updatedAtColumn || !src.hidden && single && inResult != "" {
			if err := add(src.table, sortKey(src.column, src.typ), src.typ); err != nil {
				return "", err
			}
		}
	}
	if !single && inResult != "" {
		for _, table := range append([]string{result}, checked...) {
			typ, key, err := r.valueIn(ctx, db, table)
			if err == nil && typ != "" {
				err = add(table, key, typ)
			}
			if err != nil {
				return "", err
			}
		}
	}
	if len(values) == 0 {
		return r.value, nil
	}
	var highest sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT CAST(max(v) AS VARCHAR) FROM (`+strings.Join(values, ` UNION ALL `)+`)`).Scan(&highest); err != nil {
		return "", err
	}
	if !highest.Valid {
		return r.value, nil
	}
	return highest.String, nil
}

// progress returns what the next run has to know when this one ends at the given watermark, or nil if it can tell no
// more than before.
func (r *incrementalRead) progress(ctx context.Context, db *sql.DB, at, lookback string) (*Progress, error) {
	out := &Progress{Watermark: at, Lookback: lookback, Rows: map[string][]string{}}
	if at == "" {
		return out, nil
	}
	if len(r.empty) > 0 && at == r.value && !r.recorded { // their rows count as read, but which ones is unknown
		return nil, nil
	}
	for _, node := range r.empty {
		out.Rows[node] = r.before.Rows[node]
	}
	for _, src := range r.sources {
		src.value = at
		from, to, err := src.limits(ctx, db, src.typ)
		if isRefusal(err) { // the watermark came from a source of another type
			continue
		}
		if err != nil {
			return nil, err
		}
		digest, err := rowDigest(ctx, db, src.table)
		if err != nil {
			return nil, err
		}
		read := fmt.Sprintf(`SELECT %s AS digest, %s AS position FROM %s`, digest, sortKey(src.column, src.typ), src.table)
		if src.seen != "" {
			read += ` UNION ALL SELECT digest, position FROM ` + src.seen
		}
		rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT DISTINCT digest FROM (%s) WHERE position >= %s AND position <= %s`, read, from, to))
		if err != nil {
			return nil, err
		}
		if out.Rows[src.node], err = scanStrings(rows); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func scanStrings(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// rowDigest returns the expression that identifies a row of table by its content. The types of columns that come from
// JSON or CSV depend on all rows of the source, so 10 and 10.0, or null and no such column, make no difference.
func rowDigest(ctx context.Context, db *sql.DB, table string) (string, error) {
	columns, err := columnsOf(ctx, db, table)
	if err != nil {
		return "", err
	}
	slices.SortFunc(columns, func(a, b tableColumn) int { return strings.Compare(a.name, b.name) })
	parts := []string{`''`}
	for _, c := range columns {
		value := fmt.Sprintf(`CAST(%s AS VARCHAR)`, qIdent(c.name))
		switch c.typ {
		case "DOUBLE", "FLOAT":
			value = fmt.Sprintf(`regexp_replace(%s, '\.0$', '')`, value)
		case "TIMESTAMP WITH TIME ZONE": // as text, it depends on the time zone of the service
			value = fmt.Sprintf(`CAST(%s AT TIME ZONE 'UTC' AS VARCHAR)`, qIdent(c.name))
		}
		parts = append(parts, fmt.Sprintf(`coalesce('%s=' || length(%[2]s) || ':' || %[2]s, '')`, escLit(c.name), value))
	}
	return `md5(` + strings.Join(parts, ` || `) + `)`, nil
}

// rowWatermarkColumn is an extra column of the rows for objects.
const rowWatermarkColumn = "_pipeline_row_watermark"

// objectRows are the rows of an output for objects. With a look-back, OMS compares their watermark values with those of
// the rows that the objects were written from.
type objectRows struct {
	rows       []map[string]any
	watermarks []string // the watermark value of each row
	typ        string   // the type of these values in PostgreSQL
}

// oldestFirst returns the rows of table in the order of their watermark values, so that the newest version of an object
// is written last.
func (r *incrementalRead) oldestFirst(ctx context.Context, db *sql.DB, table string) (objectRows, error) {
	typ, key, err := r.valueIn(ctx, db, table)
	if err != nil {
		return objectRows{}, err
	}
	if typ == "" || orderedAsText(typ) || !r.lookback.on() {
		order := ""
		if typ != "" {
			order = ` ORDER BY ` + key + ` NULLS FIRST`
		}
		_, rows, err := queryRows(ctx, db, `SELECT * FROM `+table+order)
		return objectRows{rows: rows}, err
	}
	_, rows, err := queryRows(ctx, db, fmt.Sprintf(`SELECT *, CAST(%[1]s AS VARCHAR) AS %[2]s FROM %[3]s ORDER BY %[1]s NULLS FIRST`, key, qIdent(rowWatermarkColumn), table))
	if err != nil {
		return objectRows{}, err
	}
	out := objectRows{rows: rows, watermarks: make([]string, len(rows)), typ: "numeric"}
	for i, row := range rows {
		out.watermarks[i], _ = row[rowWatermarkColumn].(string)
		delete(row, rowWatermarkColumn)
	}
	switch {
	case typ == "DATE":
		out.typ = "date"
	case strings.HasSuffix(typ, "WITH TIME ZONE"):
		out.typ = "timestamptz"
	case isTime(typ):
		out.typ = "timestamp"
	}
	return out, nil
}
