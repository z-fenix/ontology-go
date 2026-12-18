package search

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// DefaultBatchSize is Sink.BatchSize's default.
const DefaultBatchSize = 500

// AttachmentTextReader extracts indexable text from a bound S3 attachment.
type AttachmentTextReader interface {
	ExtractAttachmentText(ctx context.Context, ontology, attachmentID string) (string, error)
}

// Sink keeps OpenSearch in sync with the materialized obj.* tables (Spec 4.2).
type Sink struct {
	DB          *pgxpool.Pool
	Client      *Client
	Embedder    Embedder
	Attachments AttachmentTextReader
	BatchSize   int
}

func (s *Sink) batch() int {
	if s.BatchSize > 0 {
		return s.BatchSize
	}
	return DefaultBatchSize
}

func (s *Sink) embedderDim() int {
	if s.Embedder != nil {
		return s.Embedder.Dimensions()
	}
	return 0
}

// SyncResult reports one object type's sync.
type SyncResult struct {
	ObjectType string `json:"objectType"`
	Indexed    int    `json:"indexed"`
	Deleted    int    `json:"deleted"`
	Rebuilt    bool   `json:"rebuilt,omitempty"`
	Error      string `json:"error,omitempty"`
}

type searchCursor struct {
	ts          *time.Time
	pk          string
	mappingHash string
}

func (s *Sink) loadCursor(ctx context.Context, ont, typ string) (searchCursor, error) {
	var c searchCursor
	var pk, hash *string
	err := s.DB.QueryRow(ctx, `SELECT cursor_ts, cursor_pk, mapping_hash FROM indexer.search_state WHERE org_id = $1 AND ontology = $2 AND object_type = $3`,
		tenant.OrgFrom(ctx), ont, typ).Scan(&c.ts, &pk, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return searchCursor{}, nil
	}
	if pk != nil {
		c.pk = *pk
	}
	if hash != nil {
		c.mappingHash = *hash
	}
	return c, err
}

func (s *Sink) saveCursor(ctx context.Context, ont, typ string, c searchCursor, runErr error) error {
	var msg *string
	if runErr != nil {
		m := runErr.Error()
		msg = &m
	}
	var hash *string
	if c.mappingHash != "" {
		h := c.mappingHash
		hash = &h
	}
	_, err := s.DB.Exec(ctx, `
INSERT INTO indexer.search_state (org_id, ontology, object_type, cursor_ts, cursor_pk, mapping_hash, last_run_at, last_error)
VALUES ($1, $2, $3, $4, $5, $6, now(), $7)
ON CONFLICT (org_id, ontology, object_type) DO UPDATE SET
  cursor_ts = EXCLUDED.cursor_ts,
  cursor_pk = EXCLUDED.cursor_pk,
  mapping_hash = COALESCE(EXCLUDED.mapping_hash, indexer.search_state.mapping_hash),
  last_run_at = now(),
  last_error = EXCLUDED.last_error`, tenant.OrgFrom(ctx), ont, typ, c.ts, c.pk, hash, msg)
	return err
}

// indexableColumns returns the Postgres columns to read for ot, and the vector(N)+derivedFrom
// properties among them (whose source text column is also in the list).
func indexableColumns(ot *spec.ObjectType) (cols []string, vectors []*spec.Property) {
	for _, name := range ot.PropertyOrder {
		p := ot.Properties[name]
		if p == nil || !p.Indexable() {
			continue
		}
		if p.Type.Base == spec.TVector {
			if p.DerivedFrom != "" {
				vectors = append(vectors, p)
			}
			continue
		}
		cols = append(cols, objstore.ColumnName(p))
	}
	return cols, vectors
}

