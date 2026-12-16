// Package functions provides built-in Go read-only FunctionType implementations for query-service.
package functions

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
)

const (
	// AssessDisruptionImpactRef evaluates downstream financial exposure and backup stock options for a SupplyAlert.
	AssessDisruptionImpactRef = "assessDisruptionImpact"
	// SimulateNetworkResilienceRef computes live Control Tower resilience KPIs (scenario-aware).
	SimulateNetworkResilienceRef = "simulateNetworkResilience"
)

// Register binds all built-in Go read-only FunctionTypes into r.
func Register(r *query.QueryFunctionRegistry) {
	if r == nil {
		return
	}
	r.Register(AssessDisruptionImpactRef, AssessDisruptionImpact)
	r.Register(SimulateNetworkResilienceRef, SimulateNetworkResilience)
	RegisterEnterpriseAgent(r)
}

// AssessDisruptionImpact inspects a SupplyAlert, its linked Order/Shipment/Material, and all
// InventoryPositions across global warehouses (honoring the active CoW Scenario Overlay) to
// quantify disruption exposure and recommend the highest-leverage mitigation action.
func AssessDisruptionImpact(ctx context.Context, in query.QueryFuncInput) (any, error) {
	alert := in.Objects["alert"]
	if alert == nil {
		return nil, fmt.Errorf("alert parameter is required")
	}
	expediteMode := strings.ToUpper(strProp(in.Params, "expediteMode"))
	if expediteMode == "" {
		expediteMode = "AIR_FREIGHT"
	}

	severity := strProp(alert.Props, "severity")
	status := strProp(alert.Props, "status")
	materialID := strProp(alert.Props, "materialId")
	orderID := strProp(alert.Props, "orderId")
	shipmentID := strProp(alert.Props, "shipmentId")

	var revenueAtRisk float64
	var shortageUnits int64
	var delayHours int64
	if summary, ok := alert.Props["impactSummary"].(map[string]any); ok {
		revenueAtRisk = numProp(summary, "revenueAtRiskUsd")
		shortageUnits = intProp(summary, "delayedUnits")
		delayHours = intProp(summary, "delayHours")
	}

	riskScore := int64(45)
	switch severity {
	case "CRITICAL":
		riskScore = 88
	case "HIGH":
		riskScore = 72
	case "MEDIUM":
		riskScore = 52
	case "LOW":
		riskScore = 28
	}

	if orderID != "" && in.Service != nil {
		if ord, _, err := in.Service.Get(ctx, in.Caller, nil, "SupplyOrder", orderID); err == nil && ord != nil {
			if ordRisk := intProp(ord.Properties, "shortageRiskScore"); ordRisk > 0 {
				riskScore = ordRisk
			}
			if shortageUnits == 0 {
				shortageUnits = intProp(ord.Properties, "requestedQty")
			}
			if revenueAtRisk == 0 {
				revenueAtRisk = numProp(ord.Properties, "totalValueUsd")
			}
			if materialID == "" {
				materialID = strProp(ord.Properties, "materialId")
			}
		}
	}
	if shipmentID != "" && in.Service != nil {
		if shp, _, err := in.Service.Get(ctx, in.Caller, nil, "Shipment", shipmentID); err == nil && shp != nil {
			if d := intProp(shp.Properties, "delayHours"); d > 0 {
				delayHours = d
			}
			if strProp(shp.Properties, "status") == "REROUTED" && riskScore > 30 {
				riskScore -= 25
			}
		}
	}
	if status == "MITIGATING" {
		riskScore = maxInt64(18, riskScore-35)
	} else if status == "RESOLVED" {
		riskScore = 5
		revenueAtRisk = 0
	}

	var bestPosID, bestWhID, bestWhName string
	var bestAvail int64
	if materialID != "" && in.Service != nil {
		page, err := in.Service.Search(ctx, in.Caller, "InventoryPosition", query.SearchRequest{
			Where:    &objstore.Where{Eq: &objstore.Cmp{Field: "materialId", Value: materialID}},
			PageSize: 100,
		})
		if err == nil && page != nil {
			for _, row := range page.Data {
				avail := intProp(row.Properties, "availableQty")
				if avail == 0 {
					avail = intProp(row.Properties, "onHandQty") - intProp(row.Properties, "allocatedQty")
				}
				if avail > bestAvail {
					bestAvail = avail
					bestPosID = row.PK
					bestWhID = strProp(row.Properties, "warehouseId")
					bestWhName = strProp(row.Properties, "warehouseName")
				}
			}
		}
	}

	recoveryHours := int64(24)
	switch expediteMode {
	case "AIR_FREIGHT":
		recoveryHours = 18
	case "TRUCK":
		recoveryHours = 32
	case "RAIL":
		recoveryHours = 56
	case "OCEAN":
		recoveryHours = 120
	}
	if delayHours > 0 && delayHours < recoveryHours {
		recoveryHours = delayHours
	}

	rec := "Monitor alert — risk currently within operational tolerance."
	switch {
	case status == "RESOLVED":
		rec = "Alert already resolved; no further action required."
	case bestAvail >= shortageUnits && bestPosID != "":
		rec = fmt.Sprintf("Reallocate %d units from %s (%s, %d available) via %s to cut recovery to ~%dh.",
			maxInt64(1, shortageUnits), bestWhName, bestPosID, bestAvail, expediteMode, recoveryHours)
	case shipmentID != "" && delayHours > 24:
		rec = fmt.Sprintf("Reroute shipment %s to %s to cut %dh delay, and expedite order %s.",
			shipmentID, expediteMode, delayHours, orderID)
	default:
		rec = fmt.Sprintf("Expedite order %s and escalate supplier recovery for material %s.", orderID, materialID)
	}

	return map[string]any{
		"riskScore":               riskScore,
		"revenueAtRiskUsd":        math.Round(revenueAtRisk*100) / 100,
		"shortageUnits":           shortageUnits,
		"bestBackupPositionId":    bestPosID,
		"bestBackupWarehouseId":   bestWhID,
		"bestBackupWarehouseName": bestWhName,
		"availableBackupQty":      bestAvail,
		"estimatedRecoveryHours":  recoveryHours,
		"recommendedAction":       rec,
	}, nil
}

