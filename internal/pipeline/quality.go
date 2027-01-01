package pipeline

import (
	"context"
	"crypto/sha256"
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
	return newExpectations(dag, runID, refCheck, nil).outcome(ctx, rows)
}

// expectations evaluates the quality rules of a pipeline over any number of row batches. Counters and
// UNIQUE values carry over, so the result does not depend on where a batch ends.
type expectations struct {
	def      *PipelineDefinition
	runID    string
	targetOT string
	pkField  string
	refCheck RefExistenceChecker
	output   *output // when set, rows without a primary key are quarantined
	outputID string
	nodes    []*expectationNode
	report   QualityReport
	now      time.Time
}

type expectationNode struct {
	metric NodeMetric
	rules  []*ruleState
}

// ruleState is one rule with everything it needs between rows.
type ruleState struct {
	rule     QualityRule
	severity QualitySeverity
	result   RuleResult
	re       *regexp.Regexp
	allowed  map[string]bool
	seen     map[valueDigest]struct{} // UNIQUE: a digest per value keeps long values out of memory
}

type valueDigest [16]byte

func digestOf(s string) valueDigest {
	sum := sha256.Sum256([]byte(s))
	return valueDigest(sum[:16])
}

func newExpectations(dag *CompiledDAG, runID string, refCheck RefExistenceChecker, out *output) *expectations {
	return newExpectationsForOutput(dag, "", runID, refCheck, out)
}

func ancestorNodeSet(dag *CompiledDAG, targetID string) map[string]bool {
	anc := map[string]bool{}
	if dag == nil || targetID == "" {
		return anc
	}
	stack := []string{targetID}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, up := range dag.Inputs[cur] {
			if !anc[up] {
				anc[up] = true
				stack = append(stack, up)
			}
		}
	}
	return anc
}

func newExpectationsForOutput(dag *CompiledDAG, outputNodeID, runID string, refCheck RefExistenceChecker, out *output) *expectations {
	x := &expectations{
		def: dag.Def, runID: runID, targetOT: dag.Def.TargetObjectType, refCheck: refCheck, output: out,
		report: QualityReport{Rules: []RuleResult{}}, now: time.Now().UTC(),
	}
	outNode := dag.OutputNode
	var anc map[string]bool
	if outputNodeID != "" {
		if n := dag.ByID[outputNodeID]; n != nil {
			outNode = n
			anc = ancestorNodeSet(dag, outputNodeID)
		}
	}
	if outNode != nil {
		if outNode.Config.TargetObjectType != "" {
			x.targetOT = outNode.Config.TargetObjectType
		}
		x.pkField, x.outputID = outNode.Config.PKField, outNode.ID
	}
	for _, n := range dag.ExpectationNodes {
		if anc != nil && !anc[n.ID] {
			continue
		}
		node := &expectationNode{metric: NodeMetric{NodeID: n.ID, Kind: NodeExpectations, Label: n.Label, Status: "OK"}}
		for _, r := range n.Config.Rules {
			sev := normalizeSeverity(r.Severity)
			rs := &ruleState{rule: r, severity: sev, result: RuleResult{
				NodeID: n.ID, RuleName: r.Name, Kind: r.Kind, Field: r.Field, Severity: sev, SampleReasons: []string{},
			}}
			switch r.Kind {
			case RuleUnique:
				rs.seen = map[valueDigest]struct{}{}
			case RuleRegex:
				if r.Pattern != "" {
					rs.re, _ = regexp.Compile(r.Pattern)
				}
			case RuleEnum:
				rs.allowed = make(map[string]bool, len(r.AllowedValues))
				for _, av := range r.AllowedValues {
					rs.allowed[av] = true
				}
			}
			node.rules = append(node.rules, rs)
		}
		x.nodes = append(x.nodes, node)
	}
	return x
}

