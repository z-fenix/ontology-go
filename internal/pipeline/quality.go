package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RefExistenceChecker verifies whether primary keys exist in a target ObjectType for REF_INTEGRITY rules.
type RefExistenceChecker func(ctx context.Context, objectType string, pks []string) (map[string]bool, error)

// QualityOutcome holds the partitioned rows, quarantine items, and aggregated report from Expectations evaluation.
type QualityOutcome struct {
	ValidRows      []map[string]any
	QuarantineRows []QuarantineRow
	Report         QualityReport
	NodeMetrics    map[string]NodeMetric
}

// EvaluateExpectations runs all EXPECTATIONS nodes across rows in topological order, enforcing
// WARN (pass + record warning), QUARANTINE (isolate dirty row), and FAIL (block entire batch).
func EvaluateExpectations(
	ctx context.Context,
	dag *CompiledDAG,
	rows []map[string]any,
	runID string,
	refCheck RefExistenceChecker,
) (*QualityOutcome, error) {
	def := dag.Def
	targetOT := def.TargetObjectType
	pkField := ""
	if dag.OutputNode != nil {
		if dag.OutputNode.Config.TargetObjectType != "" {
			targetOT = dag.OutputNode.Config.TargetObjectType
		}
		pkField = dag.OutputNode.Config.PKField
	}

	report := QualityReport{
		TotalInputRows: len(rows),
		Rules:          []RuleResult{},
	}
	nodeMetrics := make(map[string]NodeMetric, len(dag.ExpectationNodes))
	current := rows
	var quarantined []QuarantineRow
	now := time.Now().UTC()

	for _, node := range dag.ExpectationNodes {
		start := time.Now()
		inCount := len(current)
		if len(node.Config.Rules) == 0 {
			nodeMetrics[node.ID] = NodeMetric{
				NodeID: node.ID, Kind: NodeExpectations, Label: node.Label,
				InputRows: inCount, OutputRows: inCount, Status: "OK",
			}
			continue
		}

		// Pre-fetch referenced PKs for any REF_INTEGRITY rules in one batched call per target ObjectType.
		refExists := map[string]map[string]bool{}
		for _, r := range node.Config.Rules {
			if r.Kind != RuleRefIntegrity || r.RefObjectType == "" || refCheck == nil {
				continue
			}
			pkSet := map[string]bool{}
			var pks []string
			for _, row := range current {
				if s := nonEmptyStr(row[r.Field]); s != "" && !pkSet[s] {
					pkSet[s] = true
					pks = append(pks, s)
				}
			}
			if len(pks) > 0 {
				m, err := refCheck(ctx, r.RefObjectType, pks)
				if err != nil {
					return nil, fmt.Errorf("REF_INTEGRITY lookup %s: %w", r.RefObjectType, err)
				}
				refExists[r.RefObjectType] = m
			}
		}

		// Track per-rule stats and per-row failures.
		ruleStats := make([]RuleResult, len(node.Config.Rules))
		uniqueSeen := make([]map[string]bool, len(node.Config.Rules))
		compiledRe := make([]*regexp.Regexp, len(node.Config.Rules))
		allowedSets := make([]map[string]bool, len(node.Config.Rules))
		for ri, r := range node.Config.Rules {
			sev := normalizeSeverity(r.Severity)
			ruleStats[ri] = RuleResult{
				NodeID:        node.ID,
				RuleName:      r.Name,
				Kind:          r.Kind,
				Field:         r.Field,
				Severity:      sev,
				EvaluatedRows: len(current),
				SampleReasons: []string{},
			}
			if r.Kind == RuleUnique {
				uniqueSeen[ri] = map[string]bool{}
			}
			if r.Kind == RuleRegex && r.Pattern != "" {
				compiledRe[ri], _ = regexp.Compile(r.Pattern)
			}
			if r.Kind == RuleEnum {
				m := make(map[string]bool, len(r.AllowedValues))
				for _, av := range r.AllowedValues {
					m[av] = true
				}
				allowedSets[ri] = m
			}
		}

		nextValid := make([]map[string]any, 0, len(current))
		nodeWarn := 0
		nodeQuar := 0
		nodeFail := 0

		for _, row := range current {
			rowWarned := false
			rowQuarantined := false
			rowBlocked := false
			var primaryRule string
			var primarySev QualitySeverity
			var reasons []string

			for ri, r := range node.Config.Rules {
				sev := normalizeSeverity(r.Severity)
				ok, reason := checkRule(r, row[r.Field], uniqueSeen[ri], compiledRe[ri], allowedSets[ri], refExists[r.RefObjectType])
				if ok {
					ruleStats[ri].PassedRows++
					continue
				}
				ruleStats[ri].FailedRows++
				if r.Message != "" {
					reason = r.Message + " (" + reason + ")"
				}
				if len(ruleStats[ri].SampleReasons) < 5 {
					ruleStats[ri].SampleReasons = append(ruleStats[ri].SampleReasons, reason)
				}
				reasons = append(reasons, fmt.Sprintf("[%s] %s", r.Name, reason))

				switch sev {
				case SeverityFail:
					rowBlocked = true
					primaryRule = r.Name
					primarySev = SeverityFail
				case SeverityQuarantine:
					rowQuarantined = true
					if !rowBlocked {
						primaryRule = r.Name
						primarySev = SeverityQuarantine
					}
				default:
					rowWarned = true
				}
			}

			if rowBlocked {
				nodeFail++
				report.BlockingErrors++
				report.Blocked = true
				quarantined = append(quarantined, QuarantineRow{
					ID:               "qrow_" + uuid.NewString()[:16],
					OrgID:            def.OrgID,
					PipelineID:       def.ID,
					RunID:            runID,
					Ontology:         def.Ontology,
					PipelineName:     def.APIName,
					TargetObjectType: targetOT,
					NodeID:           node.ID,
					RuleName:         primaryRule,
					Severity:         primarySev,
					RowPK:            extractRowPK(row, pkField),
					RowPayload:       cloneRow(row),
					FailureReason:    strings.Join(reasons, "; "),
					Status:           "QUARANTINED",
					CreatedAt:        now,
				})
				continue
			}
			if rowQuarantined {
				nodeQuar++
				report.QuarantinedRows++
				quarantined = append(quarantined, QuarantineRow{
					ID:               "qrow_" + uuid.NewString()[:16],
					OrgID:            def.OrgID,
					PipelineID:       def.ID,
					RunID:            runID,
					Ontology:         def.Ontology,
					PipelineName:     def.APIName,
					TargetObjectType: targetOT,
					NodeID:           node.ID,
					RuleName:         primaryRule,
					Severity:         primarySev,
					RowPK:            extractRowPK(row, pkField),
					RowPayload:       cloneRow(row),
					FailureReason:    strings.Join(reasons, "; "),
					Status:           "QUARANTINED",
					CreatedAt:        now,
				})
				continue
			}
			if rowWarned {
				nodeWarn++
				report.WarningRows++
			}
			nextValid = append(nextValid, row)
		}

		report.Rules = append(report.Rules, ruleStats...)
		status := "OK"
		if nodeFail > 0 {
			status = "BLOCKED"
		} else if nodeQuar > 0 {
			status = "QUARANTINE"
		} else if nodeWarn > 0 {
			status = "WARN"
		}
		nodeMetrics[node.ID] = NodeMetric{
			NodeID:      node.ID,
			Kind:        NodeExpectations,
			Label:       node.Label,
			InputRows:   inCount,
			OutputRows:  len(nextValid),
			WarningRows: nodeWarn,
			Quarantined: nodeQuar,
			FailedRows:  nodeFail,
			DurationMs:  int(time.Since(start).Milliseconds()),
			Status:      status,
		}
		current = nextValid
	}

	report.ValidRows = len(current)
	return &QualityOutcome{
		ValidRows:      current,
		QuarantineRows: quarantined,
		Report:         report,
		NodeMetrics:    nodeMetrics,
	}, nil
}

