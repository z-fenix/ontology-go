package query

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// DefaultSuggestLimit is the default number of autocomplete suggestions returned.
	DefaultSuggestLimit = 10
	// MaxSuggestLimit is the maximum number of autocomplete suggestions returned per call.
	MaxSuggestLimit = 50
)

// SuggestObjectsRequest requests security-trimmed prefix/fuzzy autocomplete suggestions across
// one or more ObjectTypes (or an InterfaceType).
type SuggestObjectsRequest struct {
	Prefix          string          `json:"prefix"`
	ObjectTypes     []string        `json:"objectTypes,omitempty"`
	InterfaceType   string          `json:"interfaceType,omitempty"`
	Where           *objstore.Where `json:"where,omitempty"`
	Fuzzy           bool            `json:"fuzzy,omitempty"`
	Limit           int             `json:"limit,omitempty"`
	OntologyVersion *int64          `json:"ontologyVersion,omitempty"`
}

// ObjectSuggestion is one security-trimmed autocomplete candidate returned by /objects/suggest.
type ObjectSuggestion struct {
	ObjectType   string   `json:"objectType"`
	PK           string   `json:"pk"`
	RID          string   `json:"rid"`
	Title        string   `json:"title"`
	Subtitle     string   `json:"subtitle,omitempty"`
	MatchedField string   `json:"matchedField,omitempty"`
	Score        float64  `json:"score"`
	Markings     []string `json:"markings,omitempty"`
}

// SuggestObjectsResult is returned by POST /objects/suggest and POST /objects/{type}/suggest.
type SuggestObjectsResult struct {
	OntologyVersion int64              `json:"ontologyVersion"`
	Suggestions     []ObjectSuggestion `json:"suggestions"`
}

// SuggestSQLStore is the optional PG prefix + pg_trgm pushdown interface satisfied by *objstore.Store.
type SuggestSQLStore interface {
	SuggestObjectsSQL(ctx context.Context, ont *spec.CompiledOntology, q objstore.SuggestSQLQuery) ([]objstore.SuggestSQLHit, error)
}

