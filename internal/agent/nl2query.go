package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// NL2QueryModeLive requires a configured live LLM provider (returns 503 if unconfigured).
	NL2QueryModeLive = "live"
	// NL2QueryModeDeterministic uses ontology metadata, i18n labels, aliases, and aiHints
	// without invoking an external LLM (explicit opt-in for offline/CI environments).
	NL2QueryModeDeterministic = "deterministic"
)

// NL2QueryRequest translates a natural-language question into a reviewable structured ObjectSet query AST.
type NL2QueryRequest struct {
	Ontology   string `json:"ontology,omitempty"`
	ObjectType string `json:"objectType,omitempty"`
	Query      string `json:"query"`
	Mode       string `json:"mode,omitempty"` // live (default) | deterministic
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Locale     string `json:"locale,omitempty"` // zh-CN | en-US

	// LiveProviderOverride allows deterministic unit tests of the live JSON parsing & FIELD_NOT_PERMITTED gate.
	LiveProviderOverride Provider `json:"-"`
}

// NL2QueryFilterChip is one human-reviewable filter chip derived from the validated Where AST.
type NL2QueryFilterChip struct {
	ID         string `json:"id"`
	Field      string `json:"field"`
	FieldLabel string `json:"fieldLabel"`
	Op         string `json:"op"`
	Value      any    `json:"value,omitempty"`
	Summary    string `json:"summary"`
}

// NL2QueryAggregate describes an optional server-side aggregation plan produced from natural language.
type NL2QueryAggregate struct {
	GroupBy []string `json:"groupBy,omitempty"`
	Metrics []struct {
		Op         string  `json:"op"`
		Field      string  `json:"field,omitempty"`
		Alias      string  `json:"alias,omitempty"`
		Percentile float64 `json:"percentile,omitempty"`
	} `json:"metrics,omitempty"`
}

// NL2QueryResult is a validated, reviewable ObjectSet filter + optional aggregation plan ready
// for user confirmation before executing against query-service.
type NL2QueryResult struct {
	Ontology    string               `json:"ontology"`
	ObjectType  string               `json:"objectType"`
	Mode        string               `json:"mode"`
	Provider    string               `json:"provider,omitempty"`
	Model       string               `json:"model,omitempty"`
	Where       *objstore.Where      `json:"where,omitempty"`
	Aggregate   *NL2QueryAggregate   `json:"aggregate,omitempty"`
	Sort        []string             `json:"sort,omitempty"`
	Limit       int                  `json:"limit,omitempty"`
	Explanation string               `json:"explanation"`
	Chips       []NL2QueryFilterChip `json:"chips"`
	Warnings    []string             `json:"warnings,omitempty"`
}

