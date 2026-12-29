package query

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	maxDuplicatePairs      = 200
	maxMergePreviewSources = 20
	mockDuplicateScanLimit = 1000
)

// DuplicateSearchRequest configures master data duplicate candidate discovery for one ObjectType.
type DuplicateSearchRequest struct {
	Where           *objstore.Where `json:"where,omitempty"`
	MinScore        float64         `json:"minScore,omitempty"`
	MaxObjects      int             `json:"maxObjects,omitempty"`
	Limit           int             `json:"limit,omitempty"`
	OntologyVersion *int64          `json:"ontologyVersion,omitempty"`
}

// DuplicateFieldScore reports one matched property's similarity contribution.
type DuplicateFieldScore struct {
	Property   string  `json:"property"`
	Matcher    string  `json:"matcher"`
	Weight     float64 `json:"weight"`
	Score      float64 `json:"score"`
	LeftValue  any     `json:"leftValue,omitempty"`
	RightValue any     `json:"rightValue,omitempty"`
}

// DuplicateCandidate pairs two caller-visible objects exceeding the configured entityResolution threshold.
type DuplicateCandidate struct {
	Left        ObjectView            `json:"left"`
	Right       ObjectView            `json:"right"`
	Score       float64               `json:"score"`
	FieldScores []DuplicateFieldScore `json:"fieldScores"`
}

// DuplicateSearchResult is returned by POST /api/v1/ontologies/{ont}/objects/{type}/duplicates.
type DuplicateSearchResult struct {
	ObjectType      string               `json:"objectType"`
	OntologyVersion int64                `json:"ontologyVersion"`
	Threshold       float64              `json:"threshold"`
	ScannedObjects  int                  `json:"scannedObjects"`
	Candidates      []DuplicateCandidate `json:"candidates"`
}

// DuplicateScanRequest configures a scalable SQL-blocked incremental duplicate scan.
type DuplicateScanRequest struct {
	MaxObjects      int     `json:"maxObjects,omitempty"`
	MinScore        float64 `json:"minScore,omitempty"`
	OntologyVersion *int64  `json:"ontologyVersion,omitempty"`
}

// DuplicateScanResult summarizes an incremental blocking scan without exposing unauthorized PKs.
type DuplicateScanResult struct {
	ObjectType              string  `json:"objectType"`
	OntologyVersion         int64   `json:"ontologyVersion"`
	Threshold               float64 `json:"threshold"`
	ScannedObjects          int     `json:"scannedObjects"`
	CandidatePairsEvaluated int     `json:"candidatePairsEvaluated"`
	MatchedPairs            int     `json:"matchedPairs"`
	NewlyCreated            int     `json:"newlyCreated"`
	UpdatedPending          int     `json:"updatedPending"`
	Reactivated             int     `json:"reactivated"`
	SuppressedDismissed     int     `json:"suppressedDismissed"`
	SkippedMerged           int     `json:"skippedMerged"`
	PrunedStale             int     `json:"prunedStale"`
	Truncated               bool    `json:"truncated,omitempty"`
}

// DuplicateCandidateListRequest filters the persisted triage candidate queue.
type DuplicateCandidateListRequest struct {
	Status          string
	MinScore        float64
	Limit           int
	Offset          int
	OntologyVersion *int64
}

// DuplicateCandidateRecord is one security-trimmed triage candidate returned to the caller.
type DuplicateCandidateRecord struct {
	Left            ObjectView            `json:"left"`
	Right           ObjectView            `json:"right"`
	Score           float64               `json:"score"`
	FieldScores     []DuplicateFieldScore `json:"fieldScores"`
	Status          string                `json:"status"`
	PairFingerprint string                `json:"pairFingerprint"`
	DecidedBy       string                `json:"decidedBy,omitempty"`
	DecidedAt       *time.Time            `json:"decidedAt,omitempty"`
	DecisionReason  string                `json:"decisionReason,omitempty"`
	MergeID         string                `json:"mergeId,omitempty"`
	ScannedAt       time.Time             `json:"scannedAt"`
	UpdatedAt       time.Time             `json:"updatedAt"`
}

// DuplicateCandidateListResult is returned by GET /api/v1/ontologies/{ont}/objects/{type}/duplicates/candidates.
type DuplicateCandidateListResult struct {
	ObjectType      string                     `json:"objectType"`
	OntologyVersion int64                      `json:"ontologyVersion"`
	Status          string                     `json:"status"`
	Candidates      []DuplicateCandidateRecord `json:"candidates"`
	NextOffset      *int                       `json:"nextOffset,omitempty"`
}

// DismissDuplicateCandidateRequest marks a candidate pair DISMISSED with pair_fingerprint lock.
type DismissDuplicateCandidateRequest struct {
	LeftPK          string `json:"leftPk"`
	RightPK         string `json:"rightPk"`
	Reason          string `json:"reason,omitempty"`
	OntologyVersion *int64 `json:"ontologyVersion,omitempty"`
}

// DismissDuplicateCandidateResult is returned by POST /duplicates/candidates/dismiss.
type DismissDuplicateCandidateResult struct {
	ObjectType      string     `json:"objectType"`
	OntologyVersion int64      `json:"ontologyVersion"`
	LeftPK          string     `json:"leftPk"`
	RightPK         string     `json:"rightPk"`
	Status          string     `json:"status"`
	PairFingerprint string     `json:"pairFingerprint"`
	DecidedBy       string     `json:"decidedBy"`
	DecidedAt       *time.Time `json:"decidedAt,omitempty"`
	DecisionReason  string     `json:"decisionReason,omitempty"`
}

// DuplicateMergePreviewRequest requests a zero-write survivorship Dry-Run merge preview.
type DuplicateMergePreviewRequest struct {
	TargetPK         string            `json:"targetPk"`
	SourcePKs        []string          `json:"sourcePks"`
	FieldResolutions map[string]any    `json:"fieldResolutions,omitempty"`
	FieldWinners     map[string]string `json:"fieldWinners,omitempty"`
	OntologyVersion  *int64            `json:"ontologyVersion,omitempty"`
}

