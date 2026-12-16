package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestSupplyChainExampleOntologyCompilesCleanly(t *testing.T) {
	dir := filepath.Join("..")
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

func TestSupplyChainFunctionsRuntimeHandlers(t *testing.T) {
	objs := map[string]*functionsdk.Object{
		"Warehouse:WH-SG": {Type: "Warehouse", PK: "WH-SG", Version: 1, Props: map[string]any{"region": "APAC", "city": "Singapore", "location": map[string]any{"lat": 1.3521, "lon": 103.8198}}},
		"Plant:PLT-SZ":    {Type: "Plant", PK: "PLT-SZ", Version: 1, Props: map[string]any{"city": "Shenzhen"}},
	}
	lists := map[string][]*functionsdk.Object{
		"SupplyAlert": {{Type: "SupplyAlert", PK: "ALT-1001", Version: 1, Props: map[string]any{"orderId": "ORD-8801", "status": "OPEN"}}},
	}

	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/get":
			var q struct {
				Type string `json:"type"`
				PK   string `json:"pk"`
			}
			_ = json.NewDecoder(r.Body).Decode(&q)
			if o, ok := objs[q.Type+":"+q.PK]; ok {
				_ = json.NewEncoder(w).Encode(o)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/find":
			var q struct {
				Type string `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&q)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": lists[q.Type]})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cbSrv.Close()

	rt := functionsdk.NewServer(functionsdk.Options{HTTPClient: cbSrv.Client()})
	registerHandlers(rt)
	rtSrv := httptest.NewServer(rt.Handler())
	defer rtSrv.Close()

	post := func(ref string, body map[string]any) (int, map[string]any) {
		body["reader"] = map[string]any{"url": cbSrv.URL}
		b, _ := json.Marshal(body)
		resp, err := http.Post(rtSrv.URL+"/functions/"+ref, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatalf("invoke %s: %v", ref, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		dec := json.NewDecoder(resp.Body)
		dec.UseNumber()
		_ = dec.Decode(&out)
		return resp.StatusCode, out
	}

	// 1. reallocateWarehouseStock produces 4 atomic edits.
	code, res := post("reallocateWarehouseStock", map[string]any{
		"kind":   "action",
		"params": map[string]any{"quantity": 1800, "carrierName": "DHL Air", "note": "Typhoon bypass"},
		"objects": map[string]any{
			"sourcePosition": map[string]any{
				"type": "InventoryPosition", "pk": "INV-SG-MCU", "version": 1,
				"props": map[string]any{"warehouseId": "WH-SG", "materialId": "MAT-MCU-7NM", "onHandQty": 4800, "allocatedQty": 1200},
			},
			"order": map[string]any{
				"type": "SupplyOrder", "pk": "ORD-8801", "version": 1,
				"props": map[string]any{"plantId": "PLT-SZ", "materialId": "MAT-MCU-7NM", "shortageRiskScore": 92},
			},
		},
	})
	if code != 200 {
		t.Fatalf("reallocateWarehouseStock status=%d body=%v", code, res)
	}
	edits := res["edits"].([]any)
	if len(edits) != 4 {
		t.Fatalf("expected 4 atomic edits, got %d", len(edits))
	}
	if edits[0].(map[string]any)["changes"].(map[string]any)["allocatedQty"].(json.Number).String() != "3000" {
		t.Fatalf("allocatedQty want 3000, got %v", edits[0])
	}
	if edits[2].(map[string]any)["op"] != "CREATE" || edits[2].(map[string]any)["type"] != "Shipment" {
		t.Fatalf("expected CREATE Shipment, got %v", edits[2])
	}

	// 2. assessDisruptionImpact query function.
	code, res = post("assessDisruptionImpact", map[string]any{
		"kind":   "query",
		"params": map[string]any{"expediteMode": "AIR_FREIGHT"},
		"objects": map[string]any{
			"alert": map[string]any{
				"type": "SupplyAlert", "pk": "ALT-1001", "version": 1,
				"props": map[string]any{
					"severity": "CRITICAL", "status": "OPEN", "materialId": "MAT-MCU-7NM",
					"orderId": "ORD-8801", "shipmentId": "SHP-9001",
					"impactSummary": map[string]any{"revenueAtRiskUsd": 1985000.0, "delayedUnits": 1800, "delayHours": 68},
				},
			},
		},
	})
	if code != 200 {
		t.Fatalf("assessDisruptionImpact status=%d body=%v", code, res)
	}
	out := res["output"].(map[string]any)
	if out["riskScore"].(json.Number).String() != "88" {
		t.Fatalf("riskScore = %v, want 88", out["riskScore"])
	}

	// 3. simulateNetworkResilience query function.
	code, res = post("simulateNetworkResilience", map[string]any{
		"kind":   "query",
		"params": map[string]any{"region": "apac"},
	})
	if code != 200 {
		t.Fatalf("simulateNetworkResilience status=%d body=%v", code, res)
	}
	out = res["output"].(map[string]any)
	if out["region"] != "APAC" {
		t.Fatalf("region = %v, want APAC", out["region"])
	}
}
