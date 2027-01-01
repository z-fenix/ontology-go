package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ScenarioInvariantCheckResult reports one HC006 cross-object conservation invariant evaluated
// against a Copy-on-Write Scenario overlay (or inside a Scenario commit transaction).
type ScenarioInvariantCheckResult struct {
	CheckName      string   `json:"checkName"`
	ObjectType     string   `json:"objectType"`
	Kind           string   `json:"kind"`
	Link           string   `json:"link"`
	Severity       string   `json:"severity"`
	TotalEvaluated int64    `json:"totalEvaluated"`
	ViolationCount int64    `json:"violationCount"`
	SamplePKs      []string `json:"samplePks,omitempty"`
	Passed         bool     `json:"passed"`
}

// ValidateScenarioInvariantsResult is returned by POST /api/v1/ontologies/{ont}/scenarios/{scenarioId}/validate-invariants.
type ValidateScenarioInvariantsResult struct {
	ScenarioID         string                         `json:"scenarioId"`
	Ontology           string                         `json:"ontology"`
	OntologyVersion    int64                          `json:"ontologyVersion"`
	Valid              bool                           `json:"valid"`
	TotalChecks        int                            `json:"totalChecks"`
	CriticalViolations int                            `json:"criticalViolations"`
	WarningViolations  int                            `json:"warningViolations"`
	Checks             []ScenarioInvariantCheckResult `json:"checks"`
}

// ErrScenarioInvariantViolated wraps structured HC006 invariant failure details returned from CommitScenario.
type ErrScenarioInvariantViolated struct {
	Violations []ScenarioInvariantCheckResult
}

func (e *ErrScenarioInvariantViolated) Error() string {
	if len(e.Violations) == 0 {
		return "scenario violates critical cross-object invariant"
	}
	parts := make([]string, 0, len(e.Violations))
	for _, v := range e.Violations {
		parts = append(parts, fmt.Sprintf("%s.%s (%d violation(s))", v.ObjectType, v.CheckName, v.ViolationCount))
	}
	return fmt.Sprintf("scenario commit blocked by %d critical cross-object invariant(s): %s",
		len(e.Violations), strings.Join(parts, "; "))
}

func scenarioInvariantError(violations []ScenarioInvariantCheckResult) *apperr.Error {
	err := &ErrScenarioInvariantViolated{Violations: violations}
	return apperr.New(http.StatusUnprocessableEntity, "SCENARIO_INVARIANT_VIOLATED", "%s", err.Error()).
		WithDetails(map[string]any{"violations": violations})
}

func invariantExceedsThreshold(chk spec.CrossObjectInvariantCheck, total, violations int64) bool {
	if violations <= 0 {
		return false
	}
	if chk.MaxViolationRatio <= 0 || total <= 0 {
		return true
	}
	return float64(violations)/float64(total) > chk.MaxViolationRatio
}

func effectiveInvariantSeverity(chk spec.CrossObjectInvariantCheck) string {
	sev := strings.ToUpper(strings.TrimSpace(string(chk.Severity)))
	if sev == "" {
		return string(spec.HealthSeverityWarning)
	}
	return sev
}

// evaluateCrossObjectInvariantsTx evaluates all HC006 crossObjectInvariants declared on ont inside tx.
// When ctx carries a ScenarioOverlay, objstore.CountCrossObjectInvariantViolations overlays both
// edits.scenario_object_overlay and ScenarioLinkOverlay automatically.
func evaluateCrossObjectInvariantsTx(
	ctx context.Context,
	tx pgx.Tx,
	ont *spec.CompiledOntology,
	onlyCritical bool,
) ([]ScenarioInvariantCheckResult, error) {
	if ont == nil || tx == nil {
		return nil, nil
	}
	typeNames := make([]string, 0, len(ont.ObjectTypes))
	for name := range ont.ObjectTypes {
		typeNames = append(typeNames, name)
	}
	sort.Strings(typeNames)

	results := make([]ScenarioInvariantCheckResult, 0)
	for _, otName := range typeNames {
		ot := ont.ObjectTypes[otName]
		if ot == nil || !ot.HasMaterializedTable() || ot.HealthChecks == nil || len(ot.HealthChecks.CrossObjectInvariants) == 0 {
			continue
		}
		for _, chk := range ot.HealthChecks.CrossObjectInvariants {
			sev := effectiveInvariantSeverity(chk)
			if onlyCritical && sev != string(spec.HealthSeverityCritical) {
				continue
			}
			total, violations, samplePKs, err := objstore.CountCrossObjectInvariantViolations(ctx, tx, ont, otName, chk)
			if err != nil {
				return nil, fmt.Errorf("invariant %s.%s: %w", otName, chk.Name, err)
			}
			failed := invariantExceedsThreshold(chk, total, violations)
			results = append(results, ScenarioInvariantCheckResult{
				CheckName:      chk.Name,
				ObjectType:     otName,
				Kind:           strings.ToUpper(strings.TrimSpace(chk.Kind)),
				Link:           chk.Link,
				Severity:       sev,
				TotalEvaluated: total,
				ViolationCount: violations,
				SamplePKs:      samplePKs,
				Passed:         !failed,
			})
		}
	}
	return results, nil
}