func (s *Service) suggestableFieldsForCaller(c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType) []string {
	if ot == nil {
		return nil
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	activePurposes := c.AuthorizedPurposesForOntology(ont.APIName)
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		p := ot.Properties[name]
		if p == nil || p.Type.Base != spec.TString || p.Cipher != nil || p.IsFunctionDerived() {
			return
		}
		// Never match against properties above caller clearance, missing markings, or missing purpose.
		if !authz.PropertyPermittedByMarkings(p, c.Markings) {
			return
		}
		if !authz.PropertyPermittedByPurpose(p, activePurposes) {
			return
		}
		if authz.NeedsRedaction(p, level) {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	add(ot.TitleProperty)
	add(ot.PrimaryKey)
	if ot.Search != nil {
		for _, f := range ot.Search.TextFields {
			add(f)
		}
	}
	for _, pn := range ot.PropertyOrder {
		if len(out) >= 8 {
			break
		}
		add(pn)
	}
	return out
}

func scoreSuggestionView(ot *spec.ObjectType, v *ObjectView, allowedFields []string, prefix string, fuzzy bool) (score float64, matchedField string, subtitle string) {
	q := strings.ToLower(strings.TrimSpace(prefix))
	if q == "" {
		return 0, "", ""
	}
	redacted := make(map[string]bool, len(v.Redacted))
	for _, r := range v.Redacted {
		redacted[r] = true
	}
	// Check PK first (never redacted).
	pkLow := strings.ToLower(v.PK)
	if pkLow == q {
		score, matchedField = 1.0, ot.PrimaryKey
	} else if strings.HasPrefix(pkLow, q) {
		score, matchedField = 0.90, ot.PrimaryKey
	} else if strings.Contains(pkLow, q) {
		score, matchedField = 0.65, ot.PrimaryKey
	}

	titleField := ot.TitleProperty
	for _, fname := range allowedFields {
		if redacted[fname] {
			continue
		}
		val, ok := v.Properties[fname].(string)
		if !ok || strings.TrimSpace(val) == "" {
			continue
		}
		low := strings.ToLower(val)
		var fScore float64
		switch {
		case low == q:
			if fname == titleField {
				fScore = 1.0
			} else {
				fScore = 0.95
			}
		case strings.HasPrefix(low, q):
			if fname == titleField {
				fScore = 0.92
			} else {
				fScore = 0.85
			}
		case strings.Contains(low, q):
			if fname == titleField {
				fScore = 0.72
			} else {
				fScore = 0.62
			}
		case fuzzy && len([]rune(q)) >= 3:
			sim := suggestTrigramSimilarity(q, low)
			if sim >= 0.25 {
				fScore = sim * 0.65
			}
		}
		if fScore > score {
			score = fScore
			matchedField = fname
		}
		if subtitle == "" && fname != titleField && fname != ot.PrimaryKey {
			subtitle = val
		}
	}
	return math.Round(score*1000) / 1000, matchedField, subtitle
}

func suggestTrigramSimilarity(a, b string) float64 {
	best := rawTrigramSimilarity(a, b)
	for _, word := range strings.FieldsFunc(b, func(r rune) bool {
		return r == ' ' || r == '-' || r == '_' || r == '/' || r == '.' || r == ','
	}) {
		if len([]rune(word)) < 2 {
			continue
		}
		if s := rawTrigramSimilarity(a, word); s > best {
			best = s
		}
	}
	return best
}

func rawTrigramSimilarity(a, b string) float64 {
	ta := charTrigrams("  " + a + " ")
	tb := charTrigrams("  " + b + " ")
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	inter := 0
	for g := range ta {
		if tb[g] {
			inter++
		}
	}
	union := len(ta) + len(tb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func charTrigrams(s string) map[string]bool {
	r := []rune(s)
	if len(r) < 3 {
		return nil
	}
	out := make(map[string]bool, len(r)-2)
	for i := 0; i <= len(r)-3; i++ {
		out[string(r[i:i+3])] = true
	}
	return out
}

// SuggestObjects returns security-trimmed prefix/fuzzy autocomplete suggestions across one or more
// ObjectTypes (or an InterfaceType), supporting OpenSearch and built-in PG pg_trgm + CoW Scenarios.
func (s *Service) SuggestObjects(ctx context.Context, c Caller, singleType string, req SuggestObjectsRequest) (*SuggestObjectsResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	prefix := strings.TrimSpace(req.Prefix)
	if prefix == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "prefix must not be empty")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultSuggestLimit
	}
	if limit > MaxSuggestLimit {
		limit = MaxSuggestLimit
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}

	// Resolve target ObjectTypes list.
	var targetTypes []string
	strictSingle := strings.TrimSpace(singleType) != ""
	switch {
	case strictSingle:
		if _, err := objectType(ont, singleType); err != nil {
			return nil, err
		}
		targetTypes = []string{singleType}
	case strings.TrimSpace(req.InterfaceType) != "":
		if ont.InterfaceTypes[req.InterfaceType] == nil {
			return nil, apperr.NotFound("unknown interface type %q", req.InterfaceType)
		}
		targetTypes = implementingTypes(ont, req.InterfaceType)
	case len(req.ObjectTypes) > 0:
		seen := map[string]bool{}
		for _, t := range req.ObjectTypes {
			t = strings.TrimSpace(t)
			if t == "" || seen[t] {
				continue
			}
			if _, err := objectType(ont, t); err != nil {
				return nil, err
			}
			seen[t] = true
			targetTypes = append(targetTypes, t)
		}
	default:
		for name, ot := range ont.ObjectTypes {
			if ot != nil && !ot.IsVirtual() {
				targetTypes = append(targetTypes, name)
			}
		}
		sort.Strings(targetTypes)
	}

	var allSuggestions []ObjectSuggestion
	for _, typ := range targetTypes {
		ot := ont.ObjectTypes[typ]
		if ot == nil {
			continue
		}
		if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
			if strictSingle {
				return nil, err
			}
			continue
		}
		if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
			continue
		}
		if req.Where != nil && strictSingle {
			qf, qerr := objstore.QueryFields(ont, typ, req.Where, nil)
			if qerr != nil {
				return nil, queryErr(qerr)
			}
			if _, ferr := s.checkFieldsWithScope(ctx, c, ont, qf); ferr != nil {
				return nil, ferr
			}
		}

		allowedFields := s.suggestableFieldsForCaller(c, ont, ot)
		var typeWhere *objstore.Where
		if strictSingle {
			typeWhere = req.Where
		}
		typeHits, herr := s.suggestForSingleType(ctx, c, ont, ot, allowedFields, prefix, typeWhere, req.Fuzzy, limit, req.OntologyVersion)
		if herr != nil {
			if strictSingle {
				return nil, herr
			}
			continue
		}
		allSuggestions = append(allSuggestions, typeHits...)
	}

	sort.Slice(allSuggestions, func(i, j int) bool {
		if allSuggestions[i].Score != allSuggestions[j].Score {
			return allSuggestions[i].Score > allSuggestions[j].Score
		}
		if allSuggestions[i].ObjectType != allSuggestions[j].ObjectType {
			return allSuggestions[i].ObjectType < allSuggestions[j].ObjectType
		}
		return allSuggestions[i].PK < allSuggestions[j].PK
	})
	if len(allSuggestions) > limit {
		allSuggestions = allSuggestions[:limit]
	}
	if allSuggestions == nil {
		allSuggestions = []ObjectSuggestion{}
	}
	return &SuggestObjectsResult{
		OntologyVersion: ont.Version,
		Suggestions:     allSuggestions,
	}, nil
}

