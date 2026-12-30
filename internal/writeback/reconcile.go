package writeback

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// DriftFieldDiff describes a single column mismatch between the ontology and the external system.
type DriftFieldDiff struct {
	Column        string `json:"column"`
	OntologyValue any    `json:"ontologyValue"`
	ExternalValue any    `json:"externalValue"`
}

// DriftItem describes one drifted or missing external record detected during writeback reconciliation.
type DriftItem struct {
	PK    string           `json:"pk"`
	Kind  string           `json:"kind"` // FIELD_MISMATCH | MISSING_EXTERNAL
	Diffs []DriftFieldDiff `json:"diffs,omitempty"`
}

// DriftReport mirrors one persisted reconciliation report row in edits.writeback_drift_report.
type DriftReport struct {
	ID                   string      `json:"id"`
	OrgID                string      `json:"orgId,omitempty"`
	Ontology             string      `json:"ontology"`
	SinkName             string      `json:"sinkName"`
	ObjectType           string      `json:"objectType"`
	CheckedCount         int         `json:"checkedCount"`
	MatchedCount         int         `json:"matchedCount"`
	DriftedCount         int         `json:"driftedCount"`
	MissingExternalCount int         `json:"missingExternalCount"`
	Status               string      `json:"status"` // CLEAN | DRIFT_DETECTED | ERROR
	Drifts               []DriftItem `json:"drifts"`
	ErrorMessage         string      `json:"errorMessage,omitempty"`
	TriggeredBy          string      `json:"triggeredBy,omitempty"`
	CreatedAt            time.Time   `json:"createdAt"`
}

// ReconcileOptions scopes one external writeback drift reconciliation run.
type ReconcileOptions struct {
	PKs         []string
	Limit       int
	TriggeredBy string
}

func newDriftReportID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "wbdrift_" + hex.EncodeToString(b[:])
}