// MergePreviewField reports the resolved winner and explanation for one property in a Dry-Run preview.
type MergePreviewField struct {
	Property      string `json:"property"`
	Strategy      string `json:"strategy"`
	WinnerPK      string `json:"winnerPk,omitempty"`
	SourceID      string `json:"sourceId,omitempty"`
	ResolvedValue any    `json:"resolvedValue"`
	Cipher        bool   `json:"cipher,omitempty"`
	Redacted      bool   `json:"redacted,omitempty"`
	Explanation   string `json:"explanation"`
}

// DuplicateMergePreviewResult is returned by POST /duplicates/preview-merge.
type DuplicateMergePreviewResult struct {
	ObjectType      string              `json:"objectType"`
	OntologyVersion int64               `json:"ontologyVersion"`
	Target          ObjectView          `json:"target"`
	Sources         []ObjectView        `json:"sources"`
	Fields          []MergePreviewField `json:"fields"`
	MergedMarkings  []string            `json:"mergedMarkings,omitempty"`
	Warnings        []string            `json:"warnings,omitempty"`
}

func requireMDMMain(ctx context.Context) error {
	if !tenant.IsMainBranch(ctx) || objstore.ScenarioOverlayFromContext(ctx) != nil {
		return apperr.New(http.StatusConflict, "MDM_REQUIRES_MAIN",
			"master data entity resolution triage operations are only allowed on main outside a Scenario")
	}
	return nil
}

func (s *Service) checkMDMCompass(ctx context.Context, c Caller, ont *spec.CompiledOntology) error {
	if s.Compass == nil || ont == nil || strings.EqualFold(c.Kind, "SERVICE") {
		return nil
	}
	dec, err := s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindOntology, ont.APIName, ont.APIName, "")
	if err != nil {
		return apperr.New(http.StatusServiceUnavailable, "COMPASS_UNAVAILABLE", "compass policy check failed").Wrap(err)
	}
	if !dec.Allowed {
		return apperr.New(http.StatusForbidden, "COMPASS_ACCESS_DENIED", "access denied by Compass folder policy")
	}
	return nil
}

func (s *Service) pgObjectStore() (*objstore.Store, bool) {
	st, ok := s.Store.(*objstore.Store)
	return st, ok && st != nil
}

func mapBlockingErr(err error) error {
	if errors.Is(err, objstore.ErrPgTrgmUnavailable) {
		return apperr.New(http.StatusServiceUnavailable, "PG_TRGM_EXTENSION_MISSING",
			"PostgreSQL pg_trgm extension is required for trigram blocking; run migrations to install pg_trgm")
	}
	return queryErr(err)
}

// FindDuplicates scores caller-visible objects of typ using ot.EntityResolution matchFields.
// When backed by PostgreSQL (*objstore.Store) and no custom where filter is provided, it uses
// SQL-pushed blocking keys scaling to 100,000+ objects; properties redacted for the caller are
// strictly excluded from scoring to prevent side-channel inference.
func (s *Service) FindDuplicates(ctx context.Context, c Caller, typ string, req DuplicateSearchRequest) (*DuplicateSearchResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkMDMCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED",
			"object type %q does not have entityResolution enabled", typ)
	}
	threshold := ot.EntityResolution.EffectiveThreshold()
	if req.MinScore > 0 {
		if req.MinScore > 1 {
			return nil, apperr.BadRequest("INVALID_MIN_SCORE", "minScore must be in (0, 1]")
		}
		threshold = req.MinScore
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > maxDuplicatePairs {
		limit = maxDuplicatePairs
	}

	// Prefer SQL-pushed blocking engine on PostgreSQL when no ad-hoc Where filter restricts the scan.
	if pgStore, ok := s.pgObjectStore(); ok && req.Where == nil && tenant.IsMainBranch(ctx) && objstore.ScenarioOverlayFromContext(ctx) == nil {
		scanRes, berr := pgStore.ScanEntityBlockingPairs(ctx, ont, typ, objstore.EntityBlockingScanOptions{
			MaxObjects: req.MaxObjects,
		})
		if berr != nil {
			return nil, mapBlockingErr(berr)
		}
		candidates, cerr := s.trimAndScoreBlockingPairs(ctx, c, ont, ot, scanRes.CandidatePairs, threshold, limit)
		if cerr != nil {
			return nil, cerr
		}
		return &DuplicateSearchResult{
			ObjectType:      typ,
			OntologyVersion: ont.Version,
			Threshold:       threshold,
			ScannedObjects:  scanRes.ScannedObjects,
			Candidates:      candidates,
		}, nil
	}

	// Ad-hoc Where filter or in-memory test mock store path.
	pageSize := req.MaxObjects
	if pageSize <= 0 || pageSize > mockDuplicateScanLimit {
		pageSize = mockDuplicateScanLimit
	}
	page, err := s.Search(ctx, c, typ, SearchRequest{
		Where:           req.Where,
		PageSize:        pageSize,
		OntologyVersion: req.OntologyVersion,
	})
	if err != nil {
		return nil, err
	}

	objs := page.Data
	redactedSets := buildRedactedSets(objs)
	candidates := make([]DuplicateCandidate, 0)
	for i := 0; i < len(objs); i++ {
		for j := i + 1; j < len(objs); j++ {
			left, right := objs[i], objs[j]
			leftRed, rightRed := redactedSets[i], redactedSets[j]
			if left.PK > right.PK {
				left, right = right, left
				leftRed, rightRed = rightRed, leftRed
			}
			score, breakdown := scoreEntityPair(left, leftRed, right, rightRed, ot.EntityResolution.MatchFields)
			if score >= threshold {
				candidates = append(candidates, DuplicateCandidate{
					Left:        left,
					Right:       right,
					Score:       math.Round(score*10000) / 10000,
					FieldScores: breakdown,
				})
			}
		}
	}
	sortDuplicateCandidates(candidates)
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return &DuplicateSearchResult{
		ObjectType:      typ,
		OntologyVersion: ont.Version,
		Threshold:       threshold,
		ScannedObjects:  len(objs),
		Candidates:      candidates,
	}, nil
}