func (s *Service) suggestForSingleType(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	allowedFields []string,
	prefix string,
	where *objstore.Where,
	fuzzy bool,
	limit int,
	version *int64,
) ([]ObjectSuggestion, error) {
	var candidates []*objstore.Object
	scoreHint := map[string]float64{}

	// 1. Optional OpenSearch bool_prefix / fuzzy fast path when configured and enabled on type.
	if s.OpenSearch != nil && ot.Search != nil && ot.Search.Enabled && len(allowedFields) > 0 && objstore.ScenarioOverlayFromContext(ctx) == nil {
		osFields := make([]string, 0, len(allowedFields))
		for _, f := range allowedFields {
			if slices.Contains(ot.Search.TextFields, f) {
				osFields = append(osFields, f)
			}
		}
		if len(osFields) > 0 {
			mm := map[string]any{
				"query":  prefix,
				"type":   "bool_prefix",
				"fields": osFields,
			}
			if fuzzy {
				mm["fuzziness"] = "AUTO"
			}
			body := map[string]any{
				"size":  limit * overFetchFactor,
				"query": map[string]any{"multi_match": mm},
			}
			idxName := search.IndexName(tenant.OrgFrom(ctx), ont.APIName, ot.APIName)
			if hits, _, oerr := s.OpenSearch.Search(ctx, idxName, body); oerr == nil && len(hits) > 0 {
				pks := make([]string, 0, len(hits))
				for _, h := range hits {
					pks = append(pks, h.ID)
					scoreHint[h.ID] = h.Score
				}
				visMap, _, verr := s.resolveTypesVisMap(ctx, c, ont, []string{ot.APIName}, nil)
				if verr == nil {
					if found, gerr := s.getObjects(ctx, ont, ot, pks, visMap); gerr == nil {
						for _, pk := range pks {
							if o := found[objstore.ObjectRef{Type: ot.APIName, PK: pk}]; o != nil {
								okVis, _ := s.visibleObject(ctx, c, ot, o)
								if okVis {
									candidates = append(candidates, o)
								}
							}
						}
					}
				}
			}
		}
	}

	// 2. Built-in PostgreSQL prefix + pg_trgm SQL pushdown (supports CoW Scenario overlays natively!).
	if len(candidates) == 0 && ot.HasMaterializedTable() {
		if sq, ok := s.storeFor(ctx).(SuggestSQLStore); ok {
			visMap, _, verr := s.resolveTypesVisMap(ctx, c, ont, []string{ot.APIName}, nil)
			if verr != nil {
				return nil, verr
			}
			hits, serr := sq.SuggestObjectsSQL(ctx, ont, objstore.SuggestSQLQuery{
				ObjectType: ot.APIName,
				Prefix:     prefix,
				Fields:     allowedFields,
				Where:      where,
				Fuzzy:      fuzzy,
				Limit:      limit * overFetchFactor,
				Vis:        visMap,
			})
			if serr != nil {
				return nil, queryErr(serr)
			}
			for _, h := range hits {
				okVis, verr := s.visibleObject(ctx, c, ot, h.Object)
				if verr != nil {
					return nil, verr
				}
				if okVis {
					candidates = append(candidates, h.Object)
					scoreHint[h.Object.Ref.PK] = h.Score
				}
			}
		}
	}

	// 3. Fallback for virtual tables or non-SQL test stores: search caller-visible objects via s.Search.
	if len(candidates) == 0 {
		if _, isSQL := s.storeFor(ctx).(SuggestSQLStore); !isSQL || !ot.HasMaterializedTable() {
			page, serr := s.Search(ctx, c, ot.APIName, SearchRequest{
				Where:           where,
				PageSize:        min(MaxPageSize, max(limit*10, 200)),
				OntologyVersion: version,
			})
			if serr != nil {
				return nil, serr
			}
			out := make([]ObjectSuggestion, 0, min(limit, len(page.Data)))
			for i := range page.Data {
				v := &page.Data[i]
				sc, mf, sub := scoreSuggestionView(ot, v, allowedFields, prefix, fuzzy)
				if sc <= 0 {
					continue
				}
				out = append(out, ObjectSuggestion{
					ObjectType:   ot.APIName,
					PK:           v.PK,
					RID:          v.RID,
					Title:        objectTitle(ot, v.Properties, v.PK),
					Subtitle:     sub,
					MatchedField: mf,
					Score:        sc,
					Markings:     v.Markings,
				})
			}
			return out, nil
		}
	}

	if len(candidates) == 0 {
		return nil, nil
	}

	// Pass candidates through s.views to enforce full redaction + cell masking before building titles/subtitles.
	views, err := s.views(ctx, c, ont, candidates)
	if err != nil {
		return nil, err
	}
	out := make([]ObjectSuggestion, 0, len(views))
	for i := range views {
		v := &views[i]
		// Re-score strictly against non-redacted/unmasked view properties to guarantee ZERO leakage
		// of masked/redacted values even if a lower-layer index returned a candidate!
		sc, mf, sub := scoreSuggestionView(ot, v, allowedFields, prefix, fuzzy)
		if sc <= 0 {
			continue
		}
		if hint := scoreHint[v.PK]; hint > sc && hint <= 1.0 {
			sc = math.Round(hint*1000) / 1000
		}
		out = append(out, ObjectSuggestion{
			ObjectType:   ot.APIName,
			PK:           v.PK,
			RID:          v.RID,
			Title:        objectTitle(ot, v.Properties, v.PK),
			Subtitle:     sub,
			MatchedField: mf,
			Score:        sc,
			Markings:     v.Markings,
		})
	}
	return out, nil
}

func (h *Handler) suggestObjects(w http.ResponseWriter, r *http.Request) {
	h.handleSuggest(w, r, "")
}

func (h *Handler) suggestObjectsOfType(w http.ResponseWriter, r *http.Request) {
	h.handleSuggest(w, r, chi.URLParam(r, "type"))
}

func (h *Handler) handleSuggest(w http.ResponseWriter, r *http.Request, singleType string) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req SuggestObjectsRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.SuggestObjects(r.Context(), c, singleType, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SUGGEST", singleType, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	samplePKs := make([]string, 0, min(len(res.Suggestions), 10))
	for _, sg := range res.Suggestions {
		if len(samplePKs) < 10 {
			samplePKs = append(samplePKs, sg.PK)
		}
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "SUGGEST",
		ObjectType:    singleType,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Suggestions),
		SamplePKs:     samplePKs,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"fuzzy":       req.Fuzzy,
			"objectTypes": req.ObjectTypes,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

var _ = json.Marshal