// SimulateNetworkResilience computes real-time global or per-region Control Tower KPIs over
// the active baseline or CoW Scenario Overlay.
func SimulateNetworkResilience(ctx context.Context, in query.QueryFuncInput) (any, error) {
	region := strings.ToUpper(strings.TrimSpace(strProp(in.Params, "region")))
	if region == "" {
		region = "ALL"
	}

	var plantRegion map[string]string
	if region != "ALL" && in.Service != nil {
		plantRegion = map[string]string{}
		if pPage, err := in.Service.Search(ctx, in.Caller, "Plant", query.SearchRequest{PageSize: 200}); err == nil && pPage != nil {
			for _, p := range pPage.Data {
				plantRegion[p.PK] = strings.ToUpper(strProp(p.Properties, "region"))
			}
		}
	}

	var totalOrders, atRiskOrders, openAlerts, criticalAlerts, delayedShipments int64
	var totalDelayHours, totalRevenueAtRisk float64

	if in.Service != nil {
		if ordPage, err := in.Service.Search(ctx, in.Caller, "SupplyOrder", query.SearchRequest{PageSize: 500}); err == nil && ordPage != nil {
			for _, o := range ordPage.Data {
				if region != "ALL" && plantRegion[strProp(o.Properties, "plantId")] != region {
					continue
				}
				totalOrders++
				st := strProp(o.Properties, "status")
				if st == "AT_RISK" || st == "DELAYED" {
					atRiskOrders++
				}
			}
		}

		var alertWhere *objstore.Where
		if region != "ALL" {
			alertWhere = &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: region}}
		}
		if alPage, err := in.Service.Search(ctx, in.Caller, "SupplyAlert", query.SearchRequest{Where: alertWhere, PageSize: 500}); err == nil && alPage != nil {
			for _, a := range alPage.Data {
				st := strProp(a.Properties, "status")
				if st == "RESOLVED" {
					continue
				}
				openAlerts++
				if strProp(a.Properties, "severity") == "CRITICAL" {
					criticalAlerts++
				}
				if summary, ok := a.Properties["impactSummary"].(map[string]any); ok {
					rev := numProp(summary, "revenueAtRiskUsd")
					if st == "MITIGATING" {
						rev *= 0.25
					}
					totalRevenueAtRisk += rev
				}
			}
		}

		var shpWhere *objstore.Where
		if region != "ALL" {
			shpWhere = &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: region}}
		}
		var shpCount int64
		if shpPage, err := in.Service.Search(ctx, in.Caller, "Shipment", query.SearchRequest{Where: shpWhere, PageSize: 500}); err == nil && shpPage != nil {
			for _, s := range shpPage.Data {
				shpCount++
				st := strProp(s.Properties, "status")
				d := numProp(s.Properties, "delayHours")
				totalDelayHours += d
				if st == "DELAYED" || st == "CUSTOMS_HOLD" || d > 12 {
					delayedShipments++
				}
			}
		}
		if shpCount > 0 {
			totalDelayHours = totalDelayHours / float64(shpCount)
		}
	}

	fillRate := 100.0
	if totalOrders > 0 {
		fillRate = float64(totalOrders-atRiskOrders) / float64(totalOrders) * 100.0
	}

	return map[string]any{
		"region":                region,
		"totalOrders":           totalOrders,
		"atRiskOrders":          atRiskOrders,
		"openAlerts":            openAlerts,
		"criticalAlerts":        criticalAlerts,
		"delayedShipments":      delayedShipments,
		"avgDelayHours":         math.Round(totalDelayHours*10) / 10,
		"totalRevenueAtRiskUsd": math.Round(totalRevenueAtRisk*100) / 100,
		"networkFillRatePct":    math.Round(fillRate*10) / 10,
	}, nil
}

func strProp(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func intProp(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch x := m[key].(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func numProp(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	switch x := m[key].(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