// SyncObjectType indexes every obj.<table> row of typ changed since the last sync, automatically
// evolving mappings (in-place when additive, blue-green physical index + alias swap when breaking).
func (s *Sink) SyncObjectType(ctx context.Context, ont *spec.CompiledOntology, typ string) (res SyncResult, err error) {
	res = SyncResult{ObjectType: typ}
	ot := ont.ObjectTypes[typ]
	if ot == nil || ot.Search == nil || !ot.Search.Enabled {
		return res, nil
	}
	start := time.Now()
	defer func() {
		metrics.ObserveIndexerSync(metrics.IndexerSource{Org: tenant.OrgFrom(ctx), Ontology: ont.APIName, Source: "search:" + typ}, "incremental", metrics.IndexerRowCounts{Inserted: res.Indexed, Deleted: res.Deleted}, err, time.Since(start))
	}()

	alias := IndexName(tenant.OrgFrom(ctx), ont.APIName, typ)
	settings, mappings, err := BuildMapping(ot, s.embedderDim())
	if err != nil {
		return res, err
	}
	wantHash, err := MappingHash(settings, mappings)
	if err != nil {
		return res, err
	}
	cur, err := s.loadCursor(ctx, ont.APIName, typ)
	if err != nil {
		return res, err
	}

	targetIndex := alias
	needSwap := false
	var oldTargets []string
	var isBare bool

	switch {
	case cur.mappingHash == "":
		if err := s.Client.EnsureIndex(ctx, alias, settings, mappings); err != nil {
			return res, fmt.Errorf("ensure index %s: %w", alias, err)
		}
		cur.mappingHash = wantHash
	case cur.mappingHash == wantHash:
		if err := s.Client.EnsureIndex(ctx, alias, settings, mappings); err != nil {
			return res, fmt.Errorf("ensure index %s: %w", alias, err)
		}
	default:
		// Schema/search config changed since last sync: try additive _mapping update first.
		if uerr := s.Client.UpdateMapping(ctx, alias, mappings); uerr == nil {
			// Reset cursor so existing objects backfill any newly added indexable columns.
			cur = searchCursor{mappingHash: wantHash}
		} else {
			// Incompatible mapping change (e.g. analyzer or keyword->text): blue-green rebuild.
			oldTargets, isBare, err = s.Client.AliasTargets(ctx, alias)
			if err != nil {
				return res, fmt.Errorf("inspect alias %s: %w", alias, err)
			}
			targetIndex = PhysicalIndexName(alias, wantHash)
			if err := s.Client.DeleteIndex(ctx, targetIndex); err != nil {
				return res, fmt.Errorf("reset staging index %s: %w", targetIndex, err)
			}
			if err := s.Client.EnsureIndex(ctx, targetIndex, settings, mappings); err != nil {
				return res, fmt.Errorf("create staging index %s: %w", targetIndex, err)
			}
			cur = searchCursor{mappingHash: wantHash}
			needSwap = true
			res.Rebuilt = true
		}
	}

	cols, vectors := indexableColumns(ot)
	for {
		rows, next, rerr := s.readBatch(ctx, ot, cols, cur, s.batch())
		if rerr != nil {
			err = rerr
			break
		}
		if len(rows) == 0 {
			break
		}
		next.mappingHash = wantHash
		ops, ierr := s.buildOps(ctx, ont.APIName, ot, targetIndex, vectors, rows, needSwap)
		if ierr != nil {
			err = ierr
			break
		}
		if len(ops) > 0 {
			results, berr := s.Client.Bulk(ctx, ops)
			if berr != nil {
				err = berr
				break
			}
			var failed []string
			for _, r := range results {
				if r.Error != "" && r.Status != 404 {
					failed = append(failed, fmt.Sprintf("%s(status=%d): %s", r.ID, r.Status, r.Error))
				}
			}
			if len(failed) > 0 {
				err = fmt.Errorf("opensearch bulk failed for %d doc(s) (first: %s)", len(failed), failed[0])
				break
			}
		}
		for _, r := range rows {
			if r.deleted {
				if !needSwap {
					res.Deleted++
				}
			} else {
				res.Indexed++
			}
		}
		cur = next
		if !needSwap {
			if serr := s.saveCursor(ctx, ont.APIName, typ, cur, nil); serr != nil {
				err = serr
				break
			}
		}
		if len(rows) < s.batch() {
			break
		}
	}
	if err == nil && needSwap {
		if serr := s.Client.SwapAlias(ctx, alias, targetIndex, oldTargets, isBare); serr != nil {
			err = fmt.Errorf("swap alias %s -> %s: %w", alias, targetIndex, serr)
		} else {
			err = s.saveCursor(ctx, ont.APIName, typ, cur, nil)
		}
	} else if err == nil && cur.ts == nil {
		// Table was empty, still persist mapping_hash so we know the index matches wantHash.
		err = s.saveCursor(ctx, ont.APIName, typ, cur, nil)
	}
	if err != nil && !needSwap {
		_ = s.saveCursor(ctx, ont.APIName, typ, cur, err)
	}
	return res, err
}

// SyncAll runs SyncObjectType for every object type that has search.enabled: true.
func (s *Sink) SyncAll(ctx context.Context, ont *spec.CompiledOntology) []SyncResult {
	var out []SyncResult
	for name, ot := range ont.ObjectTypes {
		if ot.Search == nil || !ot.Search.Enabled {
			continue
		}
		res, err := s.SyncObjectType(ctx, ont, name)
		if err != nil {
			res.Error = err.Error()
		}
		out = append(out, res)
	}
	return out
}

type objRow struct {
	pk      string
	deleted bool
	ts      time.Time
	values  map[string]any
}