// ScanDuplicates executes a scalable SQL-blocked scan across active objects of typ and persists
// candidate pairs into edits.entity_resolution_candidate with pair_fingerprint suppression & reactivation.
func (s *Service) ScanDuplicates(ctx context.Context, c Caller, typ string, req DuplicateScanRequest) (*DuplicateScanResult, error) {
	ctx = callerCtx(ctx, c)
	if err := requireMDMMain(ctx); err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkMDMCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED",
			"object type %q does not have entityResolution enabled", typ)
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return nil, apperr.New(http.StatusForbidden, "MARKING_REQUIRED",
			"missing required markings to scan %s", typ)
	}
	threshold := ot.EntityResolution.EffectiveThreshold()
	if req.MinScore > 0 {
		if req.MinScore > 1 {
			return nil, apperr.BadRequest("INVALID_MIN_SCORE", "minScore must be in (0, 1]")
		}
		threshold = req.MinScore
	}
	pgStore, ok := s.pgObjectStore()
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "MDM_STORE_UNAVAILABLE", "scalable entity resolution requires PostgreSQL object store")
	}

	scanRes, err := pgStore.ScanEntityBlockingPairs(ctx, ont, typ, objstore.EntityBlockingScanOptions{
		MaxObjects: req.MaxObjects,
	})
	if err != nil {
		return nil, mapBlockingErr(err)
	}

	writes := make([]objstore.EntityCandidateWrite, 0)
	for _, pair := range scanRes.CandidatePairs {
		score, breakdown := scoreRawProps(pair.LeftProps, pair.RightProps, ot.EntityResolution.MatchFields)
		if score < threshold {
			continue
		}
		metaScores := make([]objstore.EntityCandidateFieldScore, 0, len(breakdown))
		for _, fs := range breakdown {
			metaScores = append(metaScores, objstore.EntityCandidateFieldScore{
				Property: fs.Property,
				Matcher:  fs.Matcher,
				Weight:   fs.Weight,
				Score:    fs.Score,
			})
		}
		writes = append(writes, objstore.EntityCandidateWrite{
			LeftPK:          pair.LeftPK,
			RightPK:         pair.RightPK,
			Score:           math.Round(score*10000) / 10000,
			FieldScores:     metaScores,
			PairFingerprint: objstore.ComputeEntityPairFingerprint(ot, pair.LeftProps, pair.RightProps),
		})
	}

	effectiveMaxObjects := req.MaxObjects
	if effectiveMaxObjects <= 0 {
		effectiveMaxObjects = objstore.DefaultBlockingMaxObjects
	}
	if effectiveMaxObjects > objstore.HardBlockingMaxObjects {
		effectiveMaxObjects = objstore.HardBlockingMaxObjects
	}
	completeScan := !scanRes.Truncated && scanRes.ScannedObjects < effectiveMaxObjects
	stats, err := pgStore.UpsertEntityResolutionCandidates(ctx, ont, typ, writes, completeScan)
	if err != nil {
		return nil, queryErr(err)
	}

	return &DuplicateScanResult{
		ObjectType:              typ,
		OntologyVersion:         ont.Version,
		Threshold:               threshold,
		ScannedObjects:          scanRes.ScannedObjects,
		CandidatePairsEvaluated: len(scanRes.CandidatePairs),
		MatchedPairs:            len(writes),
		NewlyCreated:            stats.NewlyCreated,
		UpdatedPending:          stats.UpdatedPending,
		Reactivated:             stats.Reactivated,
		SuppressedDismissed:     stats.SuppressedDismissed,
		SkippedMerged:           stats.SkippedMerged,
		PrunedStale:             stats.PrunedStale,
		Truncated:               scanRes.Truncated,
	}, nil
}

