package engine

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// EvaluateExpectations evaluates local Data Quality rules (NOT_NULL, UNIQUE, RANGE, REGEX, ENUM)
// on a batch of rows inside pipeline-runner. REF_INTEGRITY rules are evaluated on the OMS callback
// against live PostgreSQL object tables.
func EvaluateExpectations(
	req JobRequest,
	expNodes []*PipelineNode,
	rows []map[string]any,
) (valid []map[string]any, quarantined []QuarantineRow, report QualityReport, nodeMetrics map[string]NodeMetric) {
	nodeMetrics = map[string]NodeMetric{}
	report = QualityReport{
		TotalInputRows: len(rows),
		Rules:          []RuleResult{},
	}
	if len(expNodes) == 0 {
		report.ValidRows = len(rows)
		return rows, nil, report, nodeMetrics
	}

	active := make([]bool, len(rows))
	warned := make([]bool, len(rows))
	for i := range active {
		active[i] = true
	}

	now := time.Now().UTC()
	for _, n := range expNodes {
		start := time.Now()
		inCount := 0
		for _, ok := range active {
			if ok {
				inCount++
			}
		}
		nodeWarn, nodeQuar, nodeFail := 0, 0, 0
		for _, rule := range n.Config.Rules {
			if strings.ToUpper(strings.TrimSpace(rule.Kind)) == "REF_INTEGRITY" {
				// Deferred to OMS MaterializeBatch / Preview overlay where objstore lives.
				continue
			}
			sev := strings.ToUpper(strings.TrimSpace(rule.Severity))
			if sev == "" {
				sev = "QUARANTINE"
			}
			rr := RuleResult{
				NodeID:   n.ID,
				RuleName: rule.Name,
				Kind:     rule.Kind,
				Field:    rule.Field,
				Severity: sev,
			}
			var reCompiled *regexp.Regexp
			if rule.Kind == "REGEX" && rule.Pattern != "" {
				reCompiled, _ = regexp.Compile(rule.Pattern)
			}
			allowedSet := map[string]bool{}
			for _, av := range rule.AllowedValues {
				allowedSet[av] = true
			}
			seenUnique := map[string]bool{}

			for idx, row := range rows {
				if !active[idx] {
					continue
				}
				rr.EvaluatedRows++
				reason := checkRule(rule, row[rule.Field], reCompiled, allowedSet, seenUnique)
				if reason == "" {
					rr.PassedRows++
					continue
				}
				rr.FailedRows++
				if len(rr.SampleReasons) < 5 {
					rr.SampleReasons = append(rr.SampleReasons, reason)
				}
				switch sev {
				case "WARN":
					if !warned[idx] {
						warned[idx] = true
						nodeWarn++
					}
				case "FAIL":
					active[idx] = false
					nodeFail++
					report.BlockingErrors++
					report.Blocked = true
					quarantined = append(quarantined, QuarantineRow{
						OrgID:         req.OrgID,
						PipelineID:    req.Definition.ID,
						RunID:         req.RunID,
						Ontology:      req.Ontology,
						PipelineName:  req.Definition.APIName,
						NodeID:        n.ID,
						RuleName:      rule.Name,
						Severity:      sev,
						RowPayload:    row,
						FailureReason: reason,
						Status:        "QUARANTINED",
						CreatedAt:     now,
					})
				default: // QUARANTINE
					active[idx] = false
					nodeQuar++
					quarantined = append(quarantined, QuarantineRow{
						OrgID:         req.OrgID,
						PipelineID:    req.Definition.ID,
						RunID:         req.RunID,
						Ontology:      req.Ontology,
						PipelineName:  req.Definition.APIName,
						NodeID:        n.ID,
						RuleName:      rule.Name,
						Severity:      sev,
						RowPayload:    row,
						FailureReason: reason,
						Status:        "QUARANTINED",
						CreatedAt:     now,
					})
				}
			}
			report.Rules = append(report.Rules, rr)
		}
		outCount := 0
		for _, ok := range active {
			if ok {
				outCount++
			}
		}
		status := "OK"
		switch {
		case nodeFail > 0:
			status = "BLOCKED"
		case nodeQuar > 0:
			status = "QUARANTINE"
		case nodeWarn > 0:
			status = "WARN"
		}
		nodeMetrics[n.ID] = NodeMetric{
			NodeID:      n.ID,
			Kind:        n.Kind,
			Label:       n.Label,
			InputRows:   inCount,
			OutputRows:  outCount,
			WarningRows: nodeWarn,
			Quarantined: nodeQuar,
			FailedRows:  nodeFail,
			DurationMs:  int(time.Since(start).Milliseconds()),
			Status:      status,
		}
		report.WarningRows += nodeWarn
	}

	valid = make([]map[string]any, 0, len(rows))
	for i, row := range rows {
		if active[i] {
			valid = append(valid, row)
		}
	}
	report.QuarantinedRows = len(quarantined)
	if report.Blocked {
		report.ValidRows = 0
		return nil, quarantined, report, nodeMetrics
	}
	report.ValidRows = len(valid)
	return valid, quarantined, report, nodeMetrics
}

func checkRule(rule QualityRule, val any, reCompiled *regexp.Regexp, allowed map[string]bool, seen map[string]bool) string {
	s := strings.TrimSpace(valToString(val))
	switch strings.ToUpper(strings.TrimSpace(rule.Kind)) {
	case "NOT_NULL":
		if val == nil || s == "" {
			return fmt.Sprintf("field %q is null or empty", rule.Field)
		}
	case "UNIQUE":
		if s != "" {
			if seen[s] {
				return fmt.Sprintf("field %q duplicate value %q", rule.Field, s)
			}
			seen[s] = true
		}
	case "RANGE":
		if val == nil || s == "" {
			return ""
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return fmt.Sprintf("field %q value %q is not numeric", rule.Field, s)
		}
		if rule.Min != nil && f < *rule.Min {
			return fmt.Sprintf("field %q value %v < min %v", rule.Field, f, *rule.Min)
		}
		if rule.Max != nil && f > *rule.Max {
			return fmt.Sprintf("field %q value %v > max %v", rule.Field, f, *rule.Max)
		}
	case "REGEX":
		if val != nil && s != "" && reCompiled != nil && !reCompiled.MatchString(s) {
			return fmt.Sprintf("field %q value %q does not match %q", rule.Field, s, rule.Pattern)
		}
	case "ENUM":
		if val != nil && s != "" && len(allowed) > 0 && !allowed[s] {
			return fmt.Sprintf("field %q value %q not in allowed set", rule.Field, s)
		}
	}
	return ""
}

func valToString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}
