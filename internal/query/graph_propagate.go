package query

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/google/cel-go/cel"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const (
	// MaxPropagationHops hard-caps BFS What-If cascade depth.
	MaxPropagationHops = 4
	// DefaultPropagationHops is used when maxHops is omitted.
	DefaultPropagationHops = 2
	// MaxPropagationNodes hard-caps total visited/evaluated nodes per What-If propagation call.
	MaxPropagationNodes = 200
	// DefaultPropagationNodes is used when maxNodes is omitted.
	DefaultPropagationNodes = 100
)

// PropagationSeedOverride specifies one hypothetical property change on a seed object inside a CoW Scenario.
type PropagationSeedOverride struct {
	ObjectType string         `json:"objectType"`
	PK         string         `json:"pk"`
	Overrides  map[string]any `json:"overrides"`
}

// PropagationRule declares one deterministic CEL or read-only FunctionType hop rule.
type PropagationRule struct {
	ID             string            `json:"id,omitempty"`
	FromType       string            `json:"fromType"`
	LinkNav        string            `json:"linkNav"`
	ToType         string            `json:"toType,omitempty"`
	Condition      string            `json:"condition,omitempty"`      // optional boolean CEL expr using source, target, hop
	SetExpressions map[string]string `json:"setExpressions,omitempty"` // targetProp -> CEL expr using source, target, hop
	FunctionType   string            `json:"functionType,omitempty"`   // optional read-only FunctionType returning map[string]any
	FunctionParams map[string]string `json:"functionParams,omitempty"` // paramName -> CEL expr
}

// GraphPropagateRequest runs a deterministic CoW Scenario What-If cascade simulation across ontology links.
type GraphPropagateRequest struct {
	ScenarioID      string                    `json:"scenarioId,omitempty"`
	SeedOverrides   []PropagationSeedOverride `json:"seedOverrides"`
	Rules           []PropagationRule         `json:"rules"`
	MaxHops         int                       `json:"maxHops,omitempty"`
	MaxNodes        int                       `json:"maxNodes,omitempty"`
	ApplyToScenario bool                      `json:"applyToScenario,omitempty"`
	OntologyVersion *int64                    `json:"ontologyVersion,omitempty"`
}

// PropagatedNodeImpact reports the before/after state and delta for one affected object.
type PropagatedNodeImpact struct {
	ObjectType string         `json:"objectType"`
	PK         string         `json:"pk"`
	Title      string         `json:"title"`
	Hop        int            `json:"hop"`
	CausedBy   string         `json:"causedBy"`
	Before     map[string]any `json:"before"`
	After      map[string]any `json:"after"`
	Delta      map[string]any `json:"delta"`
	Redacted   []string       `json:"__redacted,omitempty"`
}

// GraphPropagateResult is returned by POST /api/v1/ontologies/{ont}/graph/propagate.
type GraphPropagateResult struct {
	ScenarioID        string                 `json:"scenarioId"`
	OntologyVersion   int64                  `json:"ontologyVersion"`
	AppliedToScenario bool                   `json:"appliedToScenario"`
	ActionRID         string                 `json:"actionRid,omitempty"`
	MaxHops           int                    `json:"maxHops"`
	VisitedNodes      int                    `json:"visitedNodes"`
	Truncated         bool                   `json:"truncated,omitempty"`
	AffectedNodes     []PropagatedNodeImpact `json:"affectedNodes"`
}

type compiledPropagationRule struct {
	rule       PropagationRule
	targetType string
	navName    string
	condProg   cel.Program
	setProgs   map[string]cel.Program
	fnProgs    map[string]cel.Program
}