// ListDuplicateCandidates reads edits.entity_resolution_candidate with strict dual-side live
// authorization trimming (OpenFGA, RestrictedView, CBAC Markings, Compass, and property redaction).
func (s *Service) ListDuplicateCandidates(ctx context.Context, c Caller, typ string, req DuplicateCandidateListRequest) (*DuplicateCandidateListResult, error) {
	ctx = callerCtx(ctx, c)
	if err := requireMDMMain(ctx); err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkMDMCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED",
			"object type %q does not have entityResolution enabled", typ)
	}
	status := strings.ToUpper(strings.TrimSpace(req.Status))
	if status == "" {
		status = objstore.CandidateStatusPendingReview
	}
	switch status {
	case objstore.CandidateStatusPendingReview, objstore.CandidateStatusDismissed, objstore.CandidateStatusMerged, "ALL":
	default:
		return nil, apperr.BadRequest("INVALID_CANDIDATE_STATUS", "status must be PENDING_REVIEW, DISMISSED, MERGED, or ALL")
	}
	if req.MinScore < 0 || req.MinScore > 1 {
		return nil, apperr.BadRequest("INVALID_MIN_SCORE", "minScore must be in [0, 1]")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > maxDuplicatePairs {
		limit = maxDuplicatePairs
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	pgStore, ok := s.pgObjectStore()
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "MDM_STORE_UNAVAILABLE", "scalable entity resolution requires PostgreSQL object store")
	}

	// Over-fetch in pages until limit visible pairs are collected or DB rows are exhausted.
	batchSize := limit * 2
	if batchSize < 50 {
		batchSize = 50
	}
	if batchSize > 500 {
		batchSize = 500
	}

	collected := make([]DuplicateCandidateRecord, 0, limit)
	cursor := offset
	var nextOffset *int

	for len(collected) < limit {
		rows, err := pgStore.ListEntityResolutionCandidates(ctx, ont.APIName, typ, status, req.MinScore, batchSize, cursor)
		if err != nil {
			return nil, queryErr(err)
		}
		if len(rows) == 0 {
			break
		}

		// Collect live PKs across this batch.
		pkSet := make(map[string]bool, len(rows)*2)
		refs := make([]objstore.ObjectRef, 0, len(rows)*2)
		for _, r := range rows {
			if !pkSet[r.LeftPK] {
				pkSet[r.LeftPK] = true
				refs = append(refs, objstore.ObjectRef{Type: typ, PK: r.LeftPK})
			}
			if !pkSet[r.RightPK] {
				pkSet[r.RightPK] = true
				refs = append(refs, objstore.ObjectRef{Type: typ, PK: r.RightPK})
			}
		}

		liveViews, err := s.authorizedViewsByPK(ctx, c, ont, ot, refs)
		if err != nil {
			return nil, err
		}

		for i, r := range rows {
			var leftView, rightView ObjectView
			var hasBoth bool

			if r.Status == objstore.CandidateStatusMerged {
				lv, rv, ok, merr := s.authorizeMergedCandidatePair(ctx, c, ont, ot, pgStore, r, liveViews)
				if merr != nil {
					return nil, merr
				}
				leftView, rightView, hasBoth = lv, rv, ok
			} else {
				lv, okL := liveViews[r.LeftPK]
				rv, okR := liveViews[r.RightPK]
				leftView, rightView, hasBoth = lv, rv, okL && okR
			}
			if !hasBoth {
				continue
			}

			leftRed := redactedMap(leftView.Redacted)
			rightRed := redactedMap(rightView.Redacted)
			callerScore, callerBreakdown := scoreEntityPair(leftView, leftRed, rightView, rightRed, ot.EntityResolution.MatchFields)
			callerScore = math.Round(callerScore*10000) / 10000

			// If redaction removed confidential match fields, ensure caller only sees matches supported by visible fields.
			if req.MinScore > 0 && callerScore < req.MinScore {
				continue
			}
			if len(leftRed) > 0 || len(rightRed) > 0 {
				if callerScore < ot.EntityResolution.EffectiveThreshold() && req.MinScore == 0 && r.Status == objstore.CandidateStatusPendingReview {
					continue
				}
			}

			collected = append(collected, DuplicateCandidateRecord{
				Left:            leftView,
				Right:           rightView,
				Score:           callerScore,
				FieldScores:     callerBreakdown,
				Status:          r.Status,
				PairFingerprint: r.PairFingerprint,
				DecidedBy:       r.DecidedBy,
				DecidedAt:       r.DecidedAt,
				DecisionReason:  r.DecisionReason,
				MergeID:         r.MergeID,
				ScannedAt:       r.ScannedAt,
				UpdatedAt:       r.UpdatedAt,
			})
			if len(collected) >= limit {
				n := cursor + i + 1
				if i+1 < len(rows) || len(rows) == batchSize {
					nextOffset = &n
				}
				break
			}
		}

		if len(rows) < batchSize {
			break
		}
		cursor += len(rows)
	}

	return &DuplicateCandidateListResult{
		ObjectType:      typ,
		OntologyVersion: ont.Version,
		Status:          status,
		Candidates:      collected,
		NextOffset:      nextOffset,
	}, nil
}

// DismissDuplicateCandidate marks a visible candidate pair DISMISSED and locks its pair_fingerprint.
func (s *Service) DismissDuplicateCandidate(ctx context.Context, c Caller, typ string, req DismissDuplicateCandidateRequest) (*DismissDuplicateCandidateResult, error) {
	ctx = callerCtx(ctx, c)
	if err := requireMDMMain(ctx); err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkMDMCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED",
			"object type %q does not have entityResolution enabled", typ)
	}
	lpk, rpk := objstore.CanonicalPair(strings.TrimSpace(req.LeftPK), strings.TrimSpace(req.RightPK))
	if lpk == "" || rpk == "" || lpk == rpk {
		return nil, apperr.BadRequest("INVALID_CANDIDATE_PAIR", "distinct leftPk and rightPk are required")
	}
	pgStore, ok := s.pgObjectStore()
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "MDM_STORE_UNAVAILABLE", "scalable entity resolution requires PostgreSQL object store")
	}

	refs := []objstore.ObjectRef{{Type: typ, PK: lpk}, {Type: typ, PK: rpk}}
	found, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, queryErr(err)
	}
	leftObj, rightObj := found[refs[0]], found[refs[1]]
	if leftObj == nil || rightObj == nil {
		return nil, apperr.New(http.StatusNotFound, "CANDIDATE_NOT_FOUND", "candidate pair (%s, %s) not found", lpk, rpk)
	}
	// Dual-side live authorization check (zero existence side-channel).
	okL, err := s.visibleObject(ctx, c, ot, leftObj)
	if err != nil {
		return nil, err
	}
	okR, err := s.visibleObject(ctx, c, ot, rightObj)
	if err != nil {
		return nil, err
	}
	if !okL || !okR {
		return nil, apperr.New(http.StatusNotFound, "CANDIDATE_NOT_FOUND", "candidate pair (%s, %s) not found", lpk, rpk)
	}

	rawScore, rawBreakdown := scoreRawProps(leftObj.Props, rightObj.Props, ot.EntityResolution.MatchFields)
	metaScores := make([]objstore.EntityCandidateFieldScore, 0, len(rawBreakdown))
	for _, fs := range rawBreakdown {
		metaScores = append(metaScores, objstore.EntityCandidateFieldScore{
			Property: fs.Property,
			Matcher:  fs.Matcher,
			Weight:   fs.Weight,
			Score:    fs.Score,
		})
	}
	fp := objstore.ComputeEntityPairFingerprint(ot, leftObj.Props, rightObj.Props)
	actor := c.ID
	if c.OnBehalfOf != "" {
		actor = c.OnBehalfOf
	}
	row, err := pgStore.DismissEntityResolutionCandidate(
		ctx, ont.APIName, typ, lpk, rpk, fp, actor, req.Reason,
		math.Round(rawScore*10000)/10000, metaScores,
	)
	if err != nil {
		return nil, queryErr(err)
	}
	return &DismissDuplicateCandidateResult{
		ObjectType:      typ,
		OntologyVersion: ont.Version,
		LeftPK:          row.LeftPK,
		RightPK:         row.RightPK,
		Status:          row.Status,
		PairFingerprint: row.PairFingerprint,
		DecidedBy:       row.DecidedBy,
		DecidedAt:       row.DecidedAt,
		DecisionReason:  row.DecisionReason,
	}, nil
}

