package functions

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
)

func TestAssessDisruptionImpactComputesRiskAndRecommendation(t *testing.T) {
	alert := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "SupplyAlert", PK: "ALT-1001"},
		Props: map[string]any{
			"severity":   "CRITICAL",
			"status":     "OPEN",
			"materialId": "MAT-MCU-7NM",
			"orderId":    "ORD-8801",
			"shipmentId": "SHP-9001",
			"impactSummary": map[string]any{
				"revenueAtRiskUsd": 1985000.0,
				"delayedUnits":     int64(1800),
				"delayHours":       int64(68),
			},
		},
	}

	out, err := AssessDisruptionImpact(context.Background(), query.QueryFuncInput{
		Params:  map[string]any{"expediteMode": "AIR_FREIGHT"},
		Objects: map[string]*objstore.Object{"alert": alert},
	})
	if err != nil {
		t.Fatalf("AssessDisruptionImpact error: %v", err)
	}
	res := out.(map[string]any)
	if res["riskScore"] != int64(88) {
		t.Errorf("riskScore = %v, want 88", res["riskScore"])
	}
	if res["estimatedRecoveryHours"] != int64(18) {
		t.Errorf("estimatedRecoveryHours = %v, want 18", res["estimatedRecoveryHours"])
	}
	if res["revenueAtRiskUsd"] != 1985000.0 {
		t.Errorf("revenueAtRiskUsd = %v, want 1985000", res["revenueAtRiskUsd"])
	}
}

func TestSimulateNetworkResilienceDefaultsCleanly(t *testing.T) {
	out, err := SimulateNetworkResilience(context.Background(), query.QueryFuncInput{
		Params: map[string]any{"region": "apac"},
	})
	if err != nil {
		t.Fatalf("SimulateNetworkResilience error: %v", err)
	}
	res := out.(map[string]any)
	if res["region"] != "APAC" {
		t.Errorf("region = %v, want APAC", res["region"])
	}
	if res["networkFillRatePct"] != 100.0 {
		t.Errorf("networkFillRatePct = %v, want 100", res["networkFillRatePct"])
	}
}
