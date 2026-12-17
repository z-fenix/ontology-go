package indexer

import (
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

func TestBuildHealthReportAggregation(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"Aircraft": {
				APIName:      "Aircraft",
				DisplayName:  "Aircraft",
				HealthChecks: &spec.HealthChecksConfig{Freshness: &spec.FreshnessCheck{MaxSyncLagMinutes: 60}},
			},
			"WorkOrder": {
				APIName:      "WorkOrder",
				DisplayName:  "Work Order",
				HealthChecks: &spec.HealthChecksConfig{Uniqueness: []spec.UniquenessCheck{{Property: "workOrderId"}}},
			},
		},
	}

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	obs := 0.25
	thr := 0.05
	byObj := map[string][]HealthCheckResult{
		"Aircraft": {
			{ObjectType: "Aircraft", CheckName: "freshness", CheckKind: "FRESHNESS", Status: HealthHealthy, Severity: "WARNING", CheckedAt: now},
		},
		"WorkOrder": {
			{ObjectType: "WorkOrder", CheckName: "completeness:summary", CheckKind: "COMPLETENESS", Status: HealthUnhealthy, Severity: "CRITICAL", ObservedValue: &obs, ThresholdValue: &thr, CheckedAt: now},
			{ObjectType: "WorkOrder", CheckName: "uniqueness:workOrderId", CheckKind: "UNIQUENESS", Status: HealthHealthy, Severity: "WARNING", CheckedAt: now},
		},
	}

	rep := BuildHealthReport(ont, "default", now, byObj, []HealthAlert{{ID: "halert_1", Status: "OPEN", Severity: "CRITICAL"}})
	if rep.OverallStatus != HealthUnhealthy {
		t.Fatalf("overallStatus = %s, want UNHEALTHY", rep.OverallStatus)
	}
	if rep.TotalChecks != 3 || rep.HealthyCount != 2 || rep.UnhealthyCount != 1 {
		t.Fatalf("counts = total:%d healthy:%d unhealthy:%d", rep.TotalChecks, rep.HealthyCount, rep.UnhealthyCount)
	}
	if len(rep.Objects) != 2 || rep.Objects[0].Status != HealthHealthy || rep.Objects[1].Status != HealthUnhealthy {
		t.Fatalf("objects = %+v", rep.Objects)
	}
}