// PreviewEntityMerge executes a zero-write Dry-Run survivorship merge preview across targetPk and sourcePks.
func (s *Service) PreviewEntityMerge(ctx context.Context, c Caller, typ string, req DuplicateMergePreviewRequest) (*DuplicateMergePreviewResult, error) {
	ctx = callerCtx(ctx, c)
	if err := requireMDMMain(ctx); err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkMDMCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED",
			"object type %q does not have entityResolution enabled", typ)
	}
	targetPK := strings.TrimSpace(req.TargetPK)
	if targetPK == "" {
		return nil, apperr.BadRequest("INVALID_MERGE", "targetPk is required")
	}
	srcPKs := make([]string, 0, len(req.SourcePKs))
	seenSrc := map[string]bool{targetPK: true}
	for _, raw := range req.SourcePKs {
		pk := strings.TrimSpace(raw)
		if pk == "" || seenSrc[pk] {
			continue
		}
		seenSrc[pk] = true
		srcPKs = append(srcPKs, pk)
	}
	if len(srcPKs) == 0 {
		return nil, apperr.BadRequest("INVALID_MERGE", "at least one distinct sourcePk is required")
	}
	if len(srcPKs) > maxMergePreviewSources {
		return nil, apperr.BadRequest("INVALID_MERGE", "at most %d source objects may be previewed at once", maxMergePreviewSources)
	}

	refs := make([]objstore.ObjectRef, 0, 1+len(srcPKs))
	refs = append(refs, objstore.ObjectRef{Type: typ, PK: targetPK})
	for _, spk := range srcPKs {
		refs = append(refs, objstore.ObjectRef{Type: typ, PK: spk})
	}
	found, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, queryErr(err)
	}
	rawObjs := make([]*objstore.Object, 0, len(refs))
	for _, ref := range refs {
		o := found[ref]
		if o == nil {
			return nil, notFound(ref)
		}
		vis, verr := s.visibleObject(ctx, c, ot, o)
		if verr != nil {
			return nil, verr
		}
		if !vis {
			return nil, notFound(ref)
		}
		rawObjs = append(rawObjs, o)
	}
	views, err := s.views(ctx, c, ont, rawObjs)
	if err != nil {
		return nil, err
	}
	viewByPK := make(map[string]ObjectView, len(views))
	hiddenAny := make(map[string]bool)
	for _, v := range views {
		viewByPK[v.PK] = v
		for _, r := range v.Redacted {
			hiddenAny[r] = true
		}
	}

	// Refuse explicit resolutions/winners on properties hidden on any participating object.
	var deniedFields []string
	checkOverrideHidden := func(propName string) {
		if hiddenAny[propName] && !slices.Contains(deniedFields, propName) {
			deniedFields = append(deniedFields, propName)
		}
	}
	for propName := range req.FieldResolutions {
		checkOverrideHidden(propName)
	}
	for propName := range req.FieldWinners {
		checkOverrideHidden(propName)
	}
	if len(deniedFields) > 0 {
		sort.Strings(deniedFields)
		return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"preview may not override hidden properties on %s: %s", typ, strings.Join(deniedFields, ", ")).
			WithDetails(map[string]any{"objectType": typ, "fields": deniedFields})
	}

	var decisions map[string]objstore.SurvivorshipFieldDecision
	if pgStore, ok := s.pgObjectStore(); ok {
		decisions, err = pgStore.ResolveEntitySurvivorship(ctx, ont, typ, rawObjs[0], rawObjs[1:])
	} else {
		decisions, err = objstore.ResolveEntitySurvivorshipTx(ctx, nil, ont, typ, rawObjs[0], rawObjs[1:])
	}
	if err != nil {
		return nil, queryErr(err)
	}

	fields := make([]MergePreviewField, 0, len(ot.PropertyOrder))
	resolvedPropsForSM := make(map[string]any, len(rawObjs[0].Props))
	for k, v := range rawObjs[0].Props {
		resolvedPropsForSM[k] = v
	}

	for _, propName := range ot.PropertyOrder {
		if propName == ot.PrimaryKey {
			continue
		}
		prop := ot.Properties[propName]
		if prop == nil || !objstore.Stored(prop) {
			continue
		}
		isCipher := prop.Cipher != nil
		if hiddenAny[propName] {
			fields = append(fields, MergePreviewField{
				Property:      propName,
				Strategy:      "REDACTED_TARGET_RETENTION",
				WinnerPK:      targetPK,
				ResolvedValue: nil,
				Cipher:        isCipher,
				Redacted:      true,
				Explanation:   fmt.Sprintf("redacted property retains target %s value", targetPK),
			})
			continue
		}

		if winPK, ok := req.FieldWinners[propName]; ok {
			winPK = strings.TrimSpace(winPK)
			wv, exists := viewByPK[winPK]
			if !exists {
				return nil, apperr.BadRequest("INVALID_MERGE", "fieldWinners[%q] references %q which is not targetPk or a sourcePk", propName, winPK)
			}
			for _, ro := range rawObjs {
				if ro.Ref.PK == winPK {
					resolvedPropsForSM[propName] = ro.Props[propName]
					break
				}
			}
			expl := fmt.Sprintf("explicitly selected from %s", winPK)
			if isCipher {
				expl = fmt.Sprintf("explicitly selected opaque cipher value from %s without decryption", winPK)
			}
			fields = append(fields, MergePreviewField{
				Property:      propName,
				Strategy:      "EXPLICIT_OVERRIDE",
				WinnerPK:      winPK,
				ResolvedValue: wv.Properties[propName],
				Cipher:        isCipher,
				Explanation:   expl,
			})
			continue
		}

		if val, ok := req.FieldResolutions[propName]; ok {
			if isCipher {
				return nil, apperr.BadRequest("CIPHER_RESOLUTION_MUST_SELECT_OBJECT",
					"cipher property %q cannot accept arbitrary values in preview; use fieldWinners or survivorship", propName)
			}
			resolvedPropsForSM[propName] = val
			fields = append(fields, MergePreviewField{
				Property:      propName,
				Strategy:      "EXPLICIT_OVERRIDE",
				ResolvedValue: val,
				Explanation:   "explicit caller override",
			})
			continue
		}

		dec := decisions[propName]
		resolvedPropsForSM[propName] = dec.Value
		displayVal := dec.Value
		if isCipher {
			// Never expose raw ciphertext or plaintext; show caller's masked ObjectView value for the winning object.
			if wv, exists := viewByPK[dec.WinnerPK]; exists {
				displayVal = wv.Properties[propName]
			} else {
				displayVal = nil
			}
		}
		fields = append(fields, MergePreviewField{
			Property:      propName,
			Strategy:      dec.Strategy,
			WinnerPK:      dec.WinnerPK,
			SourceID:      dec.SourceID,
			ResolvedValue: displayVal,
			Cipher:        isCipher,
			Explanation:   dec.Explanation,
		})
	}

	// Union visible markings across participating objects.
	markingSet := make(map[string]bool)
	for _, v := range views {
		for _, m := range v.Markings {
			markingSet[m] = true
		}
	}
	mergedMarkings := make([]string, 0, len(markingSet))
	for m := range markingSet {
		mergedMarkings = append(mergedMarkings, m)
	}
	sort.Strings(mergedMarkings)

	var warnings []string
	if ot.StateMachine != nil {
		sm := ot.StateMachine
		from := strings.TrimSpace(fmt.Sprint(rawObjs[0].Props[sm.Property]))
		if rawObjs[0].Props[sm.Property] == nil {
			from = ""
		}
		to := strings.TrimSpace(fmt.Sprint(resolvedPropsForSM[sm.Property]))
		if resolvedPropsForSM[sm.Property] == nil {
			to = ""
		}
		if ok, _ := sm.ValidateTransition(from, to, "(merge)"); !ok {
			warnings = append(warnings, fmt.Sprintf("stateMachine transition on %s from %q to %q is not permitted during merge", sm.Property, from, to))
		}
	}

	return &DuplicateMergePreviewResult{
		ObjectType:      typ,
		OntologyVersion: ont.Version,
		Target:          views[0],
		Sources:         views[1:],
		Fields:          fields,
		MergedMarkings:  mergedMarkings,
		Warnings:        warnings,
	}, nil
}

