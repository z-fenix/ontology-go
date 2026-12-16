package functions

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
)

// ReallocateWarehouseStockRef is the function ref used by the Supply Chain control tower action.
const ReallocateWarehouseStockRef = "reallocateWarehouseStock"

// ReallocateWarehouseStock atomically reserves backup stock in sourcePosition, expedites the
// target SupplyOrder, creates an expedited transfer Shipment from the backup warehouse to the
// order's Plant, and transitions open/acknowledged SupplyAlerts on that order to MITIGATING.
func ReallocateWarehouseStock(ctx context.Context, in action.FuncInput) ([]objstore.Edit, error) {
	pos := in.Objects["sourcePosition"]
	if pos == nil {
		return nil, fmt.Errorf("sourcePosition parameter is required")
	}
	ord := in.Objects["order"]
	if ord == nil {
		return nil, fmt.Errorf("order parameter is required")
	}
	qty := toInt64(in.Params["quantity"])
	if qty <= 0 {
		return nil, fmt.Errorf("quantity must be positive")
	}
	onHand := toInt64(pos.Props["onHandQty"])
	allocated := toInt64(pos.Props["allocatedQty"])
	if onHand-allocated < qty {
		return nil, fmt.Errorf("insufficient unallocated stock in %s (available %d, requested %d)", pos.Ref.PK, onHand-allocated, qty)
	}

	carrier, _ := in.Params["carrierName"].(string)
	if strings.TrimSpace(carrier) == "" {
		carrier = "DHL Global Air Express"
	}
	note, _ := in.Params["note"].(string)

	warehouseID, _ := pos.Props["warehouseId"].(string)
	materialID, _ := pos.Props["materialId"].(string)
	plantID, _ := ord.Props["plantId"].(string)

	// Derive shipment region & coordinates from the source warehouse when available.
	region := "APAC"
	var loc any = map[string]any{"lat": 1.3521, "lon": 103.8198}
	originHub := warehouseID
	if wh, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "Warehouse", PK: warehouseID}); err == nil && wh != nil {
		if r, ok := wh.Props["region"].(string); ok && r != "" {
			region = r
		}
		if l := wh.Props["location"]; l != nil {
			loc = l
		}
		if city, ok := wh.Props["city"].(string); ok && city != "" {
			originHub = city
		}
	}
	destHub := plantID
	if pl, err := in.Reader.Get(ctx, objstore.ObjectRef{Type: "Plant", PK: plantID}); err == nil && pl != nil {
		if city, ok := pl.Props["city"].(string); ok && city != "" {
			destHub = city
		}
	}

	curRisk := toInt64(ord.Props["shortageRiskScore"])
	newRisk := curRisk - 55
	if newRisk < 12 {
		newRisk = 12
	}

	shortID := strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:6])
	shpID := "SHP-XFER-" + shortID
	tracking := "AIR-XFER-" + shortID

	edits := []objstore.Edit{
		{
			Op:              objstore.OpModify,
			Ref:             pos.Ref,
			ExpectedVersion: pos.Version,
			Changes: map[string]any{
				"allocatedQty": allocated + qty,
			},
		},
		{
			Op:              objstore.OpModify,
			Ref:             ord.Ref,
			ExpectedVersion: ord.Version,
			Changes: map[string]any{
				"status":            "EXPEDITED",
				"priority":          "CRITICAL",
				"shortageRiskScore": newRisk,
			},
		},
		{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "Shipment", PK: shpID},
			Changes: map[string]any{
				"shipmentId":         shpID,
				"trackingNumber":     tracking,
				"carrierName":        carrier,
				"transportMode":      "AIR_FREIGHT",
				"status":             "REROUTED",
				"region":             region,
				"location":           loc,
				"originWarehouseId":  warehouseID,
				"destinationPlantId": plantID,
				"materialId":         materialID,
				"orderId":            ord.Ref.PK,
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

	alerts, err := in.Reader.Find(ctx, "SupplyAlert", objstore.Filter{Eq: map[string]any{"orderId": ord.Ref.PK}}, 50)
	if err != nil {
		return nil, err
	}
	resNote := fmt.Sprintf("Reallocated %d units from %s via %s (%s)", qty, warehouseID, carrier, shpID)
	if strings.TrimSpace(note) != "" {
		resNote += " — " + strings.TrimSpace(note)
	}
	for _, al := range alerts {
		st, _ := al.Props["status"].(string)
		if st == "RESOLVED" {
			continue
		}
		edits = append(edits, objstore.Edit{
			Op:              objstore.OpModify,
			Ref:             al.Ref,
			ExpectedVersion: al.Version,
			Changes: map[string]any{
				"status":         "MITIGATING",
				"resolutionNote": resNote,
			},
		})
	}
	return edits, nil
}

func toInt64(v any) int64 {
	switch x := v.(type) {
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