// ValidateScenarioInvariants evaluates all declarative HC006 cross-object invariants against a
// Scenario's Copy-on-Write overlay without mutating baseline data.
func (e *Engine) ValidateScenarioInvariants(ctx context.Context, ontology, scenarioID string, actor Actor) (*ValidateScenarioInvariantsResult, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleViewer); err != nil {
		return nil, err
	}
	branchCtx := tenant.WithBranch(ctx, tenant.NormalizeBranch(rec.Meta.BranchName))
	ont, err := e.resolveOntology(branchCtx, nil)
	if err != nil {
		return nil, err
	}
	children, err := e.loadLinkedChildStates(branchCtx, ontology, scenarioID, actor)
	if err != nil {
		return nil, err
	}
	evalCtx := branchCtx
	if len(children) > 0 {
		fedOverlays := make(map[string]*objstore.ScenarioOverlay, 1+len(children))
		fedOverlays[ont.APIName] = rec.Overlay
		for _, ch := range children {
			fedOverlays[ch.ont.APIName] = ch.rec.Overlay
		}
		evalCtx = objstore.WithFederatedScenarioOverlays(branchCtx, fedOverlays)
	}
	checks, err := e.evaluateScenarioInvariants(evalCtx, ont, rec.Overlay, actor, false)
	if err != nil {
		return nil, err
	}
	for _, ch := range children {
		chCtx := objstore.WithFederatedScenarioOverlays(ch.ctx, objstore.FederatedScenarioOverlaysFromContext(evalCtx))
		childChecks, cerr := e.evaluateScenarioInvariants(chCtx, ch.ont, ch.rec.Overlay, actor, false)
		if cerr != nil {
			return nil, cerr
		}
		checks = append(checks, childChecks...)
	}
	res := &ValidateScenarioInvariantsResult{
		ScenarioID:      scenarioID,
		Ontology:        ont.APIName,
		OntologyVersion: ont.Version,
		Valid:           true,
		TotalChecks:     len(checks),
		Checks:          checks,
	}
	for _, chk := range checks {
		if chk.Passed {
			continue
		}
		if chk.Severity == string(spec.HealthSeverityCritical) {
			res.CriticalViolations++
			res.Valid = false
		} else {
			res.WarningViolations++
		}
	}
	return res, nil
}

