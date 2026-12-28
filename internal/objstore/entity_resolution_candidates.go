package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	DefaultBlockingMaxObjects    = 100000
	HardBlockingMaxObjects       = 250000
	DefaultBlockingMaxPairs      = 50000
	HardBlockingMaxPairs         = 200000
	CandidateStatusPendingReview = "PENDING_REVIEW"
	CandidateStatusMerged        = "MERGED"
	CandidateStatusDismissed     = "DISMISSED"
)

// ErrPgTrgmUnavailable is returned when TRIGRAM blocking requires PostgreSQL's pg_trgm extension
// and it is not installed in the target database (fail closed; no brute-force fallback).
var ErrPgTrgmUnavailable = errors.New("postgresql pg_trgm extension is required for trigram blocking")

// EntityBlockingScanOptions bounds SQL blocking candidate generation.
type EntityBlockingScanOptions struct {
	MaxObjects               int
	MaxCandidatePairs        int
	AutoTrigramMinSimilarity float64
}

// EntityBlockingPair holds one canonical candidate pair (LeftPK < RightPK) and its match-field values.
type EntityBlockingPair struct {
	LeftPK     string
	RightPK    string
	LeftProps  map[string]any
	RightProps map[string]any
}

// EntityBlockingScanResult is returned by Store.ScanEntityBlockingPairs.
type EntityBlockingScanResult struct {
	ScannedObjects int
	CandidatePairs []EntityBlockingPair
	Truncated      bool
}

// EntityCandidateFieldScore stores per-field score metadata in edits.entity_resolution_candidate
// without persisting raw sensitive property values at rest.
type EntityCandidateFieldScore struct {
	Property string  `json:"property"`
	Matcher  string  `json:"matcher"`
	Weight   float64 `json:"weight"`
	Score    float64 `json:"score"`
}

// EntityCandidateWrite represents one candidate pair produced by a blocking scan.
type EntityCandidateWrite struct {
	LeftPK          string
	RightPK         string
	Score           float64
	FieldScores     []EntityCandidateFieldScore
	PairFingerprint string
}

// EntityCandidateRow mirrors one row in edits.entity_resolution_candidate.
type EntityCandidateRow struct {
	OrgID           string                      `json:"orgId"`
	Ontology        string                      `json:"ontology"`
	ObjectType      string                      `json:"objectType"`
	LeftPK          string                      `json:"leftPk"`
	RightPK         string                      `json:"rightPk"`
	Score           float64                     `json:"score"`
	FieldScores     []EntityCandidateFieldScore `json:"fieldScores"`
	Status          string                      `json:"status"`
	PairFingerprint string                      `json:"pairFingerprint"`
	DecidedBy       string                      `json:"decidedBy,omitempty"`
	DecidedAt       *time.Time                  `json:"decidedAt,omitempty"`
	DecisionReason  string                      `json:"decisionReason,omitempty"`
	MergeID         string                      `json:"mergeId,omitempty"`
	ScannedAt       time.Time                   `json:"scannedAt"`
	UpdatedAt       time.Time                   `json:"updatedAt"`
}

// EntityScanStats summarizes how one blocking scan affected edits.entity_resolution_candidate.
type EntityScanStats struct {
	NewlyCreated        int
	UpdatedPending      int
	Reactivated         int
	SuppressedDismissed int
	SkippedMerged       int
	PrunedStale         int
}

// SurvivorshipFieldDecision explains the winner selected for one property under entityResolution.survivorship.
type SurvivorshipFieldDecision struct {
	Property    string `json:"property"`
	Strategy    string `json:"strategy"`
	WinnerPK    string `json:"winnerPk"`
	SourceID    string `json:"sourceId,omitempty"`
	Value       any    `json:"-"`
	Cipher      bool   `json:"cipher,omitempty"`
	Explanation string `json:"explanation"`
}

// CanonicalPair orders two primary keys lexicographically so leftPK < rightPK.
func CanonicalPair(a, b string) (string, string) {
	if a <= b {
		return a, b
	}
	return b, a
}

// ComputeEntityPairFingerprint hashes normalized match-field values of a canonical pair (leftPK < rightPK)
// using SHA-256 so dismissed pairs stay suppressed until any matched property changes.
func ComputeEntityPairFingerprint(ot *spec.ObjectType, leftProps, rightProps map[string]any) string {
	type fpEntry struct {
		Property string `json:"p"`
		Left     string `json:"l"`
		Right    string `json:"r"`
	}
	if ot == nil || ot.EntityResolution == nil {
		sum := sha256.Sum256(nil)
		return hex.EncodeToString(sum[:])
	}
	entries := make([]fpEntry, 0, len(ot.EntityResolution.MatchFields))
	for _, mf := range ot.EntityResolution.MatchFields {
		entries = append(entries, fpEntry{
			Property: mf.Property,
			Left:     normalizeFingerprintValue(leftProps[mf.Property]),
			Right:    normalizeFingerprintValue(rightProps[mf.Property]),
		})
	}
	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func normalizeFingerprintValue(v any) string {
	if v == nil {
		return "<null>"
	}
	switch x := v.(type) {
	case string:
		return strings.ToLower(strings.TrimSpace(x))
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	default:
		return strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
	}
}

func (s *Store) withWriteDB(ctx context.Context, fn func(db DB) error) error {
	if pool, ok := s.db.(*pgxpool.Pool); ok {
		return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
			return fn(tx)
		})
	}
	return fn(s.db)
}