// Reconcile reads back current external records for sinkName by primary key, compares mapped
// columns against the ontology's current materialized state, persists an immutable drift report in
// edits.writeback_drift_report under tenant RLS, and returns it.
func (e *Engine) Reconcile(ctx context.Context, ont *spec.CompiledOntology, sinkName string, opts ReconcileOptions) (*DriftReport, error) {
	if ont == nil {
		return nil, errors.New("ontology is required")
	}
	sink := ont.WritebackSinks[sinkName]
	if sink == nil {
		return nil, pgx.ErrNoRows
	}
	ot := ont.ObjectTypes[sink.ObjectType]
	if ot == nil {
		return nil, fmt.Errorf("objectType %q is not declared", sink.ObjectType)
	}
	if sink.Connector == "" {
		return nil, fmt.Errorf("writebackSink %q uses webhook delivery and cannot be reconciled by readback", sinkName)
	}
	conn, ok := ont.Connectors[sink.Connector]
	if !ok {
		return nil, fmt.Errorf("connector %q is not declared", sink.Connector)
	}
	kind := strings.ToLower(strings.TrimSpace(conn.Kind))
	if kind == "" {
		kind = "postgres"
	}
	if kind != "rest" && kind != "postgres" && kind != "mysql" && kind != "mssql" {
		return nil, fmt.Errorf("reconcile is not supported for connector kind %q", kind)
	}
	if kind == "rest" && (sink.Reconcile == nil || strings.TrimSpace(sink.Reconcile.Endpoint) == "") {
		return nil, fmt.Errorf("rest writebackSink %q requires reconcile.endpoint to read back external state", sinkName)
	}

	limit := opts.Limit
	if limit <= 0 || limit > 2000 {
		limit = 200
	}

	// 1. Load live ontology objects to reconcile under tenant RLS.
	var objs []*objstore.Object
	if len(opts.PKs) > 0 {
		refs := make([]objstore.ObjectRef, 0, len(opts.PKs))
		for _, pk := range opts.PKs {
			if p := strings.TrimSpace(pk); p != "" {
				refs = append(refs, objstore.ObjectRef{Type: ot.APIName, PK: p})
			}
		}
		found, err := e.Store.GetMany(ctx, ont, refs)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if o := found[ref]; o != nil && !o.Deleted {
				objs = append(objs, o)
			}
		}
	} else {
		rows, _, err := e.Store.Find(ctx, ont, ot.APIName, objstore.Filter{}, objstore.Page{Size: limit})
		if err != nil {
			return nil, err
		}
		for _, o := range rows {
			if o != nil && !o.Deleted {
				objs = append(objs, o)
			}
		}
	}

	pks := make([]string, 0, len(objs))
	for _, o := range objs {
		pks = append(pks, o.Ref.PK)
	}

	// 2. Read back external rows from the configured connector via tenant-governed addresses.
	c, _ := e.Targets.(*Connectors)
	if c == nil {
		c = &Connectors{}
	}
	var extRows map[string]map[string]any
	var fetchErr error
	if len(pks) > 0 {
		switch kind {
		case "rest":
			extRows, fetchErr = fetchExternalREST(ctx, c, ont, sink, conn, pks)
		case "postgres":
			extRows, fetchErr = fetchExternalPostgres(ctx, c, ont, sink, conn, pks)
		case "mysql":
			extRows, fetchErr = fetchExternalMySQL(ctx, c, ont, sink, conn, pks)
		case "mssql":
			extRows, fetchErr = fetchExternalMSSQL(ctx, c, ont, sink, conn, pks)
		}
	} else {
		extRows = map[string]map[string]any{}
	}

	report := &DriftReport{
		ID:           newDriftReportID(),
		OrgID:        tenant.OrgFrom(ctx),
		Ontology:     ont.APIName,
		SinkName:     sinkName,
		ObjectType:   ot.APIName,
		CheckedCount: len(objs),
		Status:       "CLEAN",
		Drifts:       []DriftItem{},
		TriggeredBy:  opts.TriggeredBy,
		CreatedAt:    time.Now().UTC(),
	}

	if fetchErr != nil {
		report.Status = "ERROR"
		report.ErrorMessage = fetchErr.Error()
	} else {
		for _, o := range objs {
			expected := MapPayload(ot, sink, o.Ref.PK, o.Props)
			ext, found := extRows[o.Ref.PK]
			if !found {
				report.MissingExternalCount++
				report.Drifts = append(report.Drifts, DriftItem{PK: o.Ref.PK, Kind: "MISSING_EXTERNAL"})
				continue
			}
			var diffs []DriftFieldDiff
			cols := make([]string, 0, len(expected))
			for col := range expected {
				cols = append(cols, col)
			}
			slices.Sort(cols)
			for _, col := range cols {
				wantVal := expected[col]
				gotVal := ext[col]
				if !reconcileValuesEqual(wantVal, gotVal) {
					diffs = append(diffs, DriftFieldDiff{
						Column:        col,
						OntologyValue: wantVal,
						ExternalValue: gotVal,
					})
				}
			}
			if len(diffs) > 0 {
				report.DriftedCount++
				report.Drifts = append(report.Drifts, DriftItem{PK: o.Ref.PK, Kind: "FIELD_MISMATCH", Diffs: diffs})
			} else {
				report.MatchedCount++
			}
		}
		if report.DriftedCount > 0 || report.MissingExternalCount > 0 {
			report.Status = "DRIFT_DETECTED"
		}
	}

	// 3. Persist drift report under strict PG 19 tenant RLS.
	if err := e.saveDriftReport(ctx, report); err != nil {
		return nil, err
	}
	return report, nil
}

