package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/lease"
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

	// indexed are, by type, the objects past the stored cursor that are in the index already, with the time of their
	// last change. See settled.
	indexed map[string]map[string]time.Time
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

// settled returns the time before which no change is still to come. Objects carry the time at which the transaction
// that changed them began, and become visible when it ends, which can be an hour later for a pipeline. The stored
// cursor stays before that time, or such changes would be passed over. (PostgreSQL shows a login only the transactions
// of its own; the services share one.)
func (s *Sink) settled(ctx context.Context) (t time.Time, err error) {
	err = s.DB.QueryRow(ctx, `
SELECT LEAST(now() - interval '1 second', min(xact_start)) FROM pg_stat_activity
WHERE datname = current_database() AND backend_type = 'client backend' AND pid <> pg_backend_pid()`).Scan(&t)
	return t, err
}

func saveCursor(ctx context.Context, tx pgx.Tx, ont, typ string, c searchCursor, runErr error) error {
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
	_, err := tx.Exec(ctx, `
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
// evolving mappings (in-place when additive, blue-green physical index + alias swap when breaking). While it writes to
// OpenSearch a transaction is open that keeps another replica from taking over, see lease.Guard.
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

	settled, err := s.settled(ctx)
	if err != nil {
		return res, err
	}
	key := tenant.OrgFrom(ctx) + "/" + ont.APIName + "/" + typ
	indexed := s.indexed[key]
	if cur.mappingHash != wantHash {
		indexed = nil // every object is indexed again
	}

	targetIndex := alias
	needSwap := false
	var oldTargets []string
	var isBare bool
	var retiredOldAlias string
	var retiredOldType string

	switch {
	case cur.mappingHash == "":
		// Check whether a previous apiName from renameObjectType already has an OpenSearch index/alias
		// so we can perform an atomic alias switch or blue-green swap with zero downtime.
		migratedAlias := false
		for _, prevName := range ot.PreviousAPINames {
			prevAlias := IndexName(tenant.OrgFrom(ctx), ont.APIName, prevName)
			prevCur, perr := s.loadCursor(ctx, ont.APIName, prevName)
			if perr != nil {
				continue
			}
			pTargets, pBare, terr := s.Client.AliasTargets(ctx, prevAlias)
			if terr != nil || (len(pTargets) == 0 && !pBare) {
				continue
			}
			if prevCur.mappingHash == wantHash && len(pTargets) > 0 && !pBare {
				// Exact same physical index & mapping: atomically attach new alias and detach old alias.
				if err := lease.InTx(ctx, s.DB, func(tx pgx.Tx) error {
					actions := []map[string]any{
						{"add": map[string]any{"index": pTargets[0], "alias": alias}},
						{"remove": map[string]any{"index": pTargets[0], "alias": prevAlias}},
					}
					rawBody, merr := json.Marshal(map[string]any{"actions": actions})
					if merr != nil {
						return merr
					}
					if _, derr := s.Client.do(ctx, http.MethodPost, "/_aliases", "application/json", rawBody); derr != nil {
						return fmt.Errorf("migrate search alias %s -> %s: %w", prevAlias, alias, derr)
					}
					if serr := saveCursor(ctx, tx, ont.APIName, typ, prevCur, nil); serr != nil {
						return serr
					}
					_, _ = tx.Exec(ctx, `DELETE FROM indexer.search_state WHERE org_id = $1 AND ontology = $2 AND object_type = $3`,
						tenant.OrgFrom(ctx), ont.APIName, prevName)
					return nil
				}); err != nil {
					return res, err
				}
				cur = prevCur
				migratedAlias = true
				break
			}
			// Bare index or changed mapping: build blue-green staging index, then atomically swap alias
			// and retire the superseded old alias/index.
			oldTargets, isBare = pTargets, pBare
			retiredOldAlias = prevAlias
			retiredOldType = prevName
			targetIndex = PhysicalIndexName(alias, wantHash)
			if err := lease.InTx(ctx, s.DB, func(pgx.Tx) error {
				if err := s.Client.DeleteIndex(ctx, targetIndex); err != nil {
					return fmt.Errorf("reset staging index %s: %w", targetIndex, err)
				}
				if err := s.Client.EnsureIndex(ctx, targetIndex, settings, mappings); err != nil {
					return fmt.Errorf("create staging index %s: %w", targetIndex, err)
				}
				return nil
			}); err != nil {
				return res, err
			}
			cur = searchCursor{mappingHash: wantHash}
			needSwap = true
			res.Rebuilt = true
			migratedAlias = true
			break
		}
		if !migratedAlias {
			if err := s.Client.EnsureIndex(ctx, alias, settings, mappings); err != nil {
				return res, fmt.Errorf("ensure index %s: %w", alias, err)
			}
			cur.mappingHash = wantHash
		}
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
			if err := lease.InTx(ctx, s.DB, func(pgx.Tx) error {
				if err := s.Client.DeleteIndex(ctx, targetIndex); err != nil {
					return fmt.Errorf("reset staging index %s: %w", targetIndex, err)
				}
				if err := s.Client.EnsureIndex(ctx, targetIndex, settings, mappings); err != nil {
					return fmt.Errorf("create staging index %s: %w", targetIndex, err)
				}
				return nil
			}); err != nil {
				return res, err
			}
			cur = searchCursor{mappingHash: wantHash}
			needSwap = true
			res.Rebuilt = true
		}
	}

	cols, vectors := indexableColumns(ot)
	stored, unsettled := cur, map[string]time.Time{} // what the next run starts from, see settled
	for {
		rows, next, rerr := s.readBatch(ctx, ot, cols, cur, s.batch())
		if rerr != nil {
			err = rerr
			break
		}
		if len(rows) == 0 {
			break
		}
		read, upTo, late := len(rows), stored, map[string]time.Time{}
		for _, r := range rows {
			if r.ts.Before(settled) {
				upTo = searchCursor{ts: &r.ts, pk: r.pk, mappingHash: wantHash}
			} else {
				late[r.pk] = r.ts
			}
		}
		rows = slices.DeleteFunc(rows, func(r objRow) bool { return indexed[r.pk].Equal(r.ts) })
		ops, ierr := s.buildOps(ctx, ont.APIName, ot, targetIndex, vectors, rows, needSwap)
		if ierr != nil {
			err = ierr
			break
		}
		if err = lease.InTx(ctx, s.DB, func(tx pgx.Tx) error {
			if err := s.bulk(ctx, ops); err != nil || needSwap {
				return err
			}
			return saveCursor(ctx, tx, ont.APIName, typ, upTo, nil)
		}); err != nil {
			break
		}
		stored = upTo
		maps.Copy(unsettled, late)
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
		if read < s.batch() {
			break
		}
	}
	if err == nil && (needSwap || stored.ts == nil) {
		err = lease.InTx(ctx, s.DB, func(tx pgx.Tx) error {
			if needSwap {
				if retiredOldAlias != "" {
					if err := s.Client.SwapAlias(ctx, alias, targetIndex, nil, false); err != nil {
						return fmt.Errorf("attach alias %s -> %s: %w", alias, targetIndex, err)
					}
					if isBare {
						_ = s.Client.DeleteIndex(ctx, retiredOldAlias)
					} else if len(oldTargets) > 0 {
						var rem []map[string]any
						for _, otIdx := range oldTargets {
							rem = append(rem, map[string]any{"remove": map[string]any{"index": otIdx, "alias": retiredOldAlias}})
						}
						if rawBody, merr := json.Marshal(map[string]any{"actions": rem}); merr == nil {
							_, _ = s.Client.do(ctx, http.MethodPost, "/_aliases", "application/json", rawBody)
						}
						for _, otIdx := range oldTargets {
							if otIdx != targetIndex {
								_ = s.Client.DeleteIndex(ctx, otIdx)
							}
						}
					}
					if retiredOldType != "" {
						_, _ = tx.Exec(ctx, `DELETE FROM indexer.search_state WHERE org_id = $1 AND ontology = $2 AND object_type = $3`,
							tenant.OrgFrom(ctx), ont.APIName, retiredOldType)
					}
				} else if err := s.Client.SwapAlias(ctx, alias, targetIndex, oldTargets, isBare); err != nil {
					return fmt.Errorf("swap alias %s -> %s: %w", alias, targetIndex, err)
				}
			}
			// Also if the table was empty: the mapping_hash tells that the index matches wantHash.
			return saveCursor(ctx, tx, ont.APIName, typ, stored, nil)
		})
	}
	if err != nil && needSwap {
		return res, err // the index in use is as it was
	}
	if s.indexed == nil {
		s.indexed = map[string]map[string]time.Time{}
	}
	if err != nil {
		for pk, ts := range indexed {
			if _, again := unsettled[pk]; !again {
				unsettled[pk] = ts
			}
		}
		_ = lease.InTx(ctx, s.DB, func(tx pgx.Tx) error { return saveCursor(ctx, tx, ont.APIName, typ, stored, err) })
	}
	s.indexed[key] = unsettled
	return res, err
}

func (s *Sink) bulk(ctx context.Context, ops []BulkOp) error {
	if len(ops) == 0 {
		return nil
	}
	results, err := s.Client.Bulk(ctx, ops)
	if err != nil {
		return err
	}
	var failed []string
	for _, r := range results {
		if r.Error != "" && r.Status != 404 {
			failed = append(failed, fmt.Sprintf("%s(status=%d): %s", r.ID, r.Status, r.Error))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("opensearch bulk failed for %d doc(s) (first: %s)", len(failed), failed[0])
	}
	return nil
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
