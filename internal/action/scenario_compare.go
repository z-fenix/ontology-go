package action

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// ScenarioCompareMetricSpec selects one numeric KPI aggregation to compare across scenarios.
type ScenarioCompareMetricSpec struct {
	ID         string `json:"id"`
	Label      string `json:"label,omitempty"`
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	Op         string `json:"op"` // sum | avg | min | max | count
}

// CompareScenariosRequest compares 1..6 Copy-on-Write Scenarios side-by-side against Production baseline.
type CompareScenariosRequest struct {
	ScenarioIDs []string                    `json:"scenarioIds"`
	Metrics     []ScenarioCompareMetricSpec `json:"metrics,omitempty"`
}

// ScenarioMetricValue reports baseline vs scenario KPI values and delta.
type ScenarioMetricValue struct {
	MetricID     string   `json:"metricId"`
	Label        string   `json:"label"`
	ObjectType   string   `json:"objectType"`
	Property     string   `json:"property"`
	Op           string   `json:"op"`
	Baseline     float64  `json:"baseline"`
	ScenarioVal  float64  `json:"scenarioValue"`
	Delta        float64  `json:"delta"`
	DeltaPercent *float64 `json:"deltaPercent,omitempty"`
}

// ScenarioCompareColumn summarizes one candidate scenario in the comparison matrix.
type ScenarioCompareColumn struct {
	ScenarioID         string                `json:"scenarioId"`
	Name               string                `json:"name"`
	Status             string                `json:"status"`
	BaseOntologyVer    int64                 `json:"baseOntologyVersion"`
	StepCount          int                   `json:"stepCount"`
	Summary            EditSummary           `json:"summary"`
	ImpactedByType     map[string]int        `json:"impactedByType"`
	PendingEffectCount int                   `json:"pendingEffectCount"`
	Metrics            []ScenarioMetricValue `json:"metrics"`
}

// ScenarioObjectCell describes how a specific scenario changes one object.
type ScenarioObjectCell struct {
	Op            string         `json:"op"` // UNCHANGED | CREATE | MODIFY | DELETE
	ChangedFields []string       `json:"changedFields,omitempty"`
	Props         map[string]any `json:"props,omitempty"`
}

// ScenarioObjectDiffRow aligns baseline and every compared scenario for one touched object.
type ScenarioObjectDiffRow struct {
	ObjectType    string                        `json:"objectType"`
	PK            string                        `json:"pk"`
	TouchedFields []string                      `json:"touchedFields"`
	BaselineProps map[string]any                `json:"baselineProps,omitempty"`
	ByScenario    map[string]ScenarioObjectCell `json:"byScenario"`
}

// CompareScenariosResult is returned by POST /api/v1/ontologies/{ont}/scenarios/compare.
type CompareScenariosResult struct {
	Ontology        string                      `json:"ontology"`
	OntologyVersion int64                       `json:"ontologyVersion"`
	Metrics         []ScenarioCompareMetricSpec `json:"metrics"`
	Scenarios       []ScenarioCompareColumn     `json:"scenarios"`
	ObjectDiffs     []ScenarioObjectDiffRow     `json:"objectDiffs"`
}