// VisibleNL2Property holds the permission-trimmed metadata for one visible property.
type VisibleNL2Property struct {
	APIName     string            `json:"apiName"`
	DisplayName string            `json:"displayName,omitempty"`
	Type        string            `json:"type"`
	Enum        []string          `json:"enum,omitempty"`
	Aliases     []string          `json:"aliases,omitempty"`
	AIHints     string            `json:"aiHints,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
}

// VisibleNL2ObjectType holds the permission-trimmed metadata for one visible ObjectType.
type VisibleNL2ObjectType struct {
	APIName      string                        `json:"apiName"`
	DisplayName  string                        `json:"displayName,omitempty"`
	Description  string                        `json:"description,omitempty"`
	Aliases      []string                      `json:"aliases,omitempty"`
	AIHints      string                        `json:"aiHints,omitempty"`
	Status       string                        `json:"status,omitempty"`
	AllowedProps map[string]VisibleNL2Property `json:"-"`
	Properties   []VisibleNL2Property          `json:"properties"`
}

func sensitivityRank(s spec.Sensitivity) int {
	switch s {
	case spec.SensPublic:
		return 0
	case "", spec.SensInternal:
		return 1
	case spec.SensConfidential:
		return 2
	case spec.SensRestricted:
		return 3
	default:
		return 1
	}
}

func callerClearanceRank(caller Caller) int {
	switch strings.ToUpper(strings.TrimSpace(caller.Clearance)) {
	case "RESTRICTED", "SECRET":
		return 3
	case "CONFIDENTIAL":
		return 2
	case "INTERNAL":
		return 1
	case "PUBLIC":
		return 0
	}
	for _, g := range caller.Groups {
		if g == "sys_admin" || g == "platform_admin" {
			return 3
		}
	}
	for _, r := range caller.Roles {
		if r == "platform_admin" || r == "sys_admin" {
			return 3
		}
	}
	return 1 // default INTERNAL clearance
}

func isCallerPlatformAdmin(caller Caller) bool {
	return slices.Contains(caller.Groups, "sys_admin") ||
		slices.Contains(caller.Groups, "platform_admin") ||
		slices.Contains(caller.Roles, "platform_admin") ||
		slices.Contains(caller.Roles, "sys_admin")
}

// BuildVisibleNL2QuerySchema returns ONLY the ObjectTypes and Properties that caller is authorized
// to inspect based on CBAC Markings, Sensitivity Clearance, and visibleToRelation guards.
// Hidden/redacted metadata is NEVER included in LLM prompts.
func BuildVisibleNL2QuerySchema(ont *spec.CompiledOntology, caller Caller, requestedOT string) map[string]*VisibleNL2ObjectType {
	out := map[string]*VisibleNL2ObjectType{}
	if ont == nil {
		return out
	}
	clearance := callerClearanceRank(caller)
	isAdmin := isCallerPlatformAdmin(caller)
	callerMarks := authz.NormalizeMarkings(caller.Markings)

	otNames := make([]string, 0, len(ont.ObjectTypes))
	for name := range ont.ObjectTypes {
		otNames = append(otNames, name)
	}
	sort.Strings(otNames)

	for _, name := range otNames {
		ot := ont.ObjectTypes[name]
		if ot == nil {
			continue
		}
		if requestedOT != "" && name != requestedOT {
			continue
		}
		if len(ot.Markings) > 0 && !authz.SatisfiesMarkings(callerMarks, ot.Markings) {
			continue
		}
		if ot.Status == spec.StatusDeprecated && requestedOT == "" {
			continue
		}
		vis := &VisibleNL2ObjectType{
			APIName:      ot.APIName,
			DisplayName:  ot.DisplayName,
			Description:  ot.Description,
			Aliases:      ot.Aliases,
			AIHints:      ot.AIHints,
			Status:       string(ot.Status),
			AllowedProps: map[string]VisibleNL2Property{},
		}
		for _, pn := range ot.PropertyOrder {
			prop := ot.Properties[pn]
			if prop == nil || prop.Type.Base == spec.TVector {
				continue
			}
			if sensitivityRank(prop.Sensitivity) > clearance {
				continue
			}
			if len(prop.Markings) > 0 && !authz.SatisfiesMarkings(callerMarks, prop.Markings) {
				continue
			}
			if strings.TrimSpace(prop.VisibleToRelation) != "" && !isAdmin {
				continue
			}
			vp := VisibleNL2Property{
				APIName:     prop.APIName,
				DisplayName: prop.DisplayName,
				Type:        string(prop.Type.Base),
				Aliases:     prop.Aliases,
				AIHints:     prop.AIHints,
			}
			if len(prop.Constraints.Enum) > 0 {
				vp.Enum = append([]string(nil), prop.Constraints.Enum...)
			} else if prop.ValueType != "" {
				if vt := ont.ValueTypes[prop.ValueType]; vt != nil && len(vt.Constraints.Enum) > 0 {
					vp.Enum = append([]string(nil), vt.Constraints.Enum...)
				}
			}
			if len(prop.I18n) > 0 {
				vp.Labels = map[string]string{}
				for loc, txt := range prop.I18n {
					if txt.DisplayName != "" {
						vp.Labels[loc] = txt.DisplayName
					}
				}
			}
			vis.AllowedProps[pn] = vp
			vis.Properties = append(vis.Properties, vp)
		}
		out[name] = vis
	}
	return out
}

// NL2ObjectSet converts a natural-language query into a permission-validated ObjectSet query AST.
func (rt *Runtime) NL2ObjectSet(ctx context.Context, caller Caller, req NL2QueryRequest) (*NL2QueryResult, error) {
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "EMPTY_QUERY", Message: "query must not be empty"}
	}
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if req.Ontology != "" {
		ctx = omsclient.WithOntology(ctx, req.Ontology)
	}
	ont, err := rt.Ontologies.Active(ctx)
	if err != nil {
		return nil, &LogicError{Status: http.StatusBadGateway, Code: "OMS_UNAVAILABLE", Message: fmt.Sprintf("load ontology: %v", err)}
	}

	reqOT := strings.TrimSpace(req.ObjectType)
	if reqOT != "" {
		ot := ont.ObjectTypes[reqOT]
		if ot == nil {
			return nil, &LogicError{Status: http.StatusBadRequest, Code: "UNKNOWN_OBJECT_TYPE", Message: fmt.Sprintf("object type %q not found in ontology %q", reqOT, ont.APIName)}
		}
		if len(ot.Markings) > 0 && !authz.SatisfiesMarkings(authz.NormalizeMarkings(caller.Markings), ot.Markings) {
			return nil, &LogicError{Status: http.StatusForbidden, Code: "OBJECT_TYPE_NOT_PERMITTED", Message: fmt.Sprintf("caller lacks required markings for object type %q", reqOT)}
		}
	}

	visible := BuildVisibleNL2QuerySchema(ont, caller, reqOT)
	if len(visible) == 0 {
		return nil, &LogicError{Status: http.StatusForbidden, Code: "NO_VISIBLE_OBJECT_TYPES", Message: "no visible object types available for caller"}
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = NL2QueryModeLive
	}
	if mode != NL2QueryModeLive && mode != NL2QueryModeDeterministic {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_NL2QUERY_MODE", Message: fmt.Sprintf("mode must be 'live' or 'deterministic', got %q", req.Mode)}
	}

	var plan *NL2QueryResult
	if mode == NL2QueryModeDeterministic {
		plan = parseDeterministicNL2Query(ont, visible, reqOT, q, req.Locale)
		plan.Mode = NL2QueryModeDeterministic
		plan.Provider = "deterministic"
	} else {
		prov, modelName, perr := rt.selectLiveLogicProvider(LogicExecuteRequest{
			Provider:             req.Provider,
			Model:                req.Model,
			LiveProviderOverride: req.LiveProviderOverride,
		}, spec.LLMModelSpec{})
		if perr != nil {
			return nil, perr
		}
		livePlan, lerr := rt.invokeLiveNL2Query(ctx, prov, modelName, ont.APIName, visible, q, req.Locale)
		if lerr != nil {
			return nil, lerr
		}
		livePlan.Mode = NL2QueryModeLive
		livePlan.Provider = prov.Name()
		livePlan.Model = modelName
		plan = livePlan
	}

	plan.Ontology = ont.APIName
	if err := ValidateNL2QueryPlan(ont, visible, plan, req.Locale); err != nil {
		return nil, err
	}
	return plan, nil
}

func (rt *Runtime) invokeLiveNL2Query(
	ctx context.Context,
	prov Provider,
	modelName string,
	ontName string,
	visible map[string]*VisibleNL2ObjectType,
	queryText string,
	locale string,
) (*NL2QueryResult, error) {
	schemaList := make([]*VisibleNL2ObjectType, 0, len(visible))
	for _, v := range visible {
		schemaList = append(schemaList, v)
	}
	sort.Slice(schemaList, func(i, j int) bool { return schemaList[i].APIName < schemaList[j].APIName })
	schemaBytes, _ := json.Marshal(schemaList)

	langHint := "Respond explanation in Simplified Chinese (zh-CN)."
	if strings.EqualFold(locale, "en-US") || strings.HasPrefix(strings.ToLower(locale), "en") {
		langHint = "Respond explanation in English (en-US)."
	}
	sysPrompt := fmt.Sprintf(`You are an Ontology ObjectSet query translator.
Convert the user's natural language request into a STRICT JSON object with this schema:
{
  "objectType": "<apiName from visible schema>",
  "where": { ... optional ObjectSet Where AST using eq/gt/gte/lt/lte/in/contains/startsWith/isNull/and/or/not ... },
  "aggregate": { "groupBy": [...], "metrics": [{ "op": "count|sum|avg|min|max|countDistinct|percentile", "field": "...", "alias": "...", "percentile": 0.95 }] },
  "sort": ["field:asc|desc"],
  "limit": 50,
  "explanation": "<short human-readable summary of filters>"
}
Rules:
1. ONLY use objectType and property apiNames listed in VISIBLE_SCHEMA below. NEVER invent or reference hidden fields.
2. Output raw JSON ONLY without markdown fences.
3. %s

VISIBLE_SCHEMA:
%s`, langHint, string(schemaBytes))

	resp, err := prov.Stream(ctx, ProviderRequest{
		SystemBlocks: []SystemBlock{{Text: sysPrompt, CacheControl: true}},
		Messages: []Message{{
			Role:    "user",
			Content: []ContentBlock{{Type: "text", Text: queryText}},
		}},
		Model:     modelName,
		MaxTokens: 1024,
		Ontology:  ontName,
	}, nil)
	if err != nil {
		return nil, &LogicError{Status: http.StatusBadGateway, Code: "LLM_PROVIDER_ERROR", Message: fmt.Sprintf("nl2query provider error: %v", err)}
	}
	var sb strings.Builder
	for _, b := range resp.Blocks {
		if b.Type == "text" && b.Text != "" {
			sb.WriteString(b.Text)
		}
	}
	raw := strings.TrimSpace(sb.String())
	raw = stripMarkdownJSONFence(raw)
	var parsed NL2QueryResult
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, &LogicError{Status: http.StatusUnprocessableEntity, Code: "NL2QUERY_INVALID_JSON", Message: fmt.Sprintf("LLM returned invalid NL2Query JSON: %v", err)}
	}
	return &parsed, nil
}

func stripMarkdownJSONFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}

// ValidateNL2QueryPlan deterministically verifies the ObjectType, every referenced field in where/aggregate/sort
// against caller's permission-trimmed visible schema (rejecting unauthorized fields with 403 FIELD_NOT_PERMITTED),
// and builds reviewable filter chips.
func ValidateNL2QueryPlan(ont *spec.CompiledOntology, visible map[string]*VisibleNL2ObjectType, plan *NL2QueryResult, locale string) error {
	if plan == nil || strings.TrimSpace(plan.ObjectType) == "" {
		return &LogicError{Status: http.StatusUnprocessableEntity, Code: "NL2QUERY_NO_OBJECT_TYPE", Message: "query plan missing objectType"}
	}
	ot := ont.ObjectTypes[plan.ObjectType]
	if ot == nil {
		return &LogicError{Status: http.StatusBadRequest, Code: "UNKNOWN_OBJECT_TYPE", Message: fmt.Sprintf("unknown objectType %q", plan.ObjectType)}
	}
	visOT := visible[plan.ObjectType]
	if visOT == nil {
		return &LogicError{Status: http.StatusForbidden, Code: "OBJECT_TYPE_NOT_PERMITTED", Message: fmt.Sprintf("object type %q is not permitted for caller", plan.ObjectType)}
	}

	checkField := func(field string) error {
		field = strings.TrimSpace(field)
		if field == "" {
			return &LogicError{Status: http.StatusBadRequest, Code: "INVALID_FILTER_FIELD", Message: "empty property field in query plan"}
		}
		base := strings.SplitN(field, ".", 2)[0]
		if ot.Properties[base] == nil {
			return &LogicError{Status: http.StatusBadRequest, Code: "UNKNOWN_PROPERTY", Message: fmt.Sprintf("property %q does not exist on %s", base, ot.APIName)}
		}
		if _, allowed := visOT.AllowedProps[base]; !allowed {
			return &LogicError{Status: http.StatusForbidden, Code: "FIELD_NOT_PERMITTED", Message: fmt.Sprintf("property %q on %s is not permitted for caller", base, ot.APIName)}
		}
		return nil
	}

	isEn := strings.HasPrefix(strings.ToLower(locale), "en")
	chips := []NL2QueryFilterChip{}
	var walkWhere func(w *objstore.Where) error
	walkWhere = func(w *objstore.Where) error {
		if w == nil {
			return nil
		}
		for _, child := range w.And {
			if err := walkWhere(&child); err != nil {
				return err
			}
		}
		for _, child := range w.Or {
			if err := walkWhere(&child); err != nil {
				return err
			}
		}
		if w.Not != nil {
			if err := walkWhere(w.Not); err != nil {
				return err
			}
		}
		addChip := func(field, op string, val any) error {
			if err := checkField(field); err != nil {
				return err
			}
			lbl := field
			if vp, ok := visOT.AllowedProps[strings.SplitN(field, ".", 2)[0]]; ok {
				if isEn && vp.DisplayName != "" {
					lbl = vp.DisplayName
				} else if !isEn && vp.Labels["zh-CN"] != "" {
					lbl = vp.Labels["zh-CN"]
				} else if vp.DisplayName != "" {
					lbl = vp.DisplayName
				}
			}
			chips = append(chips, NL2QueryFilterChip{
				ID:         fmt.Sprintf("chip_%d", len(chips)+1),
				Field:      field,
				FieldLabel: lbl,
				Op:         op,
				Value:      val,
				Summary:    fmt.Sprintf("%s %s %v", lbl, op, val),
			})
			return nil
		}
		if w.Eq != nil {
			if err := addChip(w.Eq.Field, "eq", w.Eq.Value); err != nil {
				return err
			}
		}
		if w.Gt != nil {
			if err := addChip(w.Gt.Field, "gt", w.Gt.Value); err != nil {
				return err
			}
		}
		if w.Gte != nil {
			if err := addChip(w.Gte.Field, "gte", w.Gte.Value); err != nil {
				return err
			}
		}
		if w.Lt != nil {
			if err := addChip(w.Lt.Field, "lt", w.Lt.Value); err != nil {
				return err
			}
		}
		if w.Lte != nil {
			if err := addChip(w.Lte.Field, "lte", w.Lte.Value); err != nil {
				return err
			}
		}
		if w.In != nil {
			if err := addChip(w.In.Field, "in", w.In.Values); err != nil {
				return err
			}
		}
		if w.Contains != nil {
			if err := addChip(w.Contains.Field, "contains", w.Contains.Value); err != nil {
				return err
			}
		}
		if w.StartsWith != nil {
			if err := addChip(w.StartsWith.Field, "startsWith", w.StartsWith.Value); err != nil {
				return err
			}
		}
		if w.IsNull != nil {
			if err := addChip(w.IsNull.Field, "isNull", true); err != nil {
				return err
			}
		}
		if w.WithinDistance != nil {
			if err := addChip(w.WithinDistance.Field, "withinDistance", fmt.Sprintf("%.0fm", w.WithinDistance.DistanceMeters)); err != nil {
				return err
			}
		}
		if w.WithinPolygon != nil {
			if err := addChip(w.WithinPolygon.Field, "withinPolygon", "Polygon"); err != nil {
				return err
			}
		}
		if w.Intersects != nil {
			if err := addChip(w.Intersects.Field, "intersects", "GeoShape"); err != nil {
				return err
			}
		}
		if w.GeoContains != nil {
			if err := addChip(w.GeoContains.Field, "contains", "GeoShape"); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walkWhere(plan.Where); err != nil {
		return err
	}

	if plan.Aggregate != nil {
		for _, gb := range plan.Aggregate.GroupBy {
			if err := checkField(gb); err != nil {
				return err
			}
		}
		for _, m := range plan.Aggregate.Metrics {
			if m.Field != "" {
				if err := checkField(m.Field); err != nil {
					return err
				}
			}
		}
	}
	for _, s := range plan.Sort {
		col := strings.TrimSpace(strings.SplitN(s, ":", 2)[0])
		if col != "" {
			if err := checkField(col); err != nil {
				return err
			}
		}
	}
	plan.Chips = chips
	if plan.Limit <= 0 || plan.Limit > 200 {
		plan.Limit = 50
	}
	return nil
}

var (
	reNumericClause = regexp.MustCompile(`(?i)(>=|<=|>|<|大于等于|不小于|至少|小于等于|不大于|最多|大于|超过|高于|小于|低于|greater\s+than\s+or\s+equal\s+to|greater\s+than|more\s+than|at\s+least|less\s+than\s+or\s+equal\s+to|less\s+than|under|below)\s*(-?\d+(?:\.\d+)?)`)
	reExplicitEq    = regexp.MustCompile(`(?i)([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:=|==|:)\s*["']?([A-Za-z0-9_.-]+)["']?`)
)

func parseDeterministicNL2Query(
	ont *spec.CompiledOntology,
	visible map[string]*VisibleNL2ObjectType,
	requestedOT string,
	query string,
	locale string,
) *NL2QueryResult {
	lowQ := strings.ToLower(query)
	targetOT := requestedOT
	if targetOT == "" {
		bestScore := -1
		names := make([]string, 0, len(visible))
		for n := range visible {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			v := visible[n]
			score := 0
			for _, tok := range append([]string{v.APIName, v.DisplayName}, v.Aliases...) {
				t := strings.ToLower(strings.TrimSpace(tok))
				if t != "" && strings.Contains(lowQ, t) {
					score += 10 + len(t)
				}
			}
			for _, p := range v.Properties {
				for _, ev := range p.Enum {
					if len(ev) >= 2 && strings.Contains(lowQ, strings.ToLower(ev)) {
						score += 4
					}
				}
				for _, al := range append([]string{p.APIName, p.DisplayName}, p.Aliases...) {
					t := strings.ToLower(strings.TrimSpace(al))
					if len(t) >= 2 && strings.Contains(lowQ, t) {
						score += 3
					}
				}
			}
			if score > bestScore {
				bestScore = score
				targetOT = n
			}
		}
	}
	visOT := visible[targetOT]
	clauses := []objstore.Where{}
	seenKey := map[string]bool{}
	addClause := func(key string, w objstore.Where) {
		if !seenKey[key] {
			seenKey[key] = true
			clauses = append(clauses, w)
		}
	}

	if visOT != nil {
		// 1. Explicit key=value / key:value matches on visible properties.
		for _, m := range reExplicitEq.FindAllStringSubmatch(query, -1) {
			k, val := m[1], m[2]
			for _, p := range visOT.Properties {
				if strings.EqualFold(p.APIName, k) {
					addClause("eq:"+p.APIName, objstore.Where{Eq: &objstore.Cmp{Field: p.APIName, Value: coerceDetVal(p.Type, val)}})
				}
			}
		}

		// 2. Enum matches across visible properties.
		for _, p := range visOT.Properties {
			for _, ev := range p.Enum {
				if ev != "" && strings.Contains(lowQ, strings.ToLower(ev)) {
					addClause("eq:"+p.APIName, objstore.Where{Eq: &objstore.Cmp{Field: p.APIName, Value: ev}})
				}
			}
		}

		// 3. Numeric comparator matches bound to nearest mentioned numeric visible property.
		var numericProps []VisibleNL2Property
		for _, p := range visOT.Properties {
			if p.Type == "integer" || p.Type == "long" || p.Type == "double" || p.Type == "decimal" {
				numericProps = append(numericProps, p)
			}
		}
		if len(numericProps) > 0 {
			for _, m := range reNumericClause.FindAllStringSubmatch(query, -1) {
				rawOp, rawNum := strings.ToLower(strings.TrimSpace(m[1])), m[2]
				num, err := strconv.ParseFloat(rawNum, 64)
				if err != nil {
					continue
				}
				chosen := numericProps[0]
				for _, np := range numericProps {
					matched := false
					tokens := append([]string{np.APIName, np.DisplayName}, np.Aliases...)
					for _, lbl := range np.Labels {
						tokens = append(tokens, lbl)
					}
					for _, tok := range tokens {
						t := strings.ToLower(strings.TrimSpace(tok))
						if len(t) >= 2 && strings.Contains(lowQ, t) {
							chosen = np
							matched = true
							break
						}
					}
					if matched {
						break
					}
				}
				var val any = num
				if chosen.Type == "integer" || chosen.Type == "long" {
					val = int64(num)
				}
				switch rawOp {
				case ">=", "大于等于", "不小于", "至少", "at least", "greater than or equal to":
					addClause("gte:"+chosen.APIName, objstore.Where{Gte: &objstore.Cmp{Field: chosen.APIName, Value: val}})
				case "<=", "小于等于", "不大于", "最多", "less than or equal to":
					addClause("lte:"+chosen.APIName, objstore.Where{Lte: &objstore.Cmp{Field: chosen.APIName, Value: val}})
				case ">", "大于", "超过", "高于", "greater than", "more than":
					addClause("gt:"+chosen.APIName, objstore.Where{Gt: &objstore.Cmp{Field: chosen.APIName, Value: val}})
				case "<", "小于", "低于", "less than", "under", "below":
					addClause("lt:"+chosen.APIName, objstore.Where{Lt: &objstore.Cmp{Field: chosen.APIName, Value: val}})
				}
			}
		}
	}

	var where *objstore.Where
	if len(clauses) == 1 {
		where = &clauses[0]
	} else if len(clauses) > 1 {
		where = &objstore.Where{And: clauses}
	}

	var agg *NL2QueryAggregate
	if strings.Contains(lowQ, "group by") || strings.Contains(query, "分组") || strings.Contains(query, "统计") || strings.Contains(lowQ, "count by") {
		if visOT != nil {
			for _, p := range visOT.Properties {
				if p.Type == "string" {
					tokens := append([]string{p.APIName, p.DisplayName}, p.Aliases...)
					for _, lbl := range p.Labels {
						tokens = append(tokens, lbl)
					}
					for _, tok := range tokens {
						t := strings.ToLower(strings.TrimSpace(tok))
						if len(t) >= 2 && strings.Contains(lowQ, t) {
							agg = &NL2QueryAggregate{GroupBy: []string{p.APIName}}
							agg.Metrics = append(agg.Metrics, struct {
								Op         string  `json:"op"`
								Field      string  `json:"field,omitempty"`
								Alias      string  `json:"alias,omitempty"`
								Percentile float64 `json:"percentile,omitempty"`
							}{Op: "count", Alias: "count"})
							break
						}
					}
					if agg != nil {
						break
					}
				}
			}
		}
	}

	isEn := strings.HasPrefix(strings.ToLower(locale), "en")
	expl := fmt.Sprintf("已按语义模型解析目标对象 %s，生成 %d 条可审阅筛选条件。", targetOT, len(clauses))
	if isEn {
		expl = fmt.Sprintf("Translated query for %s with %d reviewable filter condition(s).", targetOT, len(clauses))
	}
	return &NL2QueryResult{
		Ontology:    ont.APIName,
		ObjectType:  targetOT,
		Where:       where,
		Aggregate:   agg,
		Limit:       50,
		Explanation: expl,
	}
}

func coerceDetVal(propType, raw string) any {
	switch propType {
	case "integer", "long":
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case "double":
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
	case "boolean":
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	}
	return raw
}

func (h *Handler) nl2query(w http.ResponseWriter, r *http.Request, caller Caller) {
	var req NL2QueryRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if req.Mode == "" {
		if hdr := strings.TrimSpace(r.Header.Get(HeaderProviderMode)); hdr != "" {
			req.Mode = hdr
		}
	}
	if req.Ontology == "" {
		req.Ontology = strings.TrimSpace(r.URL.Query().Get("ontology"))
	}
	res, err := h.Runtime.NL2ObjectSet(r.Context(), caller, req)
	if err != nil {
		var le *LogicError
		if errors.As(err, &le) {
			writeJSON(w, le.Status, le)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "NL2QUERY_ERROR", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
