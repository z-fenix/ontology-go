package agent

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const maxScenarioProposalKPIs = 4

func (rt *Runtime) setSessionKPIMetrics(sessionID string, metrics []ScenarioKPIMetricSpec) {
	if len(metrics) == 0 {
		return
	}
	capped := make([]ScenarioKPIMetricSpec, 0, min(len(metrics), maxScenarioProposalKPIs))
	for _, m := range metrics {
		if len(capped) >= maxScenarioProposalKPIs {
			break
		}
		if strings.TrimSpace(m.ObjectType) == "" {
			continue
		}
		if strings.TrimSpace(m.Op) == "" {
			m.Op = "count"
		}
		if strings.TrimSpace(m.ID) == "" {
			m.ID = fmt.Sprintf("kpi_%d", len(capped)+1)
		}
		capped = append(capped, m)
	}
	if len(capped) == 0 {
		return
	}
	rt.mu.Lock()
	if rt.workshopMetrics == nil {
		rt.workshopMetrics = map[string][]ScenarioKPIMetricSpec{}
	}
	rt.workshopMetrics[sessionID] = capped
	rt.mu.Unlock()
}

func (rt *Runtime) getSessionKPIMetrics(sessionID string) []ScenarioKPIMetricSpec {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.workshopMetrics == nil {
		return nil
	}
	src := rt.workshopMetrics[sessionID]
	if len(src) == 0 {
		return nil
	}
	cp := make([]ScenarioKPIMetricSpec, len(src))
	copy(cp, src)
	return cp
}

// SetSessionWorkshopContext updates a Workshop-embedded session's active CoW Scenario ID and/or
// bound KPI metric definitions before executing the next agent turn.
func (rt *Runtime) SetSessionWorkshopContext(ctx context.Context, caller Caller, sessionID, activeScenarioID string, kpiMetrics []ScenarioKPIMetricSpec) error {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	sess, err := rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := rt.ownSession(caller, sess); err != nil {
		return err
	}
	if len(kpiMetrics) > 0 {
		rt.setSessionKPIMetrics(sessionID, kpiMetrics)
	}
	if strings.TrimSpace(activeScenarioID) != "" && sess.ActiveScenarioID != strings.TrimSpace(activeScenarioID) {
		sess.ActiveScenarioID = strings.TrimSpace(activeScenarioID)
		return rt.Store.UpdateSession(ctx, sess)
	}
	return nil
}

// ensureOpenScenario reuses sess.ActiveScenarioID when it points to an OPEN Scenario, or creates
// a new session-bound CoW Scenario sandbox so Workshop agent writes never mutate production main. It also returns the
// actions that were rejected in the sandbox before, all of which have been removed from it.
func (rt *Runtime) ensureOpenScenario(ctx context.Context, backend *mcp.Backend, hdrs http.Header, sess *Session, actionName string) (string, []string) {
	scenarioID := strings.TrimSpace(sess.ActiveScenarioID)
	if scenarioID != "" {
		if det, err := backend.GetScenario(ctx, hdrs, scenarioID); err == nil && det != nil {
			if st, _ := det["status"].(string); strings.EqualFold(st, "OPEN") || st == "" {
				rejected, derr := rt.dropRejectedSteps(ctx, backend, hdrs, sess.Ontology, scenarioID)
				if derr == nil {
					return scenarioID, rejected
				}
				slog.WarnContext(ctx, "the agent goes on in a new sandbox", "scenarioId", scenarioID, "err", derr)
			}
		}
		// Previously bound scenario is no longer OPEN (e.g. COMMITTED/DISCARDED) or still holds a rejected change; open a fresh one.
		scenarioID = ""
	}
	sc, serr := backend.CreateScenario(ctx, hdrs, map[string]any{
		"name":        fmt.Sprintf("Workshop Proposal (%s)", actionName),
		"description": fmt.Sprintf("Auto-staged Scenario-First sandbox for Workshop agent session %s (%s)", sess.SessionID, actionName),
	})
	if serr != nil {
		return "", nil
	}
	if sid, _ := sc["scenarioId"].(string); sid != "" {
		sess.ActiveScenarioID = sid
		_ = rt.Store.UpdateSession(ctx, sess)
		return sid, nil
	}
	return "", nil
}