// outcome evaluates rows as the only batch.
func (x *expectations) outcome(ctx context.Context, rows []map[string]any) (*QualityOutcome, error) {
	valid, quarantined, err := x.evaluate(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := &QualityOutcome{QuarantineRows: quarantined, NodeMetrics: x.nodeMetrics(), Report: x.finalReport()}
	out.ValidRows = make([]map[string]any, 0, len(valid))
	for _, i := range valid {
		out.ValidRows = append(out.ValidRows, rows[i])
	}
	return out, nil
}

func (x *expectations) finalReport() QualityReport {
	r := x.report
	for _, n := range x.nodes {
		for _, rs := range n.rules {
			r.Rules = append(r.Rules, rs.result)
		}
	}
	return r
}

func (x *expectations) nodeMetrics() map[string]NodeMetric {
	out := make(map[string]NodeMetric, len(x.nodes))
	for _, n := range x.nodes {
		m := n.metric
		switch {
		case m.FailedRows > 0:
			m.Status = "BLOCKED"
		case m.Quarantined > 0:
			m.Status = "QUARANTINE"
		case m.WarningRows > 0:
			m.Status = "WARN"
		}
		out[m.NodeID] = m
	}
	return out
}

// evaluate checks the next batch. It returns the positions of the rows that may be written and the rejected rows.
func (x *expectations) evaluate(ctx context.Context, rows []map[string]any) ([]int, []QuarantineRow, error) {
	x.report.TotalInputRows += len(rows)
	current := make([]int, len(rows))
	for i := range rows {
		current[i] = i
	}
	var quarantined []QuarantineRow
	for _, node := range x.nodes {
		start := time.Now()
		refExists, err := x.existingRefs(ctx, node, rows, current)
		if err != nil {
			return nil, nil, err
		}
		valid := make([]int, 0, len(current))
		for _, i := range current {
			row := rows[i]
			var warned bool
			var worst QualitySeverity // FAIL wins over QUARANTINE
			var ruleName string
			var reasons []string
			for _, rs := range node.rules {
				rs.result.EvaluatedRows++
				ok, reason := rs.check(row[rs.rule.Field], refExists[rs.rule.RefObjectType])
				if ok {
					rs.result.PassedRows++
					continue
				}
				rs.result.FailedRows++
				if rs.rule.Message != "" {
					reason = rs.rule.Message + " (" + reason + ")"
				}
				if len(rs.result.SampleReasons) < 5 {
					rs.result.SampleReasons = append(rs.result.SampleReasons, reason)
				}
				reasons = append(reasons, fmt.Sprintf("[%s] %s", rs.rule.Name, reason))
				switch {
				case rs.severity == SeverityWarn:
					warned = true
				case rs.severity == SeverityFail || worst != SeverityFail:
					worst, ruleName = rs.severity, rs.rule.Name
				}
			}
			switch worst {
			case SeverityFail:
				node.metric.FailedRows++
				x.report.BlockingErrors++
				x.report.Blocked = true
			case SeverityQuarantine:
				node.metric.Quarantined++
				x.report.QuarantinedRows++
			default:
				if warned {
					node.metric.WarningRows++
					x.report.WarningRows++
				}
				valid = append(valid, i)
				continue
			}
			quarantined = append(quarantined, x.reject(row, node.metric.NodeID, ruleName, worst, strings.Join(reasons, "; ")))
		}
		node.metric.InputRows += len(current)
		node.metric.OutputRows += len(valid)
		node.metric.DurationMs += int(time.Since(start).Milliseconds())
		current = valid
	}
	if x.output != nil {
		valid := make([]int, 0, len(current))
		for _, i := range current {
			if x.output.pk(rows[i]) != "" {
				valid = append(valid, i)
				continue
			}
			x.report.QuarantinedRows++
			quarantined = append(quarantined, x.reject(rows[i], x.outputID, "primary_key", SeverityQuarantine,
				fmt.Sprintf("field %q has no value for the primary key of %s", x.output.pkField, x.targetOT)))
		}
		current = valid
	}
	x.report.ValidRows += len(current)
	return current, quarantined, nil
}

func (x *expectations) reject(row map[string]any, nodeID, rule string, sev QualitySeverity, reason string) QuarantineRow {
	return QuarantineRow{
		ID:               "qrow_" + uuid.NewString()[:16],
		OrgID:            x.def.OrgID,
		PipelineID:       x.def.ID,
		RunID:            x.runID,
		Ontology:         x.def.Ontology,
		PipelineName:     x.def.APIName,
		TargetObjectType: x.targetOT,
		NodeID:           nodeID,
		RuleName:         rule,
		Severity:         sev,
		RowPK:            extractRowPK(row, x.pkField),
		RowPayload:       cloneRow(row),
		FailureReason:    reason,
		Status:           "QUARANTINED",
		CreatedAt:        x.now,
	}
}

// existingRefs looks up the keys that the REF_INTEGRITY rules of node refer to, once per object type.
func (x *expectations) existingRefs(ctx context.Context, node *expectationNode, rows []map[string]any, current []int) (map[string]map[string]bool, error) {
	if x.refCheck == nil {
		return nil, nil
	}
	wanted := map[string]map[string]bool{}
	for _, rs := range node.rules {
		typ := rs.rule.RefObjectType
		if rs.rule.Kind != RuleRefIntegrity || typ == "" {
			continue
		}
		if wanted[typ] == nil {
			wanted[typ] = map[string]bool{}
		}
		for _, i := range current {
			if s := nonEmptyStr(rows[i][rs.rule.Field]); s != "" {
				wanted[typ][s] = true
			}
		}
	}
	out := make(map[string]map[string]bool, len(wanted))
	for typ, set := range wanted {
		if len(set) == 0 {
			continue
		}
		pks := make([]string, 0, len(set))
		for pk := range set {
			pks = append(pks, pk)
		}
		found, err := x.refCheck(ctx, typ, pks)
		if err != nil {
			return nil, fmt.Errorf("REF_INTEGRITY lookup %s: %w", typ, err)
		}
		out[typ] = found
	}
	return out, nil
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

func (rs *ruleState) check(val any, refMap map[string]bool) (bool, string) {
	r := rs.rule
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
		key := digestOf(strVal)
		if _, dup := rs.seen[key]; dup {
			return false, fmt.Sprintf("duplicate value %q for field %q", strVal, r.Field)
		}
		rs.seen[key] = struct{}{}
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
		if rs.re == nil {
			return true, ""
		}
		if !rs.re.MatchString(strVal) {
			return false, fmt.Sprintf("field %q value %q does not match /%s/", r.Field, strVal, r.Pattern)
		}
		return true, ""

	case RuleEnum:
		if len(rs.allowed) == 0 {
			return true, ""
		}
		if !rs.allowed[strVal] {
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
	case float64: // fmt would write 1234567 as 1.234567e+06, which is no usable key
		return strconv.FormatFloat(x, 'f', -1, 64)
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