func (s *Service) trimAndScoreBlockingPairs(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	pairs []objstore.EntityBlockingPair,
	threshold float64,
	limit int,
) ([]DuplicateCandidate, error) {
	if len(pairs) == 0 {
		return []DuplicateCandidate{}, nil
	}
	// Pre-filter in Go on raw match scores before fetching full ObjectViews so we only load promising PKs.
	type scoredPair struct {
		leftPK, rightPK string
		rawScore        float64
	}
	promising := make([]scoredPair, 0)
	pkSet := make(map[string]bool)
	refs := make([]objstore.ObjectRef, 0)
	for _, p := range pairs {
		sc, _ := scoreRawProps(p.LeftProps, p.RightProps, ot.EntityResolution.MatchFields)
		if sc < threshold {
			continue
		}
		promising = append(promising, scoredPair{leftPK: p.LeftPK, rightPK: p.RightPK, rawScore: sc})
		if !pkSet[p.LeftPK] {
			pkSet[p.LeftPK] = true
			refs = append(refs, objstore.ObjectRef{Type: ot.APIName, PK: p.LeftPK})
		}
		if !pkSet[p.RightPK] {
			pkSet[p.RightPK] = true
			refs = append(refs, objstore.ObjectRef{Type: ot.APIName, PK: p.RightPK})
		}
	}
	if len(promising) == 0 {
		return []DuplicateCandidate{}, nil
	}

	viewsByPK, err := s.authorizedViewsByPK(ctx, c, ont, ot, refs)
	if err != nil {
		return nil, err
	}

	candidates := make([]DuplicateCandidate, 0)
	for _, p := range promising {
		lv, okL := viewsByPK[p.leftPK]
		rv, okR := viewsByPK[p.rightPK]
		if !okL || !okR {
			continue
		}
		score, breakdown := scoreEntityPair(lv, redactedMap(lv.Redacted), rv, redactedMap(rv.Redacted), ot.EntityResolution.MatchFields)
		if score >= threshold {
			candidates = append(candidates, DuplicateCandidate{
				Left:        lv,
				Right:       rv,
				Score:       math.Round(score*10000) / 10000,
				FieldScores: breakdown,
			})
		}
	}
	sortDuplicateCandidates(candidates)
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates, nil
}

func (s *Service) authorizedViewsByPK(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	refs []objstore.ObjectRef,
) (map[string]ObjectView, error) {
	out := make(map[string]ObjectView)
	if len(refs) == 0 {
		return out, nil
	}
	found, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, queryErr(err)
	}
	// Batch OpenFGA checks for objects passing Markings and RestrictedView.
	candidates := make([]*objstore.Object, 0, len(found))
	checkPKs := make([]string, 0, len(found))
	for _, ref := range refs {
		o := found[ref]
		if o == nil {
			continue
		}
		ok, perr := s.permitted(c, ot, o)
		if perr != nil {
			return nil, perr
		}
		if !ok {
			continue
		}
		candidates = append(candidates, o)
		if ot.Authz != nil && s.Authz != nil {
			checkPKs = append(checkPKs, o.Ref.PK)
		}
	}
	if len(candidates) == 0 {
		return out, nil
	}
	var fgaAllowed map[string]bool
	if ot.Authz != nil && s.Authz != nil {
		users, ok := callerUsers(ctx, c)
		if !ok {
			return out, nil
		}
		allowed, err := authz.BatchAllowed(ctx, s.Authz, s.Visible, users, "viewer", ot.Authz.FGAType, checkPKs)
		if err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed").Wrap(err)
		}
		fgaAllowed = allowed
	}
	visibleObjs := make([]*objstore.Object, 0, len(candidates))
	for _, o := range candidates {
		if fgaAllowed != nil && !fgaAllowed[o.Ref.PK] {
			continue
		}
		visibleObjs = append(visibleObjs, o)
	}
	views, err := s.views(ctx, c, ont, visibleObjs)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		out[v.PK] = v
	}
	return out, nil
}