// buildScenarioProposal constructs the structured ScenarioProposal card payload including editSummary
// and up to 4 KPI deltas evaluated via action-service POST /scenarios/compare.
func (rt *Runtime) buildScenarioProposal(
	ctx context.Context,
	ont *spec.CompiledOntology,
	backend *mcp.Backend,
	hdrs http.Header,
	sess *Session,
	scenarioID string,
	diffDetail map[string]any,
	approvalID string,
) *ScenarioProposal {
	name, _ := diffDetail["name"].(string)
	if name == "" {
		name = scenarioID
	}
	status, _ := diffDetail["status"].(string)
	if status == "" {
		status = "OPEN"
	}
	editSummary := extractEditSummaryCounts(diffDetail)
	stepCount := 0
	if steps, ok := diffDetail["steps"].([]any); ok {
		stepCount = len(steps)
	} else if actions, ok := diffDetail["actions"].([]any); ok {
		stepCount = len(actions)
	}
	if stepCount == 0 {
		stepCount = 1
	}

	prop := &ScenarioProposal{
		ScenarioID:   scenarioID,
		ScenarioName: name,
		Status:       status,
		StepCount:    stepCount,
		EditSummary:  editSummary,
		ApprovalID:   approvalID,
	}

	metrics := rt.getSessionKPIMetrics(sess.SessionID)
	if len(metrics) == 0 {
		metrics = defaultProposalKPIMetrics(ont, diffDetail)
	}
	if len(metrics) > maxScenarioProposalKPIs {
		metrics = metrics[:maxScenarioProposalKPIs]
	}

	cmpBody := map[string]any{"scenarioIds": []string{scenarioID}}
	if len(metrics) > 0 {
		rawMetrics := make([]map[string]any, 0, len(metrics))
		for _, m := range metrics {
			rawMetrics = append(rawMetrics, map[string]any{
				"id":         m.ID,
				"label":      m.Label,
				"objectType": m.ObjectType,
				"property":   m.Property,
				"op":         m.Op,
			})
		}
		cmpBody["metrics"] = rawMetrics
	}
	if cmpOut, err := backend.CompareScenarios(ctx, hdrs, cmpBody); err == nil && cmpOut != nil {
		prop.KPIDeltas = parseScenarioCompareDeltas(cmpOut, scenarioID)
	}
	return prop
}

func extractEditSummaryCounts(detail map[string]any) map[string]int {
	counts := map[string]int{"created": 0, "modified": 0, "deleted": 0, "links": 0}
	summary, _ := detail["summary"].(map[string]any)
	if summary == nil {
		summary, _ = detail["edits"].(map[string]any)
	}
	if summary == nil {
		return counts
	}
	for _, k := range []string{"created", "modified", "deleted", "links"} {
		switch v := summary[k].(type) {
		case []any:
			counts[k] = len(v)
		case float64:
			counts[k] = int(v)
		case int:
			counts[k] = v
		}
	}
	return counts
}