func normalizeSeverity(s QualitySeverity) QualitySeverity {
	switch QualitySeverity(strings.ToUpper(strings.TrimSpace(string(s)))) {
	case SeverityWarn:
		return SeverityWarn
	case SeverityFail:
		return SeverityFail
	default:
		return SeverityQuarantine
	}
}

func checkRule(
	r QualityRule,
	val any,
	seen map[string]bool,
	re *regexp.Regexp,
	allowed map[string]bool,
	refMap map[string]bool,
) (bool, string) {
	strVal := nonEmptyStr(val)
	switch r.Kind {
	case RuleNotNull:
		if strVal == "" {
			return false, fmt.Sprintf("field %q is null or empty", r.Field)
		}
		return true, ""

	case RuleUnique:
		if strVal == "" {
			return true, ""
		}
		if seen[strVal] {
			return false, fmt.Sprintf("duplicate value %q for field %q", strVal, r.Field)
		}
		seen[strVal] = true
		return true, ""

	case RuleRange:
		if strVal == "" {
			return false, fmt.Sprintf("field %q is empty (cannot check range)", r.Field)
		}
		f, ok := toFloat(val)
		if !ok {
			return false, fmt.Sprintf("field %q value %q is not numeric", r.Field, strVal)
		}
		if r.Min != nil && f < *r.Min {
			return false, fmt.Sprintf("field %q value %.4g < min %.4g", r.Field, f, *r.Min)
		}
		if r.Max != nil && f > *r.Max {
			return false, fmt.Sprintf("field %q value %.4g > max %.4g", r.Field, f, *r.Max)
		}
		return true, ""

	case RuleRegex:
		if re == nil {
			return true, ""
		}
		if !re.MatchString(strVal) {
			return false, fmt.Sprintf("field %q value %q does not match /%s/", r.Field, strVal, r.Pattern)
		}
		return true, ""

	case RuleEnum:
		if len(allowed) == 0 {
			return true, ""
		}
		if !allowed[strVal] {
			return false, fmt.Sprintf("field %q value %q not in allowed %v", r.Field, strVal, r.AllowedValues)
		}
		return true, ""

	case RuleRefIntegrity:
		if strVal == "" {
			return false, fmt.Sprintf("field %q foreign key reference is empty", r.Field)
		}
		if refMap == nil || !refMap[strVal] {
			return false, fmt.Sprintf("field %q references missing %s/%s", r.Field, r.RefObjectType, strVal)
		}
		return true, ""
	}
	return true, ""
}

func nonEmptyStr(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return strings.TrimSpace(x.String())
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func toFloat(v any) (float64, bool) {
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
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
		return f, err == nil
	}
}

func extractRowPK(row map[string]any, pkField string) string {
	if pkField != "" {
		if s := nonEmptyStr(row[pkField]); s != "" {
			return s
		}
	}
	for _, cand := range []string{"pk", "__pk", "id", "workOrderId", "tailNumber", "supplierId", "shipmentId"} {
		if s := nonEmptyStr(row[cand]); s != "" {
			return s
		}
	}
	return ""
}

func cloneRow(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