func (e *Engine) evaluateScenarioInvariants(
	ctx context.Context,
	ont *spec.CompiledOntology,
	overlay *objstore.ScenarioOverlay,
	actor Actor,
	onlyCritical bool,
) ([]ScenarioInvariantCheckResult, error) {
	var checks []ScenarioInvariantCheckResult
	if pgStore, ok := e.Objects.(*objstore.Store); ok && pgStore != nil && pgStore.Pool() != nil {
		ovCtx := objstore.WithScenarioOverlay(ctx, overlay)
		err := tenant.WithReadTx(ovCtx, pgStore.Pool(), func(tx pgx.Tx) error {
			var cerr error
			checks, cerr = evaluateCrossObjectInvariantsTx(ovCtx, tx, ont, onlyCritical)
			return cerr
		})
		if err != nil {
			return nil, apperr.New(http.StatusInternalServerError, "INVARIANT_EVALUATION_FAILED", "%v", err)
		}
	} else {
		var cerr error
		checks, cerr = e.evaluateCrossObjectInvariantsInMemory(ctx, ont, overlay, onlyCritical)
		if cerr != nil {
			return nil, apperr.New(http.StatusInternalServerError, "INVARIANT_EVALUATION_FAILED", "%v", cerr)
		}
	}
	if checks == nil {
		checks = []ScenarioInvariantCheckResult{}
	}
	// Security-trim samplePKs so callers never learn unauthorized object primary keys while
	// still blocking commit on CRITICAL invariant violations.
	ovCtx := objstore.WithScenarioOverlay(ctx, overlay)
	loader := e.loaderForOverlay(overlay)
	for i := range checks {
		if len(checks[i].SamplePKs) == 0 {
			continue
		}
		ot := ont.ObjectTypes[checks[i].ObjectType]
		checks[i].SamplePKs = e.filterVisibleInvariantPKs(ovCtx, ont, ot, loader, actor, checks[i].SamplePKs)
	}
	return checks, nil
}

func (e *Engine) filterVisibleInvariantPKs(
	ctx context.Context,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	loader ObjectLoader,
	actor Actor,
	pks []string,
) []string {
	if ot == nil || len(pks) == 0 {
		return nil
	}
	if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) {
		return nil
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, actor.AuthorizedPurposesForOntology(ont.APIName)); !ok {
		return nil
	}
	refs := make([]objstore.ObjectRef, 0, len(pks))
	for _, pk := range pks {
		refs = append(refs, objstore.ObjectRef{Type: ot.APIName, PK: pk})
	}
	objs, err := loader.GetMany(ctx, ont, refs)
	if err != nil {
		return nil
	}
	visible := make([]string, 0, len(pks))
	for _, pk := range pks {
		o := objs[objstore.ObjectRef{Type: ot.APIName, PK: pk}]
		if o == nil || o.Deleted {
			continue
		}
		if !authz.SatisfiesMarkings(actor.Markings, o.Markings) {
			continue
		}
		if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
			if ok, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), o.Props); rerr != nil || !ok {
				continue
			}
		}
		if ot.Authz != nil && e.Authz != nil {
			ok, aerr := e.allowed(ctx, actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, pk))
			if aerr != nil || !ok {
				continue
			}
		}
		visible = append(visible, pk)
	}
	return visible
}