func newPropagationCELEnv() (*cel.Env, error) {
	return cel.NewEnv(
		cel.Variable("source", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("target", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("hop", cel.IntType),
	)
}

func compilePropagationRules(ont *spec.CompiledOntology, rules []PropagationRule) ([]compiledPropagationRule, error) {
	if len(rules) == 0 {
		return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules must declare at least one propagation rule")
	}
	env, err := newPropagationCELEnv()
	if err != nil {
		return nil, err
	}
	out := make([]compiledPropagationRule, 0, len(rules))
	for i, r := range rules {
		fromType := strings.TrimSpace(r.FromType)
		linkNav := strings.TrimSpace(r.LinkNav)
		if fromType == "" || linkNav == "" {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d] requires fromType and linkNav", i)
		}
		if ont.ObjectTypes[fromType] == nil {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: unknown fromType %q", i, fromType)
		}
		nav, ok := ont.Navigate(fromType, linkNav)
		if !ok {
			// Also allow specifying LinkType apiName when unambiguous from fromType.
			for _, lt := range ont.LinkTypes {
				if lt.APIName == linkNav {
					if lt.From.ObjectType == fromType {
						nav, ok = ont.Navigate(fromType, lt.From.APIName)
						linkNav = lt.From.APIName
						break
					}
					if lt.To.ObjectType == fromType {
						nav, ok = ont.Navigate(fromType, lt.To.APIName)
						linkNav = lt.To.APIName
						break
					}
				}
			}
		}
		if !ok || nav == nil {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: unknown linkNav %q from %s", i, r.LinkNav, fromType)
		}
		if r.ToType != "" && r.ToType != nav.Target {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: toType %q does not match link target %q", i, r.ToType, nav.Target)
		}
		tgtOT := ont.ObjectTypes[nav.Target]
		if tgtOT == nil {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: target objectType %q not found", i, nav.Target)
		}
		if len(r.SetExpressions) == 0 && strings.TrimSpace(r.FunctionType) == "" {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d] must declare setExpressions or functionType", i)
		}

		cr := compiledPropagationRule{
			rule:       r,
			targetType: nav.Target,
			navName:    linkNav,
			setProgs:   map[string]cel.Program{},
			fnProgs:    map[string]cel.Program{},
		}
		if cond := strings.TrimSpace(r.Condition); cond != "" {
			ast, iss := env.Compile(cond)
			if iss != nil && iss.Err() != nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d].condition CEL error: %v", i, iss.Err())
			}
			prog, perr := env.Program(ast)
			if perr != nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d].condition program error: %v", i, perr)
			}
			cr.condProg = prog
		}
		for propName, expr := range r.SetExpressions {
			prop := tgtOT.Properties[propName]
			if prop == nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: unknown target property %s.%s", i, tgtOT.APIName, propName)
			}
			if propName == tgtOT.PrimaryKey || prop.IsDerived() {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: cannot propagate into primary key or derived property %s.%s", i, tgtOT.APIName, propName)
			}
			ast, iss := env.Compile(expr)
			if iss != nil && iss.Err() != nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d].setExpressions[%q] CEL error: %v", i, propName, iss.Err())
			}
			prog, perr := env.Program(ast)
			if perr != nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d].setExpressions[%q] program error: %v", i, propName, perr)
			}
			cr.setProgs[propName] = prog
		}
		if fn := strings.TrimSpace(r.FunctionType); fn != "" {
			if ont.FunctionTypes[fn] == nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d]: unknown read-only functionType %q", i, fn)
			}
			for pk, expr := range r.FunctionParams {
				ast, iss := env.Compile(expr)
				if iss != nil && iss.Err() != nil {
					return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d].functionParams[%q] CEL error: %v", i, pk, iss.Err())
				}
				prog, perr := env.Program(ast)
				if perr != nil {
					return nil, apperr.BadRequest("INVALID_PROPAGATION_RULE", "rules[%d].functionParams[%q] program error: %v", i, pk, perr)
				}
				cr.fnProgs[pk] = prog
			}
		}
		out = append(out, cr)
	}
	return out, nil
}

func celNativeVal(v any) any {
	switch x := v.(type) {
	case json.Number:
		if iv, err := x.Int64(); err == nil {
			return iv
		}
		if fv, err := x.Float64(); err == nil {
			return fv
		}
		return x.String()
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case float32:
		return float64(x)
	default:
		return v
	}
}

func coerceEvaluatedProp(prop *spec.Property, v any) any {
	if v == nil || prop == nil {
		return v
	}
	switch prop.Type.Base {
	case spec.TInteger, spec.TLong:
		switch x := v.(type) {
		case float64:
			return int64(x)
		case int:
			return int64(x)
		case int64:
			return x
		}
	case spec.TDouble:
		switch x := v.(type) {
		case int64:
			return float64(x)
		case int:
			return float64(x)
		case float64:
			return x
		}
	}
	return v
}

func clonePropMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = celNativeVal(v)
	}
	return out
}