func (s *Sink) readBatch(ctx context.Context, ot *spec.ObjectType, cols []string, cur searchCursor, limit int) ([]objRow, searchCursor, error) {
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + c + `"`
	}
	selectList := `"_pk", "_deleted", "_updated_at"`
	if len(quoted) > 0 {
		selectList += ", " + joinComma(quoted)
	}
	orgID := tenant.OrgFrom(ctx)
	var sql string
	var args []any
	if ot.TenantScope.Effective() == spec.TenantScopeShared {
		if cur.ts == nil {
			sql = fmt.Sprintf(`SELECT %s FROM %s ORDER BY "_updated_at", "_pk" LIMIT $1`, selectList, ot.TableName)
			args = []any{limit}
		} else {
			sql = fmt.Sprintf(`SELECT %s FROM %s WHERE ("_updated_at", "_pk") > ($1, $2) ORDER BY "_updated_at", "_pk" LIMIT $3`,
				selectList, ot.TableName)
			args = []any{*cur.ts, cur.pk, limit}
		}
	} else {
		if cur.ts == nil {
			sql = fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 ORDER BY "_updated_at", "_pk" LIMIT $2`, selectList, ot.TableName)
			args = []any{orgID, limit}
		} else {
			sql = fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND ("_updated_at", "_pk") > ($2, $3) ORDER BY "_updated_at", "_pk" LIMIT $4`,
				selectList, ot.TableName)
			args = []any{orgID, *cur.ts, cur.pk, limit}
		}
	}
	rows, err := s.DB.Query(ctx, sql, args...)
	if err != nil {
		return nil, cur, err
	}
	defer rows.Close()
	var out []objRow
	next := cur
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, cur, err
		}
		r := objRow{pk: vals[0].(string), deleted: vals[1].(bool), ts: vals[2].(time.Time), values: map[string]any{}}
		for i, c := range cols {
			r.values[c] = vals[3+i]
		}
		out = append(out, r)
		next = searchCursor{ts: &r.ts, pk: r.pk, mappingHash: cur.mappingHash}
	}
	return out, next, rows.Err()
}

func joinComma(ss []string) string {
	out := ss[0]
	for _, s := range ss[1:] {
		out += ", " + s
	}
	return out
}

func (s *Sink) buildOps(ctx context.Context, ontology string, ot *spec.ObjectType, index string, vectors []*spec.Property, rows []objRow, skipDeletes bool) ([]BulkOp, error) {
	var ops []BulkOp
	var liveRows []objRow
	for _, r := range rows {
		if r.deleted {
			if !skipDeletes {
				ops = append(ops, BulkOp{Index: index, ID: r.pk, Delete: true})
			}
			continue
		}
		doc := map[string]any{"_pk": r.pk}
		for col, v := range r.values {
			doc[col] = jsonable(v)
		}
		ops = append(ops, BulkOp{Index: index, ID: r.pk, Doc: doc})
		liveRows = append(liveRows, r)
	}
	if s.Embedder == nil || len(liveRows) == 0 {
		return ops, nil
	}
	// Map liveRows indices back to ops indices where !op.Delete.
	liveOpIdx := make([]int, 0, len(liveRows))
	for i := range ops {
		if !ops[i].Delete {
			liveOpIdx = append(liveOpIdx, i)
		}
	}
	for _, vp := range vectors {
		srcProp := ot.Properties[vp.DerivedFrom]
		srcCol := objstore.ColumnName(srcProp)
		vecCol := objstore.ColumnName(vp)
		var texts []string
		var opTargets []int
		for li, r := range liveRows {
			text, _ := r.values[srcCol].(string)
			if text == "" {
				continue
			}
			if srcProp != nil && srcProp.Type.Base == spec.TAttachment {
				if s.Attachments == nil {
					continue
				}
				extracted, err := s.Attachments.ExtractAttachmentText(ctx, ontology, text)
				if err != nil {
					return nil, fmt.Errorf("extract attachment %s for %s.%s: %w", text, ot.APIName, vp.APIName, err)
				}
				if extracted == "" {
					continue
				}
				text = extracted
			}
			texts = append(texts, text)
			opTargets = append(opTargets, liveOpIdx[li])
		}
		if len(texts) == 0 {
			continue
		}
		vecs, err := s.Embedder.Embed(ctx, texts)
		if err != nil {
			return nil, fmt.Errorf("embed %s.%s: %w", ot.APIName, vp.APIName, err)
		}
		for j, target := range opTargets {
			ops[target].Doc[vecCol] = vecs[j]
		}
	}
	return ops, nil
}

func jsonable(v any) any {
	if t, ok := v.(time.Time); ok {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return v
}