func (s *Service) authorizeMergedCandidatePair(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	pgStore *objstore.Store,
	row objstore.EntityCandidateRow,
	liveViews map[string]ObjectView,
) (ObjectView, ObjectView, bool, error) {
	if row.MergeID == "" {
		return ObjectView{}, ObjectView{}, false, nil
	}
	rec, err := pgStore.GetMergeLedgerByID(ctx, ont.APIName, row.MergeID)
	if err != nil || rec == nil {
		return ObjectView{}, ObjectView{}, false, err
	}
	// Require caller to see the surviving target AND pass policies on any merged-away source snapshot in this pair.
	resolveSide := func(pk string) (ObjectView, bool, error) {
		if lv, ok := liveViews[pk]; ok {
			return lv, true, nil
		}
		for _, snap := range rec.SourceSnapshots {
			if snap.PK != pk || snap.Erased {
				continue
			}
			snapObj := &objstore.Object{
				Ref:      objstore.ObjectRef{Type: ot.APIName, PK: snap.PK},
				Version:  snap.Version,
				Props:    snap.Props,
				Markings: snap.Markings,
			}
			ok, perr := s.permitted(c, ot, snapObj)
			if perr != nil || !ok {
				return ObjectView{}, false, perr
			}
			if ot.Authz != nil && s.Authz != nil {
				person, pok := c.person()
				if !pok {
					return ObjectView{}, false, nil
				}
				derived := authz.DesiredTuples(ctx, ont, ot, snapObj.Ref.PK, snapObj.Props, false)
				var allowed bool
				if cw, hasCW := s.Authz.(interface {
					CheckWith(ctx context.Context, user, relation, object string, extra []authz.Tuple) (bool, error)
				}); hasCW {
					allowed, err = cw.CheckWith(ctx, authz.UserName(ctx, person), "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, snapObj.Ref.PK), derived)
				} else {
					allowed, err = s.Authz.Check(ctx, authz.UserName(ctx, person), "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, snapObj.Ref.PK))
				}
				if err != nil {
					return ObjectView{}, false, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed").Wrap(err)
				}
				if !allowed {
					return ObjectView{}, false, nil
				}
			}
			vs, verr := s.views(ctx, c, ont, []*objstore.Object{snapObj})
			if verr != nil || len(vs) == 0 {
				return ObjectView{}, false, verr
			}
			return vs[0], true, nil
		}
		return ObjectView{}, false, nil
	}

	lv, okL, err := resolveSide(row.LeftPK)
	if err != nil || !okL {
		return ObjectView{}, ObjectView{}, false, err
	}
	rv, okR, err := resolveSide(row.RightPK)
	if err != nil || !okR {
		return ObjectView{}, ObjectView{}, false, err
	}
	return lv, rv, true, nil
}

func buildRedactedSets(objs []ObjectView) []map[string]bool {
	out := make([]map[string]bool, len(objs))
	for i, o := range objs {
		out[i] = redactedMap(o.Redacted)
	}
	return out
}

func redactedMap(red []string) map[string]bool {
	if len(red) == 0 {
		return nil
	}
	m := make(map[string]bool, len(red))
	for _, r := range red {
		m[r] = true
	}
	return m
}

func sortDuplicateCandidates(candidates []DuplicateCandidate) {
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		if candidates[i].Left.PK != candidates[j].Left.PK {
			return candidates[i].Left.PK < candidates[j].Left.PK
		}
		return candidates[i].Right.PK < candidates[j].Right.PK
	})
}

func scoreRawProps(leftProps, rightProps map[string]any, fields []spec.EntityMatchField) (float64, []DuplicateFieldScore) {
	return scoreEntityPair(
		ObjectView{Properties: leftProps}, nil,
		ObjectView{Properties: rightProps}, nil,
		fields,
	)
}

func scoreEntityPair(
	left ObjectView, leftRedacted map[string]bool,
	right ObjectView, rightRedacted map[string]bool,
	fields []spec.EntityMatchField,
) (float64, []DuplicateFieldScore) {
	var totalWeight, weightedSum float64
	breakdown := make([]DuplicateFieldScore, 0, len(fields))
	for _, mf := range fields {
		if leftRedacted[mf.Property] || rightRedacted[mf.Property] {
			continue // never leak redacted property values or similarity
		}
		lv, rv := left.Properties[mf.Property], right.Properties[mf.Property]
		totalWeight += mf.Weight
		if lv == nil || rv == nil {
			breakdown = append(breakdown, DuplicateFieldScore{
				Property: mf.Property, Matcher: mf.Matcher, Weight: mf.Weight, Score: 0, LeftValue: lv, RightValue: rv,
			})
			continue
		}
		ls := strings.TrimSpace(fmt.Sprint(lv))
		rs := strings.TrimSpace(fmt.Sprint(rv))
		if ls == "" || rs == "" {
			breakdown = append(breakdown, DuplicateFieldScore{
				Property: mf.Property, Matcher: mf.Matcher, Weight: mf.Weight, Score: 0, LeftValue: lv, RightValue: rv,
			})
			continue
		}
		var s float64
		switch strings.ToLower(mf.Matcher) {
		case "exact":
			if strings.EqualFold(ls, rs) {
				s = 1.0
			}
		case "levenshtein":
			s = levenshteinSimilarity(strings.ToLower(ls), strings.ToLower(rs))
		case "jaro_winkler":
			s = jaroWinklerSimilarity(strings.ToLower(ls), strings.ToLower(rs))
		default: // trigram
			s = trigramSimilarity(strings.ToLower(ls), strings.ToLower(rs))
		}
		weightedSum += s * mf.Weight
		breakdown = append(breakdown, DuplicateFieldScore{
			Property:   mf.Property,
			Matcher:    mf.Matcher,
			Weight:     mf.Weight,
			Score:      math.Round(s*10000) / 10000,
			LeftValue:  lv,
			RightValue: rv,
		})
	}
	if totalWeight <= 0 {
		return 0, breakdown
	}
	return weightedSum / totalWeight, breakdown
}