// CompareScenarios evaluates multiple CoW Scenarios side-by-side against current production baseline.
func (e *Engine) CompareScenarios(ctx context.Context, actor Actor, req CompareScenariosRequest) (*CompareScenariosResult, error) {
	ctx = actorCtx(ctx, actor)
	if len(req.ScenarioIDs) == 0 {
		return nil, apperr.BadRequest("INVALID_SCENARIOS", "scenarioIds must include at least 1 scenario")
	}
	if len(req.ScenarioIDs) > 6 {
		return nil, apperr.BadRequest("TOO_MANY_SCENARIOS", "at most 6 scenarios may be compared simultaneously")
	}
	ont, err := e.resolveOntology(ctx, nil)
	if err != nil {
		return nil, err
	}

	// Deduplicate requested scenario IDs preserving caller order.
	seenID := map[string]bool{}
	ids := make([]string, 0, len(req.ScenarioIDs))
	for _, raw := range req.ScenarioIDs {
		sid := strings.TrimSpace(raw)
		if sid == "" || seenID[sid] {
			continue
		}
		seenID[sid] = true
		ids = append(ids, sid)
	}
	if len(ids) == 0 {
		return nil, apperr.BadRequest("INVALID_SCENARIOS", "scenarioIds must contain non-empty IDs")
	}

	details := make([]*ScenarioDetail, 0, len(ids))
	refSet := map[objstore.ObjectRef]bool{}
	overlayByScenario := make(map[string]map[objstore.ObjectRef]objstore.ScenarioObjectOverlay, len(ids))
	touchedFieldsByRef := map[objstore.ObjectRef]map[string]bool{}

	for _, sid := range ids {
		det, derr := e.GetScenarioDetail(ctx, ont.APIName, sid, actor)
		if derr != nil {
			return nil, derr
		}
		details = append(details, det)
		ovMap := make(map[objstore.ObjectRef]objstore.ScenarioObjectOverlay, len(det.Objects))
		for _, ov := range det.Objects {
			ref := objstore.ObjectRef{Type: ov.ObjectType, PK: ov.ObjectPK}
			refSet[ref] = true
			ovMap[ref] = ov
			if touchedFieldsByRef[ref] == nil {
				touchedFieldsByRef[ref] = map[string]bool{}
			}
			for k := range ov.PropsDelta {
				touchedFieldsByRef[ref][k] = true
			}
			if ov.Op == objstore.OpCreate {
				for k := range ov.FullProps {
					touchedFieldsByRef[ref][k] = true
				}
			}
		}
		overlayByScenario[sid] = ovMap
	}

	refs := make([]objstore.ObjectRef, 0, len(refSet))
	for r := range refSet {
		refs = append(refs, r)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Type != refs[j].Type {
			return refs[i].Type < refs[j].Type
		}
		return refs[i].PK < refs[j].PK
	})

	baselineMap := map[objstore.ObjectRef]*objstore.Object{}
	if len(refs) > 0 && e.Objects != nil {
		loaded, lerr := e.Objects.GetMany(ctx, ont, refs)
		if lerr != nil {
			return nil, lerr
		}
		baselineMap = loaded
	}

	// Build metric definitions (explicit or auto-inferred from touched numeric properties).
	metrics := req.Metrics
	if len(metrics) == 0 {
		metrics = inferCompareMetrics(ont, refs, touchedFieldsByRef)
	}
	for i := range metrics {
		if metrics[i].Op == "" {
			metrics[i].Op = "sum"
		}
		if metrics[i].ID == "" {
			metrics[i].ID = metrics[i].ObjectType + "." + metrics[i].Property + "." + metrics[i].Op
		}
		if metrics[i].Label == "" {
			metrics[i].Label = metrics[i].ObjectType + "." + metrics[i].Property
		}
	}

	// Compute scenario columns & KPI deltas over the touched cohort.
	cols := make([]ScenarioCompareColumn, 0, len(details))
	for _, det := range details {
		byType := map[string]int{}
		for _, ov := range det.Objects {
			byType[ov.ObjectType]++
		}
		ovMap := overlayByScenario[det.ScenarioID]
		metricVals := make([]ScenarioMetricValue, 0, len(metrics))
		for _, m := range metrics {
			baseVal := evalCohortMetric(m, refs, baselineMap, nil)
			scenVal := evalCohortMetric(m, refs, baselineMap, ovMap)
			delta := scenVal - baseVal
			mv := ScenarioMetricValue{
				MetricID:    m.ID,
				Label:       m.Label,
				ObjectType:  m.ObjectType,
				Property:    m.Property,
				Op:          m.Op,
				Baseline:    roundMetric(baseVal),
				ScenarioVal: roundMetric(scenVal),
				Delta:       roundMetric(delta),
			}
			if math.Abs(baseVal) > 1e-9 {
				pct := roundMetric((delta / math.Abs(baseVal)) * 100.0)
				mv.DeltaPercent = &pct
			}
			metricVals = append(metricVals, mv)
		}
		cols = append(cols, ScenarioCompareColumn{
			ScenarioID:         det.ScenarioID,
			Name:               det.Name,
			Status:             det.Status,
			BaseOntologyVer:    det.BaseOntologyVer,
			StepCount:          len(det.Steps),
			Summary:            det.Summary,
			ImpactedByType:     byType,
			PendingEffectCount: len(det.PendingEffects),
			Metrics:            metricVals,
		})
	}

	// Build object-by-object diff matrix.
	diffRows := make([]ScenarioObjectDiffRow, 0, len(refs))
	for _, ref := range refs {
		fset := touchedFieldsByRef[ref]
		fields := make([]string, 0, len(fset))
		for f := range fset {
			fields = append(fields, f)
		}
		sort.Strings(fields)

		baseObj := baselineMap[ref]
		baseProps := map[string]any{}
		if baseObj != nil {
			for _, f := range fields {
				if v, ok := baseObj.Props[f]; ok {
					baseProps[f] = v
				}
			}
		}

		byScen := make(map[string]ScenarioObjectCell, len(details))
		for _, det := range details {
			ov, exists := overlayByScenario[det.ScenarioID][ref]
			if !exists {
				byScen[det.ScenarioID] = ScenarioObjectCell{
					Op:    "UNCHANGED",
					Props: baseProps,
				}
				continue
			}
			cellProps := map[string]any{}
			if !ov.Deleted {
				for _, f := range fields {
					if v, ok := ov.FullProps[f]; ok {
						cellProps[f] = v
					} else if v, ok := ov.PropsDelta[f]; ok {
						cellProps[f] = v
					} else if baseObj != nil {
						if v, ok := baseObj.Props[f]; ok {
							cellProps[f] = v
						}
					}
				}
			}
			changed := make([]string, 0, len(ov.PropsDelta))
			for k := range ov.PropsDelta {
				changed = append(changed, k)
			}
			sort.Strings(changed)
			byScen[det.ScenarioID] = ScenarioObjectCell{
				Op:            string(ov.Op),
				ChangedFields: changed,
				Props:         cellProps,
			}
		}
		diffRows = append(diffRows, ScenarioObjectDiffRow{
			ObjectType:    ref.Type,
			PK:            ref.PK,
			TouchedFields: fields,
			BaselineProps: baseProps,
			ByScenario:    byScen,
		})
	}

	return &CompareScenariosResult{
		Ontology:        ont.APIName,
		OntologyVersion: ont.Version,
		Metrics:         metrics,
		Scenarios:       cols,
		ObjectDiffs:     diffRows,
	}, nil
}