func (e *Engine) saveDriftReport(ctx context.Context, r *DriftReport) error {
	driftsRaw, err := json.Marshal(r.Drifts)
	if err != nil {
		return err
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO edits.writeback_drift_report
  (id, org_id, ontology, sink_name, object_type, checked_count, matched_count, drifted_count,
   missing_external_count, status, drifts, error_message, triggered_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12,$13)
RETURNING created_at`,
			r.ID, orgID, r.Ontology, r.SinkName, r.ObjectType, r.CheckedCount, r.MatchedCount,
			r.DriftedCount, r.MissingExternalCount, r.Status, string(driftsRaw), r.ErrorMessage, r.TriggeredBy).
			Scan(&r.CreatedAt)
	})
}

// ListDriftReports returns recent persisted drift reports for an ontology (and optional sink) under tenant RLS.
func (e *Engine) ListDriftReports(ctx context.Context, ontology, sinkName string, limit int) ([]DriftReport, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	orgID := tenant.OrgFrom(ctx)
	out := make([]DriftReport, 0)
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, sink_name, object_type, checked_count, matched_count, drifted_count,
       missing_external_count, status, drifts, error_message, triggered_by, created_at
FROM edits.writeback_drift_report
WHERE org_id = $1 AND ontology = $2 AND ($3 = '' OR sink_name = $3)
ORDER BY created_at DESC LIMIT $4`, orgID, ontology, sinkName, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r DriftReport
			var raw []byte
			if serr := rows.Scan(&r.ID, &r.OrgID, &r.Ontology, &r.SinkName, &r.ObjectType, &r.CheckedCount,
				&r.MatchedCount, &r.DriftedCount, &r.MissingExternalCount, &r.Status, &raw,
				&r.ErrorMessage, &r.TriggeredBy, &r.CreatedAt); serr != nil {
				return serr
			}
			_ = json.Unmarshal(raw, &r.Drifts)
			if r.Drifts == nil {
				r.Drifts = []DriftItem{}
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func reconcileValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	fa, oka := toFloatReconcile(a)
	fb, okb := toFloatReconcile(b)
	if oka && okb {
		return math.Abs(fa-fb) < 1e-9
	}
	if sa, ok := a.(string); ok {
		if sb, ok := b.(string); ok {
			return sa == sb
		}
	}
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return string(aj) == string(bj)
}

func toFloatReconcile(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func fetchExternalREST(ctx context.Context, c *Connectors, ont *spec.CompiledOntology, sink *spec.WritebackSink, conn spec.Connector, pks []string) (map[string]map[string]any, error) {
	addr := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}
	base, err := addr.BaseURL(ctx, sink.Connector, conn)
	if err != nil {
		return nil, err
	}
	authHeader, err := addr.Authorization(ctx, conn)
	if err != nil {
		return nil, err
	}
	baseClient := &http.Client{Timeout: 30 * time.Second}
	if c.Egress != nil {
		baseClient = c.Egress.Client(30 * time.Second)
	}
	httpClient := addr.Client(ctx, baseClient)

	rc := sink.Reconcile
	method := strings.ToUpper(strings.TrimSpace(rc.Method))
	if method == "" {
		method = http.MethodGet
	}
	pkField := strings.TrimSpace(rc.PrimaryKeyField)
	if pkField == "" {
		pkField = primaryColumn(ont, sink)
	}

	doFetch := func(relPath string, body []byte) ([]byte, int, error) {
		u, uerr := base.Join(relPath)
		if uerr != nil {
			return nil, 0, uerr
		}
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, rerr := http.NewRequestWithContext(ctx, method, u.String(), rdr)
		if rerr != nil {
			return nil, 0, rerr
		}
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range conn.Headers {
			req.Header.Set(k, v)
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		resp, derr := httpClient.Do(req)
		if derr != nil {
			return nil, 0, derr
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return raw, resp.StatusCode, nil
	}

	out := make(map[string]map[string]any, len(pks))
	if strings.Contains(rc.Endpoint, "{pk}") {
		for _, pk := range pks {
			ep := strings.ReplaceAll(rc.Endpoint, "{pk}", url.PathEscape(pk))
			raw, code, ferr := doFetch(ep, nil)
			if ferr != nil {
				return nil, ferr
			}
			if code == http.StatusNotFound {
				continue
			}
			if code < 200 || code >= 300 {
				return nil, fmt.Errorf("reconcile GET %s returned HTTP %d", ep, code)
			}
			var doc map[string]any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&doc); err != nil {
				return nil, fmt.Errorf("decode reconcile response for %s: %w", pk, err)
			}
			if nested, ok := doc["mappedProps"].(map[string]any); ok {
				doc = nested
			}
			out[pk] = doc
		}
		return out, nil
	}

	var reqBody []byte
	if method == http.MethodPost {
		reqBody, _ = json.Marshal(map[string]any{"pks": pks})
	}
	raw, code, ferr := doFetch(rc.Endpoint, reqBody)
	if ferr != nil {
		return nil, ferr
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("reconcile %s %s returned HTTP %d", method, rc.Endpoint, code)
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode reconcile batch response: %w", err)
	}
	items := extractReconcileItems(doc, rc.ItemsPath)
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		pkVal := m[pkField]
		if pkVal == nil {
			pkVal = m["pk"]
		}
		if pkVal == nil {
			continue
		}
		if nested, ok := m["mappedProps"].(map[string]any); ok {
			m = nested
		}
		out[fmt.Sprint(pkVal)] = m
	}
	return out, nil
}

func extractReconcileItems(doc any, itemsPath string) []any {
	cur := doc
	if strings.TrimSpace(itemsPath) != "" {
		for _, seg := range strings.Split(strings.TrimSpace(itemsPath), ".") {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil
			}
			cur = m[seg]
		}
	}
	if arr, ok := cur.([]any); ok {
		return arr
	}
	if m, ok := cur.(map[string]any); ok {
		for _, key := range []string{"items", "data", "records"} {
			if arr, ok := m[key].([]any); ok {
				return arr
			}
		}
	}
	return nil
}

func mappedColumnsOfSink(ont *spec.CompiledOntology, sink *spec.WritebackSink) (pkCol string, cols []string) {
	pkCol = primaryColumn(ont, sink)
	ot := ont.ObjectTypes[sink.ObjectType]
	seen := map[string]bool{pkCol: true}
	cols = []string{pkCol}
	if len(sink.ColumnMapping) > 0 {
		for _, col := range sink.ColumnMapping {
			if col != "" && !seen[col] {
				seen[col] = true
				cols = append(cols, col)
			}
		}
	} else if ot != nil {
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || p.IsDerived() || p.Type.Base == spec.TVector {
				continue
			}
			col := spec.ToSnake(pn)
			if !seen[col] {
				seen[col] = true
				cols = append(cols, col)
			}
		}
	}
	slices.Sort(cols[1:])
	return pkCol, cols
}

