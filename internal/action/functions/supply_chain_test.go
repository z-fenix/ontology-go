package functions

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type stubReader struct {
	objs map[objstore.ObjectRef]*objstore.Object
	list map[string][]*objstore.Object
}

func (s stubReader) Get(_ context.Context, ref objstore.ObjectRef) (*objstore.Object, error) {
	if o, ok := s.objs[ref]; ok {
		return o, nil
	}
	return nil, objstore.ErrNotFound
}

func (s stubReader) Links(_ context.Context, _ objstore.ObjectRef, _ string, _ int) ([]*objstore.Object, error) {
	return nil, nil
}

func (s stubReader) Find(_ context.Context, typ string, _ objstore.Filter, _ int) ([]*objstore.Object, error) {
	return s.list[typ], nil
}

func TestReallocateWarehouseStockProducesAtomicEdits(t *testing.T) {
	pos := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "InventoryPosition", PK: "INV-SG-MCU"}, Version: 1,
		Props: map[string]any{"warehouseId": "WH-SG", "materialId": "MAT-MCU-7NM", "onHandQty": int64(4800), "allocatedQty": int64(1200)},
	}
	ord := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "SupplyOrder", PK: "ORD-8801"}, Version: 1,
		Props: map[string]any{"plantId": "PLT-SZ", "materialId": "MAT-MCU-7NM", "shortageRiskScore": int64(92)},
	}
	al := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "SupplyAlert", PK: "ALT-1001"}, Version: 1,
		Props: map[string]any{"orderId": "ORD-8801", "status": "OPEN"},
	}
	wh := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "Warehouse", PK: "WH-SG"}, Version: 1,
		Props: map[string]any{"region": "APAC", "city": "Singapore", "location": map[string]any{"lat": 1.3521, "lon": 103.8198}},
	}
	pl := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "Plant", PK: "PLT-SZ"}, Version: 1,
		Props: map[string]any{"city": "Shenzhen"},
	}

	edits, err := ReallocateWarehouseStock(context.Background(), action.FuncInput{
		Params:  map[string]any{"quantity": int64(1800), "carrierName": "DHL Air", "note": "Typhoon bypass"},
		Objects: map[string]*objstore.Object{"sourcePosition": pos, "order": ord},
		Reader: stubReader{
			objs: map[objstore.ObjectRef]*objstore.Object{wh.Ref: wh, pl.Ref: pl},
			list: map[string][]*objstore.Object{"SupplyAlert": {al}},
		},
	})
	if err != nil {
		t.Fatalf("ReallocateWarehouseStock error: %v", err)
	}
	if len(edits) != 4 {
		t.Fatalf("expected 4 atomic edits (pos, order, shipment, alert), got %d", len(edits))
	}
	if edits[0].Changes["allocatedQty"] != int64(3000) {
		t.Errorf("allocatedQty = %v, want 3000", edits[0].Changes["allocatedQty"])
	}
	if edits[1].Changes["status"] != "EXPEDITED" {
		t.Errorf("order status = %v, want EXPEDITED", edits[1].Changes["status"])
	}
	if edits[2].Op != objstore.OpCreate || edits[2].Ref.Type != "Shipment" {
		t.Errorf("expected create Shipment edit, got %+v", edits[2])
	}
	if edits[3].Changes["status"] != "MITIGATING" {
		t.Errorf("alert status = %v, want MITIGATING", edits[3].Changes["status"])
	}
}

func TestSupplyChainExampleOntologyCompilesCleanly(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "examples", "supply-chain")
	files, diags := spec.LoadFS(os.DirFS(dir), dir)
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile errors: %v", cdiags)
	}
	if ont.APIName != "supply_chain" {
		t.Fatalf("apiName = %q, want supply_chain", ont.APIName)
	}
	for _, want := range []string{"Plant", "Warehouse", "Material", "InventoryPosition", "SupplyOrder", "Shipment", "SupplyAlert"} {
		if ont.ObjectTypes[want] == nil {
			t.Errorf("missing object type %s", want)
		}
	}
	if ont.FunctionTypes["assessDisruptionImpact"] == nil || ont.FunctionTypes["simulateNetworkResilience"] == nil {
		t.Errorf("expected supply chain FunctionTypes")
	}
	if ont.Automations["autoEscalateCriticalDisruption"] == nil {
		t.Errorf("expected autoEscalateCriticalDisruption automation")
	}
}