func inferCompareMetrics(ont *spec.CompiledOntology, refs []objstore.ObjectRef, touched map[objstore.ObjectRef]map[string]bool) []ScenarioCompareMetricSpec {
	var out []ScenarioCompareMetricSpec
	seen := map[string]bool{}
	for _, ref := range refs {
		ot := ont.ObjectTypes[ref.Type]
		if ot == nil {
			continue
		}
		// Prefer touched numeric properties first.
		cand := make([]string, 0, len(touched[ref]))
		for f := range touched[ref] {
			cand = append(cand, f)
		}
		sort.Strings(cand)
		for _, pn := range cand {
			prop := ot.Properties[pn]
			if prop == nil || !isNumericBase(prop.Type.Base) {
				continue
			}
			key := ref.Type + "." + pn
			if seen[key] {
				continue
			}
			seen[key] = true
			op := "sum"
			if strings.Contains(strings.ToLower(pn), "score") || strings.Contains(strings.ToLower(pn), "rate") {
				op = "avg"
			}
			label := prop.DisplayName
			if label == "" {
				label = pn
			}
			out = append(out, ScenarioCompareMetricSpec{
				ID:         key + "." + op,
				Label:      ot.APIName + " · " + label,
				ObjectType: ref.Type,
				Property:   pn,
				Op:         op,
			})
			if len(out) >= 4 {
				return out
			}
		}
	}
	return out
}

func isNumericBase(b spec.BaseType) bool {
	return b == spec.TInteger || b == spec.TLong || b == spec.TDouble || b == spec.TDecimal
}

func evalCohortMetric(m ScenarioCompareMetricSpec, refs []objstore.ObjectRef, baseline map[objstore.ObjectRef]*objstore.Object, overlay map[objstore.ObjectRef]objstore.ScenarioObjectOverlay) float64 {
	var vals []float64
	for _, ref := range refs {
		if ref.Type != m.ObjectType {
			continue
		}
		var props map[string]any
		if overlay != nil {
			if ov, ok := overlay[ref]; ok {
				if ov.Deleted {
					continue
				}
				props = ov.FullProps
				if len(props) == 0 {
					props = ov.PropsDelta
				}
			}
		}
		if props == nil {
			if base := baseline[ref]; base != nil {
				props = base.Props
			}
		}
		if props == nil {
			continue
		}
		if m.Op == "count" {
			vals = append(vals, 1)
			continue
		}
		if f, ok := toFloat64(props[m.Property]); ok {
			vals = append(vals, f)
		}
	}
	if len(vals) == 0 {
		return 0
	}
	switch strings.ToLower(m.Op) {
	case "count":
		return float64(len(vals))
	case "avg":
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		return sum / float64(len(vals))
	case "min":
		mn := vals[0]
		for _, v := range vals[1:] {
			if v < mn {
				mn = v
			}
		}
		return mn
	case "max":
		mx := vals[0]
		for _, v := range vals[1:] {
			if v > mx {
				mx = v
			}
		}
		return mx
	default: // sum
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		return sum
	}
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func roundMetric(v float64) float64 {
	return math.Round(v*100) / 100
}

// --- HTTP Handler ---

func (h *Handler) compareScenarios(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req CompareScenariosRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Engine.CompareScenarios(r.Context(), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