func fetchExternalPostgres(ctx context.Context, c *Connectors, ont *spec.CompiledOntology, sink *spec.WritebackSink, conn spec.Connector, pks []string) (map[string]map[string]any, error) {
	dsn, dial, err := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}.DSN(ctx, sink.Connector, conn)
	if err != nil {
		return nil, err
	}
	t, err := openPostgres(ctx, ont, sink, dsn, dial)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	pgt := t.(*postgresTarget)
	pkCol, cols := mappedColumnsOfSink(ont, sink)
	quoted := quoteAll(cols, quotePostgres)
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s::text = ANY($1)`, strings.Join(quoted, ", "), pgt.table, quotePostgres(pkCol))
	rows, err := pgt.conn.Query(ctx, q, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]map[string]any, len(pks))
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, col := range cols {
			m[col] = vals[i]
		}
		out[fmt.Sprint(vals[0])] = m
	}
	return out, rows.Err()
}

func fetchExternalMySQL(ctx context.Context, c *Connectors, ont *spec.CompiledOntology, sink *spec.WritebackSink, conn spec.Connector, pks []string) (map[string]map[string]any, error) {
	dsn, dial, err := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}.DSN(ctx, sink.Connector, conn)
	if err != nil {
		return nil, err
	}
	t, err := openMySQL(ctx, ont, sink, dsn, dial)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	mt := t.(*mysqlTarget)
	pkCol, cols := mappedColumnsOfSink(ont, sink)
	quoted := quoteAll(cols, quoteMySQL)
	ph := make([]string, len(pks))
	args := make([]any, len(pks))
	for i, pk := range pks {
		ph[i] = "?"
		args[i] = pk
	}
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s IN (%s)`, strings.Join(quoted, ", "), mt.table, quoteMySQL(pkCol), strings.Join(ph, ", "))
	return scanSQLRows(ctx, mt.db, q, cols, args)
}

func fetchExternalMSSQL(ctx context.Context, c *Connectors, ont *spec.CompiledOntology, sink *spec.WritebackSink, conn spec.Connector, pks []string) (map[string]map[string]any, error) {
	dsn, dial, err := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}.DSN(ctx, sink.Connector, conn)
	if err != nil {
		return nil, err
	}
	db, err := indexer.OpenMSSQL(ctx, dsn, dial)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	pkCol, cols := mappedColumnsOfSink(ont, sink)
	quoted := quoteAll(cols, quoteMSSQL)
	ph := make([]string, len(pks))
	args := make([]any, len(pks))
	for i, pk := range pks {
		name := fmt.Sprintf("p%d", i+1)
		ph[i] = "@" + name
		args[i] = sql.Named(name, pk)
	}
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s IN (%s)`, strings.Join(quoted, ", "), mssqlTableIdent(sink.TargetTable), quoteMSSQL(pkCol), strings.Join(ph, ", "))
	return scanSQLRows(ctx, db, q, cols, args)
}

func scanSQLRows(ctx context.Context, db *sql.DB, query string, cols []string, args []any) (map[string]map[string]any, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]any{}
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, col := range cols {
			if b, ok := raw[i].([]byte); ok {
				m[col] = string(b)
			} else {
				m[col] = raw[i]
			}
		}
		out[fmt.Sprint(m[cols[0]])] = m
	}
	return out, rows.Err()
}
