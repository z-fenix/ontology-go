package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/pkg/functionsdk"
)

func registerHandlers(srv *functionsdk.Server) {
	srv.RegisterAction("reallocateWarehouseStock", "Atomically reserve backup warehouse stock, expedite order, create air transfer shipment, and mitigate alerts.", reallocateWarehouseStock)
	srv.RegisterQuery("assessDisruptionImpact", "Quantify disruption exposure and recommend the best backup inventory transfer.", assessDisruptionImpact)
	srv.RegisterQuery("simulateNetworkResilience", "Compute global or regional Supply Chain Control Tower KPIs (scenario-aware).", simulateNetworkResilience)
}

func reallocateWarehouseStock(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	pos := req.Objects["sourcePosition"]
	if pos == nil {
		return nil, functionsdk.Reject("POSITION_REQUIRED", "sourcePosition parameter is required")
	}
	ord := req.Objects["order"]
	if ord == nil {
		return nil, functionsdk.Reject("ORDER_REQUIRED", "order parameter is required")
	}
	qty := functionsdk.Int64Val(req.Params, "quantity")
	if qty <= 0 {
		return nil, functionsdk.Reject("INVALID_QUANTITY", "quantity must be positive")
	}
	onHand := functionsdk.Int64Val(pos.Props, "onHandQty")
	allocated := functionsdk.Int64Val(pos.Props, "allocatedQty")
	if onHand-allocated < qty {
		return nil, functionsdk.Reject("INSUFFICIENT_STOCK", "insufficient unallocated stock in %s (available %d, requested %d)", pos.PK, onHand-allocated, qty)
	}

	carrier := strings.TrimSpace(functionsdk.StringVal(req.Params, "carrierName"))
	if carrier == "" {
		carrier = "DHL Global Air Express"
	}
	note := strings.TrimSpace(functionsdk.StringVal(req.Params, "note"))
	warehouseID := functionsdk.StringVal(pos.Props, "warehouseId")
	materialID := functionsdk.StringVal(pos.Props, "materialId")
	plantID := functionsdk.StringVal(ord.Props, "plantId")

	region := "APAC"
	var loc any = map[string]any{"lat": 1.3521, "lon": 103.8198}
	originHub := warehouseID
	if wh, err := req.Reader.Get(ctx, "Warehouse", warehouseID); err == nil && wh != nil {
		if r := functionsdk.StringVal(wh.Props, "region"); r != "" {
			region = r
		}
		if l := wh.Props["location"]; l != nil {
			loc = l
		}
		if city := functionsdk.StringVal(wh.Props, "city"); city != "" {
			originHub = city
		}
	}
	destHub := plantID
	if pl, err := req.Reader.Get(ctx, "Plant", plantID); err == nil && pl != nil {
		if city := functionsdk.StringVal(pl.Props, "city"); city != "" {
			destHub = city
		}
	}

	curRisk := functionsdk.Int64Val(ord.Props, "shortageRiskScore")
	newRisk := curRisk - 55
	if newRisk < 12 {
		newRisk = 12
	}

	shortID := strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:6])
	tracking := "AIR-XFER-" + shortID

	edits := []functionsdk.Edit{
		{
			Op:              functionsdk.OpModify,
			Type:            pos.Type,
			PK:              pos.PK,
			ExpectedVersion: functionsdk.Ptr(pos.Version),
			Changes:         map[string]any{"allocatedQty": allocated + qty},
		},
		{
			Op:              functionsdk.OpModify,
			Type:            ord.Type,
			PK:              ord.PK,
			ExpectedVersion: functionsdk.Ptr(ord.Version),
			Changes: map[string]any{
				"status":            "EXPEDITED",
				"priority":          "CRITICAL",
				"shortageRiskScore": newRisk,
			},
		},
		{
			Op:   functionsdk.OpCreate,
			Type: "Shipment",
			PK:   "@auto",
			Changes: map[string]any{
				"shipmentId":         "@auto",
				"trackingNumber":     tracking,
				"carrierName":        carrier,
				"transportMode":      "AIR_FREIGHT",
				"status":             "REROUTED",
				"region":             region,
				"location":           loc,
				"originWarehouseId":  warehouseID,
				"destinationPlantId": plantID,
				"materialId":         materialID,
				"orderId":            ord.PK,
				"quantity":           qty,
				"delayHours":         int64(0),
				"etaHours":           int64(18),
				"routeMetrics": map[string]any{
					"originHub":      originHub,
					"destHub":        destHub,
					"customsStatus":  "PRIORITY_PRECLEARED",
					"vesselOrFlight": "FX-" + shortID[:4],
				},
			},
		},
	}

	alerts, err := req.Reader.Find(ctx, "SupplyAlert", map[string]any{"orderId": ord.PK}, 50)
	if err != nil {
		return nil, err
	}
	resNote := fmt.Sprintf("Reallocated %d units from %s via %s (%s)", qty, warehouseID, carrier, tracking)
	if note != "" {
		resNote += " — " + note
	}
	for _, al := range alerts {
		if functionsdk.StringVal(al.Props, "status") == "RESOLVED" {
			continue
		}
		edits = append(edits, functionsdk.Edit{
			Op:              functionsdk.OpModify,
			Type:            al.Type,
			PK:              al.PK,
			ExpectedVersion: functionsdk.Ptr(al.Version),
			Changes: map[string]any{
				"status":         "MITIGATING",
				"resolutionNote": resNote,
			},
		})
	}
	return edits, nil
}