// evaluateCrossObjectInvariantsInMemory supports non-PostgreSQL unit-test stores by evaluating
// LINK_CARDINALITY and AGGREGATE_EQUALITY invariants against loaderForOverlay(overlay).
func (e *Engine) evaluateCrossObjectInvariantsInMemory(
	ctx context.Context,
	ont *spec.CompiledOntology,
	overlay *objstore.ScenarioOverlay,
	onlyCritical bool,
) ([]ScenarioInvariantCheckResult, error) {
	if ont == nil || e.Objects == nil {
		return nil, nil
	}
	loader := e.loaderForOverlay(overlay)
	loadAll := func(typ string) ([]*objstore.Object, error) {
		var all []*objstore.Object
		tok := ""
		for {
			chunk, next, err := loader.Find(ctx, ont, typ, objstore.Filter{}, objstore.Page{Size: 1000, Token: tok})
			if err != nil {
				return nil, err
			}
			for _, o := range chunk {
				if o != nil && !o.Deleted {
					all = append(all, o)
				}
			}
			if next == "" {
				break
			}
			tok = next
		}
		return all, nil
	}
	parseWhere := func(raw map[string]any) (*objstore.Where, error) {
		if len(raw) == 0 {
			return nil, nil
		}
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, err
		}
		var w objstore.Where
		if err := json.Unmarshal(b, &w); err != nil {
			return nil, err
		}
		return &w, nil
	}

	typeNames := make([]string, 0, len(ont.ObjectTypes))
	for name := range ont.ObjectTypes {
		typeNames = append(typeNames, name)
	}
	sort.Strings(typeNames)

	results := make([]ScenarioInvariantCheckResult, 0)
	for _, otName := range typeNames {
		ot := ont.ObjectTypes[otName]
		if ot == nil || !ot.HasMaterializedTable() || ot.HealthChecks == nil || len(ot.HealthChecks.CrossObjectInvariants) == 0 {
			continue
		}
		for _, chk := range ot.HealthChecks.CrossObjectInvariants {
			sev := effectiveInvariantSeverity(chk)
			if onlyCritical && sev != string(spec.HealthSeverityCritical) {
				continue
			}
			nav, ok := ont.Navigate(otName, chk.Link)
			if !ok {
				if lt := ont.LinkTypes[chk.Link]; lt != nil {
					if lt.From.ObjectType == otName {
						nav = &spec.Navigation{Link: lt, FromSide: true, Target: lt.To.ObjectType}
						ok = true
					} else if lt.To.ObjectType == otName {
						nav = &spec.Navigation{Link: lt, FromSide: false, Target: lt.From.ObjectType}
						ok = true
					}
				}
			}
			if !ok || nav == nil || nav.Link == nil {
				return nil, fmt.Errorf("invariant %s.%s: unknown link %q", otName, chk.Name, chk.Link)
			}
			lt := nav.Link
			srcWhere, err := parseWhere(chk.Where)
			if err != nil {
				return nil, err
			}
			tgtWhere, err := parseWhere(chk.TargetWhere)
			if err != nil {
				return nil, err
			}
			srcs, err := loadAll(otName)
			if err != nil {
				return nil, err
			}
			tgts, err := loadAll(nav.Target)
			if err != nil {
				return nil, err
			}
			tgtOT := ont.ObjectTypes[nav.Target]
			filteredTgts := make(map[string]*objstore.Object, len(tgts))
			for _, to := range tgts {
				if tgtWhere != nil && tgtOT != nil {
					match, merr := objstore.EvalWhere(tgtOT, to.Props, tgtWhere)
					if merr != nil || !match {
						continue
					}
				}
				filteredTgts[to.Ref.PK] = to
			}

			var viaObjs []*objstore.Object
			if lt.ViaObjectType != nil {
				viaObjs, err = loadAll(lt.ViaObjectType.ObjectType)
				if err != nil {
					return nil, err
				}
			}

			var total, violations int64
			var samples []string
			for _, so := range srcs {
				if srcWhere != nil {
					match, merr := objstore.EvalWhere(ot, so.Props, srcWhere)
					if merr != nil || !match {
						continue
					}
				}
				total++
				linked := make([]*objstore.Object, 0)
				switch {
				case lt.ForeignKey != nil:
					if lt.ForeignKey.On == otName {
						if fk := fmt.Sprint(so.Props[lt.ForeignKey.Property]); so.Props[lt.ForeignKey.Property] != nil {
							if to, exists := filteredTgts[fk]; exists {
								linked = append(linked, to)
							}
						}
					} else {
						for _, to := range filteredTgts {
							if to.Props[lt.ForeignKey.Property] != nil && fmt.Sprint(to.Props[lt.ForeignKey.Property]) == so.Ref.PK {
								linked = append(linked, to)
							}
						}
					}
				case lt.JoinTable != nil:
					if overlay != nil {
						for _, lov := range overlay.Links[lt.APIName] {
							if lov.Op == objstore.OpUnlink {
								continue
							}
							if nav.FromSide && lov.FromPK == so.Ref.PK {
								if to, exists := filteredTgts[lov.ToPK]; exists {
									linked = append(linked, to)
								}
							} else if !nav.FromSide && lov.ToPK == so.Ref.PK {
								if to, exists := filteredTgts[lov.FromPK]; exists {
									linked = append(linked, to)
								}
							}
						}
					}
				case lt.ViaObjectType != nil:
					srcProp, tgtProp := lt.ViaObjectType.FromProperty, lt.ViaObjectType.ToProperty
					if !nav.FromSide {
						srcProp, tgtProp = tgtProp, srcProp
					}
					for _, vo := range viaObjs {
						if vo.Props[srcProp] != nil && fmt.Sprint(vo.Props[srcProp]) == so.Ref.PK && vo.Props[tgtProp] != nil {
							if to, exists := filteredTgts[fmt.Sprint(vo.Props[tgtProp])]; exists {
								linked = append(linked, to)
							}
						}
					}
				}

				violated := false
				switch strings.ToUpper(strings.TrimSpace(chk.Kind)) {
				case "LINK_CARDINALITY":
					cnt := int64(len(linked))
					if chk.MinCount != nil && cnt < *chk.MinCount {
						violated = true
					}
					if chk.MaxCount != nil && cnt > *chk.MaxCount {
						violated = true
					}
				case "AGGREGATE_EQUALITY":
					srcVal, okSrc := toFloat64(so.Props[chk.SourceProperty])
					if !okSrc {
						srcVal = 0
					}
					agg := strings.ToLower(strings.TrimSpace(chk.Aggregate))
					if agg == "" {
						agg = "sum"
					}
					var aggVal float64
					switch agg {
					case "count":
						aggVal = float64(len(linked))
					case "min":
						first := true
						for _, to := range linked {
							if fv, ok := toFloat64(to.Props[chk.TargetProperty]); ok && (first || fv < aggVal) {
								aggVal, first = fv, false
							}
						}
					case "max":
						first := true
						for _, to := range linked {
							if fv, ok := toFloat64(to.Props[chk.TargetProperty]); ok && (first || fv > aggVal) {
								aggVal, first = fv, false
							}
						}
					default: // sum
						for _, to := range linked {
							if fv, ok := toFloat64(to.Props[chk.TargetProperty]); ok {
								aggVal += fv
							}
						}
					}
					tol := 0.000001
					if chk.Tolerance != nil {
						tol = *chk.Tolerance
					}
					if math.Abs(srcVal-aggVal) > tol {
						violated = true
					}
				case "PROPERTY_COMPARISON":
					srcVal := so.Props[chk.SourceProperty]
					if srcVal != nil {
						for _, to := range linked {
							tgtVal := to.Props[chk.TargetProperty]
							if tgtVal == nil {
								continue
							}
							if !evalPropertyComparison(srcVal, tgtVal, chk.Operator) {
								violated = true
								break
							}
						}
					}
				}
				if violated {
					violations++
					if len(samples) < 20 {
						samples = append(samples, so.Ref.PK)
					}
				}
			}
			failed := invariantExceedsThreshold(chk, total, violations)
			results = append(results, ScenarioInvariantCheckResult{
				CheckName:      chk.Name,
				ObjectType:     otName,
				Kind:           strings.ToUpper(strings.TrimSpace(chk.Kind)),
				Link:           chk.Link,
				Severity:       sev,
				TotalEvaluated: total,
				ViolationCount: violations,
				SamplePKs:      samples,
				Passed:         !failed,
			})
		}
	}
	return results, nil
}