// jaroWinklerSimilarity computes rune-level Jaro-Winkler similarity (p = 0.1, prefix cap = 4 runes).
func jaroWinklerSimilarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 && lb == 0 {
		return 1.0
	}
	if la == 0 || lb == 0 {
		return 0.0
	}
	if a == b {
		return 1.0
	}
	maxDist := max(la, lb)/2 - 1
	if maxDist < 0 {
		maxDist = 0
	}
	matchA := make([]bool, la)
	matchB := make([]bool, lb)
	matches := 0
	for i := 0; i < la; i++ {
		lo := max(0, i-maxDist)
		hi := min(lb-1, i+maxDist)
		for j := lo; j <= hi; j++ {
			if matchB[j] || ra[i] != rb[j] {
				continue
			}
			matchA[i] = true
			matchB[j] = true
			matches++
			break
		}
	}
	if matches == 0 {
		return 0.0
	}
	transpositions := 0
	k := 0
	for i := 0; i < la; i++ {
		if !matchA[i] {
			continue
		}
		for !matchB[k] {
			k++
		}
		if ra[i] != rb[k] {
			transpositions++
		}
		k++
	}
	m := float64(matches)
	jaro := (m/float64(la) + m/float64(lb) + (m-float64(transpositions)/2.0)/m) / 3.0
	prefix := 0
	limit := min(4, min(la, lb))
	for i := 0; i < limit && ra[i] == rb[i]; i++ {
		prefix++
	}
	return jaro + float64(prefix)*0.1*(1.0-jaro)
}

// trigramSimilarity computes rune-level 3-gram Sørensen-Dice similarity (supports both ASCII and CJK).
func trigramSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	if a == "" || b == "" {
		return 0
	}
	ga := runeTrigrams(a)
	gb := runeTrigrams(b)
	if len(ga) == 0 || len(gb) == 0 {
		return 0
	}
	inter := 0
	for k, ca := range ga {
		if cb, ok := gb[k]; ok {
			if ca < cb {
				inter += ca
			} else {
				inter += cb
			}
		}
	}
	totalA, totalB := 0, 0
	for _, c := range ga {
		totalA += c
	}
	for _, c := range gb {
		totalB += c
	}
	return float64(2*inter) / float64(totalA+totalB)
}

func runeTrigrams(s string) map[string]int {
	padded := []rune("  " + s + " ")
	out := make(map[string]int, len(padded))
	for i := 0; i+3 <= len(padded); i++ {
		out[string(padded[i:i+3])]++
	}
	return out
}

func levenshteinSimilarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 && len(rb) == 0 {
		return 1.0
	}
	maxLen := len(ra)
	if len(rb) > maxLen {
		maxLen = len(rb)
	}
	if maxLen == 0 {
		return 1.0
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			best := del
			if ins < best {
				best = ins
			}
			if sub < best {
				best = sub
			}
			curr[j] = best
		}
		prev, curr = curr, prev
	}
	return 1.0 - float64(prev[len(rb)])/float64(maxLen)
}

func (h *Handler) findDuplicates(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req DuplicateSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	typ := chi.URLParam(r, "type")
	res, err := h.Service.FindDuplicates(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "SEARCH",
		ObjectType:    typ,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Candidates),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "duplicates", "scannedObjects": res.ScannedObjects},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) scanDuplicates(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req DuplicateScanRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	typ := chi.URLParam(r, "type")
	res, err := h.Service.ScanDuplicates(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "SEARCH",
		ObjectType:    typ,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: res.MatchedPairs,
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "duplicates_scan", "scannedObjects": res.ScannedObjects, "newlyCreated": res.NewlyCreated, "reactivated": res.Reactivated},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) listDuplicateCandidates(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	var req DuplicateCandidateListRequest
	req.Status = q.Get("status")
	if v := strings.TrimSpace(q.Get("minScore")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_MIN_SCORE", "minScore must be a valid number"))
			return
		}
		req.MinScore = f
	}
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_LIMIT", "limit must be an integer"))
			return
		}
		req.Limit = n
	}
	if v := strings.TrimSpace(q.Get("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_OFFSET", "offset must be an integer"))
			return
		}
		req.Offset = n
	}
	if v := strings.TrimSpace(q.Get("ontologyVersion")); v != "" {
		ver, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_VERSION", "ontologyVersion must be an integer"))
			return
		}
		req.OntologyVersion = &ver
	}

	typ := chi.URLParam(r, "type")
	res, err := h.Service.ListDuplicateCandidates(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "SEARCH",
		ObjectType:    typ,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Candidates),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "duplicates_candidates", "status": res.Status},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) dismissDuplicateCandidate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req DismissDuplicateCandidateRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	typ := chi.URLParam(r, "type")
	res, err := h.Service.DismissDuplicateCandidate(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GET", typ, req.LeftPK, err)
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) previewEntityMerge(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req DuplicateMergePreviewRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	typ := chi.URLParam(r, "type")
	res, err := h.Service.PreviewEntityMerge(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GET", typ, req.TargetPK, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "GET",
		ObjectType:    typ,
		ObjectPK:      req.TargetPK,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: 1 + len(res.Sources),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "duplicates_preview_merge", "sourceCount": len(res.Sources)},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