func assessDisruptionImpact(ctx context.Context, req *functionsdk.Request) (any, error) {
	alert := req.Objects["alert"]
	if alert == nil {
		return nil, functionsdk.Reject("ALERT_REQUIRED", "alert parameter is required")
	}
	expediteMode := strings.ToUpper(functionsdk.StringVal(req.Params, "expediteMode"))
	if expediteMode == "" {
		expediteMode = "AIR_FREIGHT"
	}

	severity := functionsdk.StringVal(alert.Props, "severity")
	status := functionsdk.StringVal(alert.Props, "status")
	materialID := functionsdk.StringVal(alert.Props, "materialId")
	orderID := functionsdk.StringVal(alert.Props, "orderId")
	shipmentID := functionsdk.StringVal(alert.Props, "shipmentId")

	var revenueAtRisk float64
	var shortageUnits, delayHours int64
	if summary, ok := alert.Props["impactSummary"].(map[string]any); ok {
		revenueAtRisk = functionsdk.FloatVal(summary, "revenueAtRiskUsd")
		shortageUnits = functionsdk.Int64Val(summary, "delayedUnits")
		delayHours = functionsdk.Int64Val(summary, "delayHours")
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

	if orderID != "" && req.Reader != nil {
		if ord, err := req.Reader.Get(ctx, "SupplyOrder", orderID); err == nil && ord != nil {
			if ordRisk := functionsdk.Int64Val(ord.Props, "shortageRiskScore"); ordRisk > 0 {
				riskScore = ordRisk
			}
			if shortageUnits == 0 {
				shortageUnits = functionsdk.Int64Val(ord.Props, "requestedQty")
			}
			if revenueAtRisk == 0 {
				revenueAtRisk = functionsdk.FloatVal(ord.Props, "totalValueUsd")
			}
			if materialID == "" {
				materialID = functionsdk.StringVal(ord.Props, "materialId")
			}
		}
	}
	if shipmentID != "" && req.Reader != nil {
		if shp, err := req.Reader.Get(ctx, "Shipment", shipmentID); err == nil && shp != nil {
			if d := functionsdk.Int64Val(shp.Props, "delayHours"); d > 0 {
				delayHours = d
			}
			if functionsdk.StringVal(shp.Props, "status") == "REROUTED" && riskScore > 30 {
				riskScore -= 25
			}
		}
	}
	if status == "MITIGATING" {
		riskScore = max64(18, riskScore-35)
	} else if status == "RESOLVED" {
		riskScore = 5
		revenueAtRisk = 0
	}

	var bestPosID, bestWhID, bestWhName string
	var bestAvail int64
	if materialID != "" && req.OSDK != nil {
		if rows, err := req.OSDK.Search(ctx, "InventoryPosition", map[string]any{
			"where":    map[string]any{"eq": map[string]any{"field": "materialId", "value": materialID}},
			"pageSize": 100,
		}); err == nil {
			for _, row := range rows {
				avail := functionsdk.Int64Val(row.Props, "availableQty")
				if avail == 0 {
					avail = functionsdk.Int64Val(row.Props, "onHandQty") - functionsdk.Int64Val(row.Props, "allocatedQty")
				}
				if avail > bestAvail {
					bestAvail = avail
					bestPosID = row.PK
					bestWhID = functionsdk.StringVal(row.Props, "warehouseId")
					bestWhName = functionsdk.StringVal(row.Props, "warehouseName")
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
			max64(1, shortageUnits), bestWhName, bestPosID, bestAvail, expediteMode, recoveryHours)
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

func simulateNetworkResilience(ctx context.Context, req *functionsdk.Request) (any, error) {
	region := strings.ToUpper(strings.TrimSpace(functionsdk.StringVal(req.Params, "region")))
	if region == "" {
		region = "ALL"
	}
	var plantRegion map[string]string
	if region != "ALL" && req.OSDK != nil {
		plantRegion = map[string]string{}
		if plants, err := req.OSDK.Search(ctx, "Plant", map[string]any{"pageSize": 200}); err == nil {
			for _, p := range plants {
				plantRegion[p.PK] = strings.ToUpper(functionsdk.StringVal(p.Props, "region"))
			}
		}
	}

	var totalOrders, atRiskOrders, openAlerts, criticalAlerts, delayedShipments int64
	var totalDelayHours, totalRevenueAtRisk float64
	if req.OSDK != nil {
		if orders, err := req.OSDK.Search(ctx, "SupplyOrder", map[string]any{"pageSize": 500}); err == nil {
			for _, o := range orders {
				if region != "ALL" && plantRegion[functionsdk.StringVal(o.Props, "plantId")] != region {
					continue
				}
				totalOrders++
				st := functionsdk.StringVal(o.Props, "status")
				if st == "AT_RISK" || st == "DELAYED" {
					atRiskOrders++
				}
			}
		}
		alBody := map[string]any{"pageSize": 500}
		if region != "ALL" {
			alBody["where"] = map[string]any{"eq": map[string]any{"field": "region", "value": region}}
		}
		if alerts, err := req.OSDK.Search(ctx, "SupplyAlert", alBody); err == nil {
			for _, a := range alerts {
				st := functionsdk.StringVal(a.Props, "status")
				if st == "RESOLVED" {
					continue
				}
				openAlerts++
				if functionsdk.StringVal(a.Props, "severity") == "CRITICAL" {
					criticalAlerts++
				}
				if summary, ok := a.Props["impactSummary"].(map[string]any); ok {
					rev := functionsdk.FloatVal(summary, "revenueAtRiskUsd")
					if st == "MITIGATING" {
						rev *= 0.25
					}
					totalRevenueAtRisk += rev
				}
			}
		}
		shpBody := map[string]any{"pageSize": 500}
		if region != "ALL" {
			shpBody["where"] = map[string]any{"eq": map[string]any{"field": "region", "value": region}}
		}
		var shpCount int64
		if shps, err := req.OSDK.Search(ctx, "Shipment", shpBody); err == nil {
			for _, s := range shps {
				shpCount++
				st := functionsdk.StringVal(s.Props, "status")
				d := functionsdk.FloatVal(s.Props, "delayHours")
				totalDelayHours += d
				if st == "DELAYED" || st == "CUSTOMS_HOLD" || d > 12 {
					delayedShipments++
				}
			}
		}
		if shpCount > 0 {
			totalDelayHours /= float64(shpCount)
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

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func main() {
	addr := os.Getenv("ONTO_FUNCTION_ADDR")
	if addr == "" {
		addr = os.Getenv("ONTO_RUNTIME_ADDR")
	}
	if addr == "" {
		addr = "127.0.0.1:9102"
	}
	srv := functionsdk.NewServer(functionsdk.Options{Token: os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")})
	registerHandlers(srv)

	mux := http.NewServeMux()
	mux.HandleFunc("/virtual/carrier-rates", handleVirtualCarrierRates)
	mux.Handle("/", srv.Handler())

	httpSrv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		slog.Info("supply_chain function runtime listening", "addr", addr, "runtime", "supply_chain_fn")
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("supply_chain function runtime error", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shut)
}

func handleVirtualCarrierRates(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{
		{"rate_id": "CR-AIR-001", "carrier_name": "DHL Global Air Express", "lane": "SIN-MEM", "mode": "AIR_EXPRESS", "transit_hours": 26, "spot_rate_usd": 4850.0, "contract_margin_pct": 16.4},
		{"rate_id": "CR-AIR-002", "carrier_name": "FedEx Priority Freight", "lane": "SIN-MEM", "mode": "AIR_EXPRESS", "transit_hours": 30, "spot_rate_usd": 4420.0, "contract_margin_pct": 14.2},
		{"rate_id": "CR-AIR-003", "carrier_name": "SF International Charter", "lane": "SHA-RTM", "mode": "AIR_CHARTER", "transit_hours": 34, "spot_rate_usd": 5290.0, "contract_margin_pct": 19.0},
		{"rate_id": "CR-OCN-004", "carrier_name": "Maersk Fast-Track Ocean", "lane": "SHA-RTM", "mode": "OCEAN_FAST", "transit_hours": 360, "spot_rate_usd": 1780.0, "contract_margin_pct": 21.5},
		{"rate_id": "CR-RAIL-005", "carrier_name": "CR Express Eurasia Rail", "lane": "SHA-FRA", "mode": "RAIL", "transit_hours": 288, "spot_rate_usd": 2450.0, "contract_margin_pct": 17.8},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}