func defaultProposalKPIMetrics(ont *spec.CompiledOntology, detail map[string]any) []ScenarioKPIMetricSpec {
	if ont == nil {
		return nil
	}
	touched := map[string]bool{}
	summary, _ := detail["summary"].(map[string]any)
	if summary == nil {
		summary, _ = detail["edits"].(map[string]any)
	}
	for _, k := range []string{"created", "modified", "deleted"} {
		if arr, ok := summary[k].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					if typ, _ := m["type"].(string); typ != "" {
						touched[typ] = true
					}
					if typ, _ := m["objectType"].(string); typ != "" {
						touched[typ] = true
					}
				}
			}
		}
	}
	typeNames := make([]string, 0, len(touched))
	for t := range touched {
		typeNames = append(typeNames, t)
	}
	sort.Strings(typeNames)

	var out []ScenarioKPIMetricSpec
	for _, tn := range typeNames {
		ot := ont.ObjectTypes[tn]
		if ot == nil {
			continue
		}
		if len(out) < maxScenarioProposalKPIs {
			out = append(out, ScenarioKPIMetricSpec{
				ID:         "count_" + tn,
				Label:      tn + " Count",
				ObjectType: tn,
				Property:   ot.PrimaryKey,
				Op:         "count",
			})
		}
		for _, pn := range ot.PropertyOrder {
			if len(out) >= maxScenarioProposalKPIs {
				break
			}
			p := ot.Properties[pn]
			if p == nil || p.IsDerived() || p.Cipher != nil {
				continue
			}
			if p.Type.Base == spec.TInteger || p.Type.Base == spec.TLong || p.Type.Base == spec.TDouble || p.Type.Base == spec.TDecimal {
				label := p.DisplayName
				if label == "" {
					label = pn
				}
				out = append(out, ScenarioKPIMetricSpec{
					ID:         "sum_" + tn + "_" + pn,
					Label:      label,
					ObjectType: tn,
					Property:   pn,
					Op:         "sum",
				})
			}
		}
	}
	return out
}

func parseScenarioCompareDeltas(cmpOut map[string]any, scenarioID string) []ScenarioProposalMetricDelta {
	scenarios, _ := cmpOut["scenarios"].([]any)
	for _, raw := range scenarios {
		col, _ := raw.(map[string]any)
		if col == nil {
			continue
		}
		sid, _ := col["scenarioId"].(string)
		if sid != scenarioID && len(scenarios) > 1 {
			continue
		}
		rawMetrics, _ := col["metrics"].([]any)
		out := make([]ScenarioProposalMetricDelta, 0, min(len(rawMetrics), maxScenarioProposalKPIs))
		for _, rm := range rawMetrics {
			if len(out) >= maxScenarioProposalKPIs {
				break
			}
			m, _ := rm.(map[string]any)
			if m == nil {
				continue
			}
			d := ScenarioProposalMetricDelta{
				MetricID:   asStringVal(m["metricId"]),
				Label:      asStringVal(m["label"]),
				ObjectType: asStringVal(m["objectType"]),
				Property:   asStringVal(m["property"]),
				Op:         asStringVal(m["op"]),
			}
			d.Baseline, _ = toFloatVal(m["baseline"])
			d.ScenarioValue, _ = toFloatVal(m["scenarioValue"])
			d.Delta, _ = toFloatVal(m["delta"])
			if dp, ok := toFloatVal(m["deltaPercent"]); ok {
				v := dp
				d.DeltaPercent = &v
			}
			out = append(out, d)
		}
		return out
	}
	return nil
}

func asStringVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// hydrateMessageProposals copies any embedded ContentBlock.ScenarioProposal and ContentBlock.CitationVerification
// onto Message for convenient API consumption without altering the underlying JSONB schema.
func hydrateMessageProposals(msgs []Message) {
	for i := range msgs {
		for _, blk := range msgs[i].Content {
			if msgs[i].ScenarioProposal == nil && blk.ScenarioProposal != nil {
				msgs[i].ScenarioProposal = blk.ScenarioProposal
			}
			if msgs[i].CitationVerification == nil && blk.CitationVerification != nil {
				msgs[i].CitationVerification = blk.CitationVerification
			}
		}
	}
}

func latestCitationVerification(msgs []Message) *CitationVerification {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].CitationVerification != nil {
			return msgs[i].CitationVerification
		}
		for j := len(msgs[i].Content) - 1; j >= 0; j-- {
			if msgs[i].Content[j].CitationVerification != nil {
				return msgs[i].Content[j].CitationVerification
			}
		}
	}
	return nil
}

func latestScenarioProposal(msgs []Message) *ScenarioProposal {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ScenarioProposal != nil {
			return msgs[i].ScenarioProposal
		}
		for j := len(msgs[i].Content) - 1; j >= 0; j-- {
			if msgs[i].Content[j].ScenarioProposal != nil {
				return msgs[i].Content[j].ScenarioProposal
			}
		}
	}
	return nil
}