func effectiveBlockingKeys(ot *spec.ObjectType, opts EntityBlockingScanOptions) []spec.EntityBlockingKey {
	er := ot.EntityResolution
	if len(er.BlockingKeys) > 0 {
		return er.BlockingKeys
	}
	autoSim := opts.AutoTrigramMinSimilarity
	if autoSim <= 0 || autoSim > 1 {
		autoSim = math.Max(0.15, math.Min(0.5, er.EffectiveThreshold()*0.35))
	}
	keys := make([]spec.EntityBlockingKey, 0, len(er.MatchFields))
	for _, mf := range er.MatchFields {
		prop := ot.Properties[mf.Property]
		if prop == nil {
			continue
		}
		if strings.EqualFold(mf.Matcher, "exact") || prop.Type.Base != spec.TString {
			keys = append(keys, spec.EntityBlockingKey{
				Kind:     spec.BlockingKeyExact,
				Property: mf.Property,
			})
		} else {
			keys = append(keys, spec.EntityBlockingKey{
				Kind:          spec.BlockingKeyTrigram,
				Property:      mf.Property,
				MinSimilarity: autoSim,
			})
		}
	}
	return keys
}

// ScanEntityBlockingPairs executes SQL-pushed candidate blocking on obj.<table_name> (using EXACT,
// NORMALIZED_PREFIX, and PostgreSQL pg_trgm TRIGRAM predicates) so entity resolution scales past 100,000+ objects.
func (s *Store) ScanEntityBlockingPairs(
	ctx context.Context,
	ont *spec.CompiledOntology,
	objectType string,
	opts EntityBlockingScanOptions,
) (*EntityBlockingScanResult, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: store is not initialized", ErrUnsupported)
	}
	m, err := meta(ont, objectType)
	if err != nil {
		return nil, err
	}
	if m.ot.EntityResolution == nil || !m.ot.EntityResolution.Enabled {
		return nil, fmt.Errorf("%w: entityResolution is not enabled on %s", ErrUnsupported, objectType)
	}
	if !m.ot.HasMaterializedTable() {
		return nil, fmt.Errorf("%w: virtual object type %s does not support entity resolution", ErrUnsupported, objectType)
	}

	maxObjects := opts.MaxObjects
	if maxObjects <= 0 {
		maxObjects = DefaultBlockingMaxObjects
	}
	if maxObjects > HardBlockingMaxObjects {
		maxObjects = HardBlockingMaxObjects
	}
	maxPairs := opts.MaxCandidatePairs
	if maxPairs <= 0 {
		maxPairs = DefaultBlockingMaxPairs
	}
	if maxPairs > HardBlockingMaxPairs {
		maxPairs = HardBlockingMaxPairs
	}

	keys := effectiveBlockingKeys(m.ot, opts)
	needsTrgm := false
	for _, bk := range keys {
		if bk.Kind == spec.BlockingKeyTrigram {
			needsTrgm = true
			break
		}
	}

	// Collect deduplicated columns needed in the CTE scope (blockingKeys + matchFields).
	scopeColNames := make([]string, 0)
	scopeColSet := make(map[string]bool)
	addCol := func(propName string) (column, error) {
		c, err := m.lookup(propName)
		if err != nil {
			return column{}, err
		}
		if !scopeColSet[c.name] {
			scopeColSet[c.name] = true
			scopeColNames = append(scopeColNames, c.name)
		}
		return c, nil
	}

	matchCols := make([]column, 0, len(m.ot.EntityResolution.MatchFields))
	for _, mf := range m.ot.EntityResolution.MatchFields {
		c, err := addCol(mf.Property)
		if err != nil {
			return nil, err
		}
		matchCols = append(matchCols, c)
	}

	type resolvedKey struct {
		bk  spec.EntityBlockingKey
		col column
	}
	resolvedKeys := make([]resolvedKey, 0, len(keys))
	for _, bk := range keys {
		c, err := addCol(bk.Property)
		if err != nil {
			return nil, err
		}
		resolvedKeys = append(resolvedKeys, resolvedKey{bk: bk, col: c})
	}
	sort.Strings(scopeColNames)

	orgID := tenant.OrgFrom(ctx)
	res := &EntityBlockingScanResult{CandidatePairs: []EntityBlockingPair{}}

	err = s.withReadDB(ctx, func(db DB) error {
		if needsTrgm {
			var hasTrgm bool
			if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm')`).Scan(&hasTrgm); err != nil {
				return err
			}
			if !hasTrgm {
				return ErrPgTrgmUnavailable
			}
		}

		countSQL := fmt.Sprintf(
			`SELECT COUNT(*) FROM (SELECT 1 FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" ORDER BY "_pk" ASC LIMIT $2) scoped`,
			m.ident,
		)
		if err := db.QueryRow(ctx, countSQL, orgID, maxObjects).Scan(&res.ScannedObjects); err != nil {
			return err
		}
		if res.ScannedObjects < 2 || len(resolvedKeys) == 0 {
			return nil
		}

		scopeSelect := make([]string, 0, 1+len(scopeColNames))
		scopeSelect = append(scopeSelect, `"_pk"`)
		for _, cn := range scopeColNames {
			scopeSelect = append(scopeSelect, ident(cn))
		}

		args := []any{orgID, maxObjects}
		nextArg := func(v any) string {
			args = append(args, v)
			return fmt.Sprintf("$%d", len(args))
		}

		branches := make([]string, 0, len(resolvedKeys))
		for _, rk := range resolvedKeys {
			colIdent := ident(rk.col.name)
			switch rk.bk.Kind {
			case spec.BlockingKeyExact:
				if rk.col.prop.Type.Base == spec.TString {
					branches = append(branches, fmt.Sprintf(
						`SELECT a."_pk" AS left_pk, b."_pk" AS right_pk FROM scope a JOIN scope b ON a."_pk" < b."_pk" AND NULLIF(BTRIM(a.%[1]s), '') IS NOT NULL AND LOWER(BTRIM(a.%[1]s)) = LOWER(BTRIM(b.%[1]s))`,
						colIdent,
					))
				} else {
					branches = append(branches, fmt.Sprintf(
						`SELECT a."_pk" AS left_pk, b."_pk" AS right_pk FROM scope a JOIN scope b ON a."_pk" < b."_pk" AND a.%[1]s IS NOT NULL AND a.%[1]s = b.%[1]s`,
						colIdent,
					))
				}
			case spec.BlockingKeyNormalizedPrefix:
				prefArg := nextArg(rk.bk.PrefixLength)
				exprA := fmt.Sprintf(`LEFT(REGEXP_REPLACE(LOWER(BTRIM(a.%s::text)), '\s+', ' ', 'g'), %s)`, colIdent, prefArg)
				exprB := fmt.Sprintf(`LEFT(REGEXP_REPLACE(LOWER(BTRIM(b.%s::text)), '\s+', ' ', 'g'), %s)`, colIdent, prefArg)
				branches = append(branches, fmt.Sprintf(
					`SELECT a."_pk" AS left_pk, b."_pk" AS right_pk FROM scope a JOIN scope b ON a."_pk" < b."_pk" AND NULLIF(%s, '') IS NOT NULL AND %s = %s`,
					exprA, exprA, exprB,
				))
			case spec.BlockingKeyTrigram:
				simArg := nextArg(rk.bk.MinSimilarity)
				branches = append(branches, fmt.Sprintf(
					`SELECT a."_pk" AS left_pk, b."_pk" AS right_pk FROM scope a JOIN scope b ON a."_pk" < b."_pk" AND NULLIF(BTRIM(a.%[1]s), '') IS NOT NULL AND NULLIF(BTRIM(b.%[1]s), '') IS NOT NULL AND similarity(LOWER(a.%[1]s), LOWER(b.%[1]s)) >= %[2]s`,
					colIdent, simArg,
				))
			}
		}

		outSelect := make([]string, 0, 2+2*len(matchCols))
		outSelect = append(outSelect, `a."_pk"`, `b."_pk"`)
		for _, mc := range matchCols {
			outSelect = append(outSelect, "a."+ident(mc.name))
		}
		for _, mc := range matchCols {
			outSelect = append(outSelect, "b."+ident(mc.name))
		}
		limitArg := nextArg(maxPairs + 1)

		q := fmt.Sprintf(
			`WITH scope AS (SELECT %s FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" ORDER BY "_pk" ASC LIMIT $2), `+
				`pairs AS (%s) `+
				`SELECT %s FROM pairs p JOIN scope a ON a."_pk" = p.left_pk JOIN scope b ON b."_pk" = p.right_pk ORDER BY a."_pk", b."_pk" LIMIT %s`,
			strings.Join(scopeSelect, ", "),
			m.ident,
			strings.Join(branches, " UNION "),
			strings.Join(outSelect, ", "),
			limitArg,
		)

		rows, err := db.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			if len(res.CandidatePairs) >= maxPairs {
				res.Truncated = true
				break
			}
			var leftPK, rightPK string
			leftVals := make([]any, len(matchCols))
			rightVals := make([]any, len(matchCols))
			dest := make([]any, 0, 2+2*len(matchCols))
			dest = append(dest, &leftPK, &rightPK)
			for i := range leftVals {
				dest = append(dest, &leftVals[i])
			}
			for i := range rightVals {
				dest = append(dest, &rightVals[i])
			}
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			lp := make(map[string]any, len(matchCols))
			rp := make(map[string]any, len(matchCols))
			for i, mc := range matchCols {
				lp[mc.prop.APIName] = decodeValue(mc.prop, leftVals[i])
				rp[mc.prop.APIName] = decodeValue(mc.prop, rightVals[i])
			}
			res.CandidatePairs = append(res.CandidatePairs, EntityBlockingPair{
				LeftPK:     leftPK,
				RightPK:    rightPK,
				LeftProps:  lp,
				RightProps: rp,
			})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// UpsertEntityResolutionCandidates merges a scan batch into edits.entity_resolution_candidate,
// honoring pair_fingerprint suppression for DISMISSED pairs and automatically reactivating
// DISMISSED pairs when matched property values have changed.
func (s *Store) UpsertEntityResolutionCandidates(
	ctx context.Context,
	ont *spec.CompiledOntology,
	objectType string,
	items []EntityCandidateWrite,
	completeScan bool,
) (*EntityScanStats, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: store is not initialized", ErrUnsupported)
	}
	m, err := meta(ont, objectType)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	stats := &EntityScanStats{}
	now := time.Now().UTC()

	err = s.withWriteDB(ctx, func(db DB) error {
		// Load existing candidate states for this tenant + ontology + objectType.
		existing := make(map[[2]string]struct {
			status      string
			fingerprint string
		})
		rows, err := db.Query(ctx, `
SELECT left_pk, right_pk, status, pair_fingerprint
FROM edits.entity_resolution_candidate
WHERE org_id = $1 AND ontology = $2 AND object_type = $3`,
			orgID, ont.APIName, objectType)
		if err != nil {
			return err
		}
		for rows.Next() {
			var lpk, rpk, st, fp string
			if err := rows.Scan(&lpk, &rpk, &st, &fp); err != nil {
				rows.Close()
				return err
			}
			existing[[2]string{lpk, rpk}] = struct {
				status      string
				fingerprint string
			}{status: st, fingerprint: fp}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		matchedKeys := make(map[[2]string]bool, len(items))
		for _, item := range items {
			lpk, rpk := CanonicalPair(strings.TrimSpace(item.LeftPK), strings.TrimSpace(item.RightPK))
			if lpk == "" || rpk == "" || lpk == rpk {
				continue
			}
			key := [2]string{lpk, rpk}
			matchedKeys[key] = true
			fsJSON, _ := json.Marshal(item.FieldScores)
			if len(fsJSON) == 0 {
				fsJSON = []byte("[]")
			}
			if cur, ok := existing[key]; ok {
				switch cur.status {
				case CandidateStatusMerged:
					stats.SkippedMerged++
					continue
				case CandidateStatusDismissed:
					if cur.fingerprint == item.PairFingerprint {
						stats.SuppressedDismissed++
						continue
					}
					// Matched fields changed: reactivate dismissed candidate to PENDING_REVIEW.
					if _, err := db.Exec(ctx, `
UPDATE edits.entity_resolution_candidate
SET score = $6, field_scores = $7::jsonb, status = 'PENDING_REVIEW',
    pair_fingerprint = $8, decided_by = '', decided_at = NULL, decision_reason = '',
    scanned_at = $9, updated_at = $9
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND left_pk = $4 AND right_pk = $5`,
						orgID, ont.APIName, objectType, lpk, rpk, item.Score, string(fsJSON), item.PairFingerprint, now); err != nil {
						return err
					}
					stats.Reactivated++
				default:
					if _, err := db.Exec(ctx, `
UPDATE edits.entity_resolution_candidate
SET score = $6, field_scores = $7::jsonb, pair_fingerprint = $8,
    scanned_at = $9, updated_at = $9
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND left_pk = $4 AND right_pk = $5`,
						orgID, ont.APIName, objectType, lpk, rpk, item.Score, string(fsJSON), item.PairFingerprint, now); err != nil {
						return err
					}
					stats.UpdatedPending++
				}
				continue
			}

			if _, err := db.Exec(ctx, `
INSERT INTO edits.entity_resolution_candidate
  (org_id, ontology, object_type, left_pk, right_pk, score, field_scores, status, pair_fingerprint, scanned_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, 'PENDING_REVIEW', $8, $9, $9)
ON CONFLICT (org_id, ontology, object_type, left_pk, right_pk) DO UPDATE SET
  score = EXCLUDED.score,
  field_scores = EXCLUDED.field_scores,
  pair_fingerprint = EXCLUDED.pair_fingerprint,
  scanned_at = EXCLUDED.scanned_at,
  updated_at = EXCLUDED.updated_at`,
				orgID, ont.APIName, objectType, lpk, rpk, item.Score, string(fsJSON), item.PairFingerprint, now); err != nil {
				return err
			}
			stats.NewlyCreated++
		}

		// Prune stale PENDING_REVIEW pairs whose left or right object no longer exists (or was soft-deleted).
		pruneSQL := fmt.Sprintf(`
DELETE FROM edits.entity_resolution_candidate c
WHERE c.org_id = $1 AND c.ontology = $2 AND c.object_type = $3 AND c.status = 'PENDING_REVIEW'
  AND (
    NOT EXISTS (SELECT 1 FROM %[1]s o WHERE o."_org_id" = c.org_id AND o."_pk" = c.left_pk AND NOT o."_deleted")
    OR NOT EXISTS (SELECT 1 FROM %[1]s o WHERE o."_org_id" = c.org_id AND o."_pk" = c.right_pk AND NOT o."_deleted")
  )`, m.ident)
		tag, err := db.Exec(ctx, pruneSQL, orgID, ont.APIName, objectType)
		if err != nil {
			return err
		}
		stats.PrunedStale = int(tag.RowsAffected())

		// When the scan covered all active objects without truncation, clear resolved PENDING_REVIEW pairs
		// that no longer meet the duplicate threshold (preserving DISMISSED and MERGED rows).
		if completeScan {
			for key, cur := range existing {
				if cur.status != CandidateStatusPendingReview || matchedKeys[key] {
					continue
				}
				dtag, derr := db.Exec(ctx, `
DELETE FROM edits.entity_resolution_candidate
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND left_pk = $4 AND right_pk = $5 AND status = 'PENDING_REVIEW'`,
					orgID, ont.APIName, objectType, key[0], key[1])
				if derr != nil {
					return derr
				}
				stats.PrunedStale += int(dtag.RowsAffected())
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stats, nil
}

// ListEntityResolutionCandidates returns candidate rows ordered by score descending.
func (s *Store) ListEntityResolutionCandidates(
	ctx context.Context,
	ontology, objectType, status string,
	minScore float64,
	limit, offset int,
) ([]EntityCandidateRow, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: store is not initialized", ErrUnsupported)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	status = strings.ToUpper(strings.TrimSpace(status))
	if status == "ALL" {
		status = ""
	}
	orgID := tenant.OrgFrom(ctx)
	out := make([]EntityCandidateRow, 0)

	err := s.withReadDB(ctx, func(db DB) error {
		rows, err := db.Query(ctx, `
SELECT org_id, ontology, object_type, left_pk, right_pk, score, field_scores,
       status, pair_fingerprint, decided_by, decided_at, decision_reason, merge_id, scanned_at, updated_at
FROM edits.entity_resolution_candidate
WHERE org_id = $1 AND ontology = $2 AND object_type = $3
  AND ($4 = '' OR status = $4)
  AND score >= $5
ORDER BY score DESC, left_pk ASC, right_pk ASC
LIMIT $6 OFFSET $7`,
			orgID, ontology, objectType, status, minScore, limit, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			row, err := scanEntityCandidateRow(rows)
			if err != nil {
				return err
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	return out, err
}

// DismissEntityResolutionCandidate marks a canonical candidate pair DISMISSED and locks pair_fingerprint.
func (s *Store) DismissEntityResolutionCandidate(
	ctx context.Context,
	ontology, objectType, leftPK, rightPK, fingerprint, actor, reason string,
	score float64,
	fieldScores []EntityCandidateFieldScore,
) (*EntityCandidateRow, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: store is not initialized", ErrUnsupported)
	}
	lpk, rpk := CanonicalPair(strings.TrimSpace(leftPK), strings.TrimSpace(rightPK))
	if lpk == "" || rpk == "" || lpk == rpk {
		return nil, fmt.Errorf("%w: distinct leftPk and rightPk are required", ErrInvalidEdit)
	}
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	fsJSON, _ := json.Marshal(fieldScores)
	if len(fsJSON) == 0 {
		fsJSON = []byte("[]")
	}
	var out EntityCandidateRow

	err := s.withWriteDB(ctx, func(db DB) error {
		row := db.QueryRow(ctx, `
INSERT INTO edits.entity_resolution_candidate
  (org_id, ontology, object_type, left_pk, right_pk, score, field_scores, status, pair_fingerprint,
   decided_by, decided_at, decision_reason, scanned_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, 'DISMISSED', $8, $9, $10, $11, $10, $10)
ON CONFLICT (org_id, ontology, object_type, left_pk, right_pk) DO UPDATE SET
  status = 'DISMISSED',
  pair_fingerprint = EXCLUDED.pair_fingerprint,
  decided_by = EXCLUDED.decided_by,
  decided_at = EXCLUDED.decided_at,
  decision_reason = EXCLUDED.decision_reason,
  updated_at = EXCLUDED.updated_at
RETURNING org_id, ontology, object_type, left_pk, right_pk, score, field_scores,
          status, pair_fingerprint, decided_by, decided_at, decision_reason, merge_id, scanned_at, updated_at`,
			orgID, ontology, objectType, lpk, rpk, score, string(fsJSON), fingerprint,
			strings.TrimSpace(actor), now, strings.TrimSpace(reason))
		var serr error
		out, serr = scanEntityCandidateRow(row)
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GetMergeLedgerByID fetches one merge ledger entry by ID for the active tenant.
func (s *Store) GetMergeLedgerByID(ctx context.Context, ontology, mergeID string) (*MergeLedgerRecord, error) {
	if s == nil || s.db == nil || strings.TrimSpace(mergeID) == "" {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var out *MergeLedgerRecord
	err := s.withReadDB(ctx, func(db DB) error {
		row := db.QueryRow(ctx, `
SELECT id, org_id, ontology, object_type, target_pk, source_pks, status,
       field_resolutions, target_before_props, target_before_markings, target_after_version,
       source_snapshots, migrated_links, actor, reason, merged_at, unmerged_at, unmerged_by, unmerge_reason
FROM edits.object_merge_ledger
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, strings.TrimSpace(mergeID))
		rec, err := scanMergeLedgerRow(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

func scanEntityCandidateRow(sc snapshotScanner) (EntityCandidateRow, error) {
	var r EntityCandidateRow
	var rawFS []byte
	err := sc.Scan(
		&r.OrgID, &r.Ontology, &r.ObjectType, &r.LeftPK, &r.RightPK, &r.Score, &rawFS,
		&r.Status, &r.PairFingerprint, &r.DecidedBy, &r.DecidedAt, &r.DecisionReason, &r.MergeID, &r.ScannedAt, &r.UpdatedAt,
	)
	if err != nil {
		return EntityCandidateRow{}, err
	}
	if len(rawFS) > 0 {
		_ = json.Unmarshal(rawFS, &r.FieldScores)
	}
	if r.FieldScores == nil {
		r.FieldScores = []EntityCandidateFieldScore{}
	}
	return r, nil
}

func markCandidatesMergedTx(
	ctx context.Context,
	tx pgx.Tx,
	orgID, ontology, objectType, targetPK string,
	sourcePKs []string,
	mergeID, actor, reason string,
	now time.Time,
) error {
	var tbl *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('edits.entity_resolution_candidate')::text`).Scan(&tbl); err != nil || tbl == nil {
		return nil
	}
	pks := make([]string, 0, 1+len(sourcePKs))
	pks = append(pks, targetPK)
	pks = append(pks, sourcePKs...)
	for i := 0; i < len(pks); i++ {
		for j := i + 1; j < len(pks); j++ {
			lpk, rpk := CanonicalPair(pks[i], pks[j])
			if lpk == rpk {
				continue
			}
			if _, err := tx.Exec(ctx, `
UPDATE edits.entity_resolution_candidate
SET status = 'MERGED', merge_id = $6, decided_by = $7, decided_at = $8, decision_reason = $9, updated_at = $8
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND left_pk = $4 AND right_pk = $5`,
				orgID, ontology, objectType, lpk, rpk, mergeID, strings.TrimSpace(actor), now, strings.TrimSpace(reason)); err != nil {
				return err
			}
		}
	}
	return nil
}

func reopenCandidatesUnmergedTx(
	ctx context.Context,
	tx pgx.Tx,
	orgID, ontology, mergeID, actor, reason string,
	now time.Time,
) error {
	var tbl *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('edits.entity_resolution_candidate')::text`).Scan(&tbl); err != nil || tbl == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `
UPDATE edits.entity_resolution_candidate
SET status = 'PENDING_REVIEW', merge_id = '', decided_by = $4, decided_at = $5, decision_reason = $6, updated_at = $5
WHERE org_id = $1 AND ontology = $2 AND merge_id = $3 AND status = 'MERGED'`,
		orgID, ontology, mergeID, strings.TrimSpace(actor), now, strings.TrimSpace(reason))
	return err
}

// survivorshipRowMeta captures provenance timestamps and source snapshots for one object row.
type survivorshipRowMeta struct {
	editedAt      map[string]time.Time
	editTS        *time.Time
	sourceTS      *time.Time
	updatedAt     time.Time
	sourceStates  map[string]sourceStateEntry
	pipelineIDs   []string
	pipelineProps map[string]any
}

func loadSurvivorshipMeta(ctx context.Context, db DB, m *tableMeta, pks []string) (map[string]*survivorshipRowMeta, error) {
	out := make(map[string]*survivorshipRowMeta, len(pks))
	if db == nil || len(pks) == 0 {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	q := fmt.Sprintf(`
SELECT "_pk", "_edited_props"::text, "_edit_ts", "_source_ts", "_updated_at",
       "_source_states"::text, "_pipeline_ids", COALESCE("_pipeline_props"::text, '{}')
FROM %s
WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.ident)
	rows, err := db.Query(ctx, q, orgID, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pk, rawEdited, rawStates, rawPipeProps string
		var editTS, sourceTS *time.Time
		var updatedAt time.Time
		var pipeIDs []string
		if err := rows.Scan(&pk, &rawEdited, &editTS, &sourceTS, &updatedAt, &rawStates, &pipeIDs, &rawPipeProps); err != nil {
			return nil, err
		}
		_, editedAt := decodeEditedProps(rawEdited)
		var pipeProps map[string]any
		_ = json.Unmarshal([]byte(rawPipeProps), &pipeProps)
		if pipeProps == nil {
			pipeProps = map[string]any{}
		}
		out[pk] = &survivorshipRowMeta{
			editedAt:      editedAt,
			editTS:        editTS,
			sourceTS:      sourceTS,
			updatedAt:     updatedAt,
			sourceStates:  decodeSourceStates(rawStates),
			pipelineIDs:   pipeIDs,
			pipelineProps: pipeProps,
		}
	}
	return out, rows.Err()
}

// ResolveEntitySurvivorship deterministically resolves property winners across target and sources
// according to ot.EntityResolution.Survivorship, keeping Cipher properties as opaque whole values.
func (s *Store) ResolveEntitySurvivorship(
	ctx context.Context,
	ont *spec.CompiledOntology,
	objectType string,
	target *Object,
	sources []*Object,
) (map[string]SurvivorshipFieldDecision, error) {
	var out map[string]SurvivorshipFieldDecision
	err := s.withReadDB(ctx, func(db DB) error {
		var rerr error
		out, rerr = ResolveEntitySurvivorshipTx(ctx, db, ont, objectType, target, sources)
		return rerr
	})
	return out, err
}

// ResolveEntitySurvivorshipTx resolves declarative survivorship rules using db (or nil metadata in memory).
func ResolveEntitySurvivorshipTx(
	ctx context.Context,
	db DB,
	ont *spec.CompiledOntology,
	objectType string,
	target *Object,
	sources []*Object,
) (map[string]SurvivorshipFieldDecision, error) {
	if ont == nil || target == nil {
		return nil, fmt.Errorf("%w: ontology and target object are required", ErrInvalidEdit)
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, fmt.Errorf("%w: object type %q", ErrUnknownType, objectType)
	}
	allObjs := make([]*Object, 0, 1+len(sources))
	allObjs = append(allObjs, target)
	allObjs = append(allObjs, sources...)
	pks := make([]string, 0, len(allObjs))
	for _, o := range allObjs {
		if o != nil {
			pks = append(pks, o.Ref.PK)
		}
	}

	var metaByPK map[string]*survivorshipRowMeta
	if db != nil && ot.HasMaterializedTable() {
		if m, err := meta(ont, objectType); err == nil {
			metaByPK, err = loadSurvivorshipMeta(ctx, db, m, pks)
			if err != nil {
				return nil, err
			}
		}
	}

	var sp *spec.EntitySurvivorshipPolicy
	if ot.EntityResolution != nil {
		sp = ot.EntityResolution.Survivorship
	}

	// Map configured sourcePriority names to matching datasource EffectiveID(idx) entries.
	dss := ot.EffectiveDatasources()
	resolveMatchingSourceIDs := func(priorityID string) []string {
		ids := []string{priorityID}
		for idx, ds := range dss {
			eff := ds.EffectiveID(idx)
			if eff == priorityID || ds.Connector == priorityID || ds.Dataset == priorityID {
				if !slices.Contains(ids, eff) {
					ids = append(ids, eff)
				}
			}
		}
		return ids
	}

	out := make(map[string]SurvivorshipFieldDecision)
	for _, propName := range ot.PropertyOrder {
		if propName == ot.PrimaryKey {
			continue
		}
		prop := ot.Properties[propName]
		if prop == nil || !Stored(prop) {
			continue
		}
		strategy := spec.SurvivorshipTargetPreferred
		if sp != nil {
			strategy = sp.EffectiveStrategyFor(propName)
		}
		isCipher := prop.Cipher != nil
		if isCipher && strategy == spec.SurvivorshipSourcePriority {
			strategy = spec.SurvivorshipTargetPreferred
		}

		dec := SurvivorshipFieldDecision{
			Property: propName,
			Strategy: strategy,
			WinnerPK: target.Ref.PK,
			Value:    target.Props[propName],
			Cipher:   isCipher,
		}

		switch strategy {
		case spec.SurvivorshipTargetPreferred:
			if isCipher {
				dec.Explanation = fmt.Sprintf("opaque cipher value retained from target %s", target.Ref.PK)
			} else {
				dec.Explanation = fmt.Sprintf("target value retained from %s", target.Ref.PK)
			}

		case spec.SurvivorshipNonNull:
			chosen := target
			for _, o := range allObjs {
				if o.Props[propName] != nil {
					chosen = o
					break
				}
			}
			dec.WinnerPK = chosen.Ref.PK
			dec.Value = chosen.Props[propName]
			if isCipher {
				dec.Explanation = fmt.Sprintf("opaque cipher non-null value selected from %s without decryption", chosen.Ref.PK)
			} else if chosen.Ref.PK == target.Ref.PK {
				dec.Explanation = fmt.Sprintf("target %s provides non-null value", target.Ref.PK)
			} else {
				dec.Explanation = fmt.Sprintf("non-null fallback selected from %s", chosen.Ref.PK)
			}

		case spec.SurvivorshipMostRecentEdit:
			bestObj := target
			bestTS := propertyTimestamp(target, metaByPK[target.Ref.PK], propName)
			bestHasVal := target.Props[propName] != nil
			for _, o := range allObjs[1:] {
				hasVal := o.Props[propName] != nil
				if !hasVal {
					continue
				}
				ts := propertyTimestamp(o, metaByPK[o.Ref.PK], propName)
				if !bestHasVal || ts.After(bestTS) {
					bestObj = o
					bestTS = ts
					bestHasVal = true
				}
			}
			dec.WinnerPK = bestObj.Ref.PK
			dec.Value = bestObj.Props[propName]
			if isCipher {
				if !bestTS.IsZero() {
					dec.Explanation = fmt.Sprintf("opaque cipher ciphertext from most recent edit on %s (%s) without decryption", bestObj.Ref.PK, bestTS.UTC().Format(time.RFC3339))
				} else {
					dec.Explanation = fmt.Sprintf("opaque cipher ciphertext selected from %s without decryption", bestObj.Ref.PK)
				}
			} else if !bestTS.IsZero() {
				dec.Explanation = fmt.Sprintf("most recent edit on %s at %s", bestObj.Ref.PK, bestTS.UTC().Format(time.RFC3339))
			} else {
				dec.Explanation = fmt.Sprintf("retained value from %s", bestObj.Ref.PK)
			}

		case spec.SurvivorshipSourcePriority:
			matched := false
			if sp != nil {
				for _, srcID := range sp.SourcePriority {
					candidateEffIDs := resolveMatchingSourceIDs(srcID)
					var bestObj *Object
					var bestVal any
					var bestTS time.Time
					for _, o := range allObjs {
						val, ts, ok := valueFromSource(o, metaByPK[o.Ref.PK], propName, srcID, candidateEffIDs, len(dss) == 1)
						if !ok || val == nil {
							continue
						}
						if bestObj == nil || ts.After(bestTS) {
							bestObj = o
							bestVal = val
							bestTS = ts
						}
					}
					if bestObj != nil {
						dec.WinnerPK = bestObj.Ref.PK
						dec.SourceID = srcID
						dec.Value = bestVal
						dec.Explanation = fmt.Sprintf("highest priority source %s on %s", srcID, bestObj.Ref.PK)
						matched = true
						break
					}
				}
			}
			if !matched {
				chosen := target
				for _, o := range allObjs {
					if o.Props[propName] != nil {
						chosen = o
						break
					}
				}
				dec.WinnerPK = chosen.Ref.PK
				dec.Value = chosen.Props[propName]
				dec.Explanation = fmt.Sprintf("no priority source snapshot matched; fallback to %s", chosen.Ref.PK)
			}
		}

		out[propName] = dec
	}
	return out, nil
}

func propertyTimestamp(o *Object, rm *survivorshipRowMeta, propName string) time.Time {
	if o != nil && o.EditedAt != nil {
		if ts, ok := o.EditedAt[propName]; ok && !ts.IsZero() {
			return ts
		}
	}
	if rm != nil {
		if ts, ok := rm.editedAt[propName]; ok && !ts.IsZero() {
			return ts
		}
		var latestSource time.Time
		for _, st := range rm.sourceStates {
			if st.Props[propName] != nil && st.TS.After(latestSource) {
				latestSource = st.TS
			}
		}
		if !latestSource.IsZero() {
			return latestSource
		}
		if rm.editTS != nil && !rm.editTS.IsZero() {
			return *rm.editTS
		}
		if rm.sourceTS != nil && !rm.sourceTS.IsZero() {
			return *rm.sourceTS
		}
		if !rm.updatedAt.IsZero() {
			return rm.updatedAt
		}
	}
	return time.Time{}
}

func valueFromSource(
	o *Object,
	rm *survivorshipRowMeta,
	propName, priorityID string,
	effIDs []string,
	singleDS bool,
) (any, time.Time, bool) {
	if o == nil {
		return nil, time.Time{}, false
	}
	if rm != nil {
		for _, eid := range effIDs {
			if st, ok := rm.sourceStates[eid]; ok {
				if v, exists := st.Props[propName]; exists && v != nil {
					return v, st.TS, true
				}
			}
		}
		if slices.Contains(rm.pipelineIDs, priorityID) {
			if v, exists := rm.pipelineProps[propName]; exists && v != nil {
				var ts time.Time
				if rm.sourceTS != nil {
					ts = *rm.sourceTS
				} else {
					ts = rm.updatedAt
				}
				return v, ts, true
			}
		}
		if singleDS && len(effIDs) > 1 {
			if _, manuallyEdited := rm.editedAt[propName]; !manuallyEdited && o.Props[propName] != nil {
				var ts time.Time
				if rm.sourceTS != nil {
					ts = *rm.sourceTS
				} else {
					ts = rm.updatedAt
				}
				return o.Props[propName], ts, true
			}
		}
	}
	return nil, time.Time{}, false
}