func evalPropertyComparison(a, b any, op string) bool {
	if fa, oka := toFloat64(a); oka {
		if fb, okb := toFloat64(b); okb {
			switch op {
			case "==":
				return fa == fb
			case "!=":
				return fa != fb
			case "<":
				return fa < fb
			case "<=":
				return fa <= fb
			case ">":
				return fa > fb
			case ">=":
				return fa >= fb
			}
		}
	}
	if ta, oka := parseInvariantTime(a); oka {
		if tb, okb := parseInvariantTime(b); okb {
			switch op {
			case "==":
				return ta.Equal(tb)
			case "!=":
				return !ta.Equal(tb)
			case "<":
				return ta.Before(tb)
			case "<=":
				return !ta.After(tb)
			case ">":
				return ta.After(tb)
			case ">=":
				return !ta.Before(tb)
			}
		}
	}
	sa, sb := fmt.Sprint(a), fmt.Sprint(b)
	switch op {
	case "==":
		return sa == sb
	case "!=":
		return sa != sb
	case "<":
		return sa < sb
	case "<=":
		return sa <= sb
	case ">":
		return sa > sb
	case ">=":
		return sa >= sb
	}
	return true
}

func parseInvariantTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.UTC(), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return time.Time{}, false
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC(), true
			}
		}
	}
	return time.Time{}, false
}

func isScenarioInvariantErr(err error) (*ErrScenarioInvariantViolated, bool) {
	var ie *ErrScenarioInvariantViolated
	if errors.As(err, &ie) {
		return ie, true
	}
	return nil, false
}

func (h *Handler) validateScenarioInvariants(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	res, err := h.Engine.ValidateScenarioInvariants(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
