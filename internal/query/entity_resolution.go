package query

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const (
	maxDuplicateScanObjects = 500
	maxDuplicatePairs       = 200
)

// DuplicateSearchRequest configures master data duplicate candidate discovery for one ObjectType.
type DuplicateSearchRequest struct {
	Where           *objstore.Where `json:"where,omitempty"`
	MinScore        float64         `json:"minScore,omitempty"`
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

// FindDuplicates scores caller-visible objects of typ using ot.EntityResolution matchFields.
// Properties redacted for the caller are strictly excluded from scoring to prevent side-channel inference.
func (s *Service) FindDuplicates(ctx context.Context, c Caller, typ string, req DuplicateSearchRequest) (*DuplicateSearchResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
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

	page, err := s.Search(ctx, c, typ, SearchRequest{
		Where:           req.Where,
		PageSize:        maxDuplicateScanObjects,
		OntologyVersion: req.OntologyVersion,
	})
	if err != nil {
		return nil, err
	}

	objs := page.Data
	redactedSets := make([]map[string]bool, len(objs))
	for i, o := range objs {
		if len(o.Redacted) > 0 {
			m := make(map[string]bool, len(o.Redacted))
			for _, r := range o.Redacted {
				m[r] = true
			}
			redactedSets[i] = m
		}
	}

	candidates := make([]DuplicateCandidate, 0)
	for i := 0; i < len(objs); i++ {
		for j := i + 1; j < len(objs); j++ {
			score, breakdown := scoreEntityPair(objs[i], redactedSets[i], objs[j], redactedSets[j], ot.EntityResolution.MatchFields)
			if score >= threshold {
				candidates = append(candidates, DuplicateCandidate{
					Left:        objs[i],
					Right:       objs[j],
					Score:       math.Round(score*10000) / 10000,
					FieldScores: breakdown,
				})
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		if candidates[i].Left.PK != candidates[j].Left.PK {
			return candidates[i].Left.PK < candidates[j].Left.PK
		}
		return candidates[i].Right.PK < candidates[j].Right.PK
	})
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

func scoreEntityPair(
	left ObjectView, leftRedacted map[string]bool,
	right ObjectView, rightRedacted map[string]bool,
	fields []spec.EntityMatchField,
) (float64, []DuplicateFieldScore) {
	var totalWeight, weightedSum float64
	breakdown := make([]DuplicateFieldScore, 0, len(fields))
	for _, mf := range fields {
		if leftRedacted[mf.Property] || rightRedacted[mf.Property] {
			continue // never leak redacted property similarity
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