// PropagateGraph executes a bounded, deterministic, security-trimmed What-If propagation simulation
// strictly inside an explicit Copy-on-Write Scenario. It never mutates production data or fires webhooks.
func (s *Service) PropagateGraph(ctx context.Context, c Caller, req GraphPropagateRequest) (*GraphPropagateResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))

	scenarioID := strings.TrimSpace(req.ScenarioID)
	if scenarioID == "" {
		if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
			scenarioID = ov.ScenarioID
		}
	}
	if scenarioID == "" {
		return nil, apperr.BadRequest("SCENARIO_REQUIRED",
			"graph propagation requires an explicit Copy-on-Write scenarioId; production main is never mutated")
	}

	maxHops := req.MaxHops
	if maxHops == 0 {
		maxHops = DefaultPropagationHops
	}
	if maxHops < 1 || maxHops > MaxPropagationHops {
		return nil, apperr.BadRequest("INVALID_PROPAGATION_LIMIT", "maxHops must be between 1 and %d", MaxPropagationHops)
	}
	maxNodes := req.MaxNodes
	if maxNodes == 0 {
		maxNodes = DefaultPropagationNodes
	}
	if maxNodes < 1 || maxNodes > MaxPropagationNodes {
		return nil, apperr.BadRequest("INVALID_PROPAGATION_LIMIT", "maxNodes must be between 1 and %d", MaxPropagationNodes)
	}
	if len(req.SeedOverrides) == 0 {
		return nil, apperr.BadRequest("INVALID_PROPAGATION_SEED", "seedOverrides must declare at least one seed object override")
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}

	// Ensure scenario context is validated and attached (enforces creator/approver ownership, branch match, version match).
	ctx, err = s.WithScenario(ctx, ont.APIName, scenarioID, c)
	if err != nil {
		return nil, err
	}
	if req.ApplyToScenario {
		if s.Scenarios == nil {
			return nil, apperr.New(http.StatusNotImplemented, "SCENARIOS_UNAVAILABLE", "scenario store is not configured")
		}
		rec, err := s.Scenarios.GetScenario(ctx, ont.APIName, scenarioID)
		if err != nil {
			return nil, err
		}
		if rec.Meta.Status != objstore.ScenarioOpen {
			return nil, apperr.Conflict("SCENARIO_NOT_OPEN", "scenario %s is %s; only OPEN scenarios accept propagation writeback", scenarioID, rec.Meta.Status)
		}
	}

	compiledRules, err := compilePropagationRules(ont, req.Rules)
	if err != nil {
		return nil, err
	}

	type nodeKey struct {
		typ string
		pk  string
	}
	type nodeState struct {
		typ      string
		pk       string
		title    string
		version  int64
		markings []string
		redacted []string
		before   map[string]any
		after    map[string]any
		delta    map[string]any
		firstHop int
		causedBy string
		modified bool
	}

	states := map[nodeKey]*nodeState{}
	loadNode := func(typ, pk string, hop int, causedBy string) (*nodeState, error) {
		k := nodeKey{typ: typ, pk: pk}
		if st, exists := states[k]; exists {
			return st, nil
		}
		if len(states) >= maxNodes {
			return nil, nil
		}
		v, _, err := s.Get(ctx, c, req.OntologyVersion, typ, pk)
		if err != nil {
			return nil, err
		}
		ot := ont.ObjectTypes[typ]
		before := clonePropMap(v.Properties)
		after := clonePropMap(v.Properties)
		st := &nodeState{
			typ:      typ,
			pk:       pk,
			title:    objectTitle(ot, v.Properties, pk),
			version:  v.Version,
			markings: v.Markings,
			redacted: v.Redacted,
			before:   before,
			after:    after,
			delta:    map[string]any{},
			firstHop: hop,
			causedBy: causedBy,
		}
		states[k] = st
		return st, nil
	}

	// 1. Apply seed overrides (hop 0) with strict PK/derived/redaction protection.
	var frontier []nodeKey
	for i, seed := range req.SeedOverrides {
		typ := strings.TrimSpace(seed.ObjectType)
		pk := strings.TrimSpace(seed.PK)
		if typ == "" || pk == "" || len(seed.Overrides) == 0 {
			return nil, apperr.BadRequest("INVALID_PROPAGATION_SEED", "seedOverrides[%d] requires objectType, pk, and non-empty overrides", i)
		}
		ot, err := objectType(ont, typ)
		if err != nil {
			return nil, err
		}
		st, err := loadNode(typ, pk, 0, "seed")
		if err != nil {
			return nil, err
		}
		if st == nil {
			continue
		}
		for propName, rawVal := range seed.Overrides {
			prop := ot.Properties[propName]
			if prop == nil {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_SEED", "unknown property %s.%s", typ, propName)
			}
			if propName == ot.PrimaryKey || prop.IsDerived() {
				return nil, apperr.BadRequest("INVALID_PROPAGATION_SEED", "cannot override primary key or derived property %s.%s", typ, propName)
			}
			if slices.Contains(st.redacted, propName) {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"cannot override redacted property %s.%s", typ, propName)
			}
			val := coerceEvaluatedProp(prop, celNativeVal(rawVal))
			st.after[propName] = val
			st.delta[propName] = val
			st.modified = true
		}
		frontier = append(frontier, nodeKey{typ: typ, pk: pk})
	}

	// 2. Deterministic BFS hop-by-hop propagation.
	truncated := false
	for hop := 1; hop <= maxHops && len(frontier) > 0; hop++ {
		nextSet := map[nodeKey]bool{}
		var nextFrontier []nodeKey

		for _, srcKey := range frontier {
			srcState := states[srcKey]
			if srcState == nil {
				continue
			}
			for _, cr := range compiledRules {
				if cr.rule.FromType != srcState.typ {
					continue
				}
				linksPage, err := s.Links(ctx, c, req.OntologyVersion, srcState.typ, srcState.pk, cr.navName, MaxPropagationNodes)
				if err != nil {
					return nil, err
				}
				tgtOT := ont.ObjectTypes[cr.targetType]
				for _, neighbor := range linksPage.Data {
					if len(states) >= maxNodes && states[nodeKey{typ: cr.targetType, pk: neighbor.PK}] == nil {
						truncated = true
						break
					}
					tgtState, err := loadNode(cr.targetType, neighbor.PK, hop, fmt.Sprintf("%s:%s->%s", srcState.typ, srcState.pk, cr.navName))
					if err != nil {
						continue
					}
					if tgtState == nil {
						truncated = true
						break
					}
					actVars := map[string]any{
						"source": srcState.after,
						"target": tgtState.after,
						"hop":    int64(hop),
					}
					if cr.condProg != nil {
						val, _, evalErr := cr.condProg.Eval(actVars)
						if evalErr != nil {
							return nil, apperr.BadRequest("PROPAGATION_EVAL_FAILED", "rule condition evaluation failed: %v", evalErr)
						}
						condBool, ok := val.Value().(bool)
						if !ok || !condBool {
							continue
						}
					}

					computedUpdates := map[string]any{}
					if cr.rule.FunctionType != "" {
						fnParams := map[string]any{}
						for pk, prog := range cr.fnProgs {
							val, _, evalErr := prog.Eval(actVars)
							if evalErr != nil {
								return nil, apperr.BadRequest("PROPAGATION_EVAL_FAILED", "function param %q evaluation failed: %v", pk, evalErr)
							}
							fnParams[pk] = val.Value()
						}
						fnRes, ferr := s.ExecuteFunction(ctx, c, cr.rule.FunctionType, ExecuteFunctionRequest{
							Parameters:      fnParams,
							OntologyVersion: req.OntologyVersion,
						})
						if ferr != nil {
							return nil, ferr
						}
						if outMap, ok := fnRes.Output.(map[string]any); ok {
							for k, v := range outMap {
								computedUpdates[k] = v
							}
						}
					}
					for propName, prog := range cr.setProgs {
						val, _, evalErr := prog.Eval(actVars)
						if evalErr != nil {
							return nil, apperr.BadRequest("PROPAGATION_EVAL_FAILED", "setExpression[%q] evaluation failed: %v", propName, evalErr)
						}
						computedUpdates[propName] = val.Value()
					}

					changed := false
					for propName, rawVal := range computedUpdates {
						prop := tgtOT.Properties[propName]
						if prop == nil || propName == tgtOT.PrimaryKey || prop.IsDerived() {
							continue
						}
						// Never read or overwrite redacted fields on target objects.
						if slices.Contains(tgtState.redacted, propName) {
							continue
						}
						val := coerceEvaluatedProp(prop, celNativeVal(rawVal))
						if !reflect.DeepEqual(tgtState.after[propName], val) {
							tgtState.after[propName] = val
							tgtState.delta[propName] = val
							tgtState.modified = true
							changed = true
						}
					}
					if changed {
						nk := nodeKey{typ: tgtState.typ, pk: tgtState.pk}
						if !nextSet[nk] {
							nextSet[nk] = true
							nextFrontier = append(nextFrontier, nk)
						}
					}
				}
			}
		}
		frontier = nextFrontier
	}

	affected := make([]PropagatedNodeImpact, 0)
	var overlays []objstore.ScenarioObjectOverlay
	var edits []objstore.Edit
	for _, st := range states {
		if !st.modified || len(st.delta) == 0 {
			continue
		}
		// Strip redacted keys defensively from before/after/delta views.
		cleanBefore := clonePropMap(st.before)
		cleanAfter := clonePropMap(st.after)
		cleanDelta := clonePropMap(st.delta)
		for _, rk := range st.redacted {
			delete(cleanBefore, rk)
			delete(cleanAfter, rk)
			delete(cleanDelta, rk)
		}
		affected = append(affected, PropagatedNodeImpact{
			ObjectType: st.typ,
			PK:         st.pk,
			Title:      st.title,
			Hop:        st.firstHop,
			CausedBy:   st.causedBy,
			Before:     cleanBefore,
			After:      cleanAfter,
			Delta:      cleanDelta,
			Redacted:   st.redacted,
		})
	}
	sort.Slice(affected, func(i, j int) bool {
		if affected[i].Hop != affected[j].Hop {
			return affected[i].Hop < affected[j].Hop
		}
		if affected[i].ObjectType != affected[j].ObjectType {
			return affected[i].ObjectType < affected[j].ObjectType
		}
		return affected[i].PK < affected[j].PK
	})

	actionRID := ""
	if req.ApplyToScenario && len(affected) > 0 {
		// Load full stored baseline props so untouched redacted properties are preserved cleanly in FullProps.
		refs := make([]objstore.ObjectRef, len(affected))
		for i, a := range affected {
			refs[i] = objstore.ObjectRef{Type: a.ObjectType, PK: a.PK}
		}
		rawStored, err := s.storeFor(ctx).GetMany(ctx, ont, refs)
		if err != nil {
			return nil, err
		}
		for _, a := range affected {
			ref := objstore.ObjectRef{Type: a.ObjectType, PK: a.PK}
			fullProps := map[string]any{}
			var baseVer int64
			var marks []string
			if orig := rawStored[ref]; orig != nil {
				baseVer = orig.Version
				marks = orig.Markings
				for k, v := range orig.Props {
					fullProps[k] = v
				}
			} else {
				for k, v := range a.Before {
					fullProps[k] = v
				}
			}
			for k, v := range a.Delta {
				fullProps[k] = v
			}
			overlays = append(overlays, objstore.ScenarioObjectOverlay{
				ObjectType:  a.ObjectType,
				ObjectPK:    a.PK,
				BaseVersion: baseVer,
				SimVersion:  baseVer + 1,
				Op:          objstore.OpModify,
				PropsDelta:  a.Delta,
				FullProps:   fullProps,
				Markings:    marks,
			})
			edits = append(edits, objstore.Edit{
				Op:      objstore.OpModify,
				Ref:     ref,
				Changes: a.Delta,
			})
		}
		actionRID = "ri.scenario-action.propagate." + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		_, err = s.Scenarios.AppendScenarioAction(ctx, ont.APIName, scenarioID, objstore.ScenarioActionEntry{
			ScenarioID: scenarioID,
			ActionRID:  actionRID,
			ActionType: "graph.propagate",
			ActorID:    c.ID,
			OnBehalfOf: c.OnBehalfOf,
			Parameters: map[string]any{
				"maxHops":       maxHops,
				"seedCount":     len(req.SeedOverrides),
				"ruleCount":     len(req.Rules),
				"affectedCount": len(affected),
			},
			Edits: edits,
		}, overlays, nil)
		if err != nil {
			return nil, err
		}
	}

	return &GraphPropagateResult{
		ScenarioID:        scenarioID,
		OntologyVersion:   ont.Version,
		AppliedToScenario: req.ApplyToScenario && len(affected) > 0,
		ActionRID:         actionRID,
		MaxHops:           maxHops,
		VisitedNodes:      len(states),
		Truncated:         truncated,
		AffectedNodes:     affected,
	}, nil
}

func (h *Handler) graphPropagate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req GraphPropagateRequest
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
	res, err := h.Service.PropagateGraph(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GRAPH_PROPAGATE", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	samplePKs := make([]string, 0, min(len(res.AffectedNodes), 10))
	for i := 0; i < len(res.AffectedNodes) && i < 10; i++ {
		samplePKs = append(samplePKs, res.AffectedNodes[i].PK)
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "GRAPH_PROPAGATE",
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.AffectedNodes),
		SamplePKs:     samplePKs,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"scenarioId":        res.ScenarioID,
			"appliedToScenario": res.AppliedToScenario,
			"visitedNodes":      res.VisitedNodes,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
