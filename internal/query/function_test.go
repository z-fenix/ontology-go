package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

func TestExecuteFunctionTypeWebhookAllowlistAndScenarioOSDKProxy(t *testing.T) {
	// External weather API mock.
	weatherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		station := r.URL.Query().Get("station")
		_ = json.NewEncoder(w).Encode(map[string]any{"station": station, "delayMin": 25})
	}))
	defer weatherSrv.Close()

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: weatherApi
    method: GET
    url: "` + weatherSrv.URL + `/v1/forecast"
    auth: { type: none }
  - name: secretBillingApi
    method: POST
    url: "` + weatherSrv.URL + `/v1/billing"
    auth: { type: none }
`)},
		"aircraft.yaml": {Data: []byte(`
objectType:
  apiName: Aircraft
  primaryKey: tailNumber
  titleProperty: tailNumber
  properties:
    tailNumber: { type: string, required: true }
    status: { type: string, required: true }
    secretNote: { type: string, sensitivity: RESTRICTED }
`)},
		"functions.yaml": {Data: []byte(`
functionTypes:
  - apiName: estimateTurnaround
    webhooks: [weatherApi]
    ai: { exposeToAgents: true }
    parameters:
      aircraft: { type: "objectRef<Aircraft>", required: true }
      fleet: { type: "objectSet<Aircraft>", required: true }
      options:
        type: struct
        fields:
          station: { type: string, required: true }
    output:
      type: struct
      fields:
        tailNumber: { type: string, required: true }
        aircraftStatus: { type: string, required: true }
        fleetCount: { type: integer, required: true }
        delayMinutes: { type: integer, required: true }
        secretRedacted: { type: boolean, required: true }
    function:
      runtime: typescript
      ref: estimateTurnaround
  - apiName: goSummary
    parameters:
      aircraft: { type: "objectRef<Aircraft>", required: true }
    output:
      type: string
    function:
      runtime: in_process
      ref: goSummary
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1

	baseStore := &fakeStore{objs: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-101"}, RID: "ri.object.1", Version: 1,
			Props: map[string]any{"tailNumber": "B-101", "status": "ACTIVE", "secretNote": "classified"}},
		{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-102"}, RID: "ri.object.2", Version: 1,
			Props: map[string]any{"tailNumber": "B-102", "status": "ACTIVE", "secretNote": "classified-2"}},
	}}
	scenarios := objstore.NewMemScenarioStore()
	ctx := context.Background()
	scMeta, err := scenarios.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology: "mro", BaseOntologyVer: 1, Name: "Grounding Sim", CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inside the scenario: B-101 status -> GROUNDED, and B-103 is CREATED!
	_, err = scenarios.AppendScenarioAction(ctx, "mro", scMeta.ScenarioID,
		objstore.ScenarioActionEntry{ActionRID: "ri.action-run.s1", ActionType: "sim", ActorID: "alice"},
		[]objstore.ScenarioObjectOverlay{
			{ObjectType: "Aircraft", ObjectPK: "B-101", BaseVersion: 1, SimVersion: 2, Op: objstore.OpModify,
				PropsDelta: map[string]any{"status": "GROUNDED"},
				FullProps:  map[string]any{"tailNumber": "B-101", "status": "GROUNDED", "secretNote": "classified"}},
			{ObjectType: "Aircraft", ObjectPK: "B-103", BaseVersion: 0, SimVersion: 1, Op: objstore.OpCreate,
				PropsDelta: map[string]any{"status": "ACTIVE"},
				FullProps:  map[string]any{"tailNumber": "B-103", "status": "ACTIVE"}},
		}, nil)
	if err != nil {
		t.Fatal(err)
	}

	callbacks := action.NewFunctionCallbacks()
	webhookExec := webhook.NewExecutor(webhook.Secrets{}, []string{"127.0.0.1", "localhost"})
	callbacks.Webhooks = webhookExec

	// Simulated out-of-process TypeScript runtime testing:
	// 1. Redaction on ctx.objects.aircraft (secretNote MUST be nil!)
	// 2. Undeclared webhook ("secretBillingApi") MUST fail with 403 WEBHOOK_NOT_DECLARED
	// 3. Declared webhook ("weatherApi") MUST succeed with 200
	// 4. Write path on OSDK proxy ("/actions/x/apply") MUST fail with 403 OSDK_WRITE_FORBIDDEN
	// 5. Read query on OSDK proxy ("/objects/Aircraft/aggregate") MUST reflect X-Onto-Scenario overlay (3 aircraft instead of 2!)
	tsRuntimeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var inv map[string]any
		_ = json.NewDecoder(r.Body).Decode(&inv)
		reader := inv["reader"].(map[string]any)
		cbURL := reader["url"].(string)
		osdkURL := reader["osdkUrl"].(string)

		ac := inv["objects"].(map[string]any)["aircraft"].(map[string]any)
		acProps := ac["props"].(map[string]any)
		secretRedacted := acProps["secretNote"] == nil

		// Undeclared webhook -> 403
		unauthResp, err := http.Post(cbURL+"/webhooks/secretBillingApi", "application/json", bytes.NewReader([]byte(`{}`)))
		if err != nil {
			t.Errorf("unauth webhook call err: %v", err)
		}
		defer unauthResp.Body.Close()
		if unauthResp.StatusCode != http.StatusForbidden {
			t.Errorf("undeclared webhook status = %d, want 403", unauthResp.StatusCode)
		}

		// Declared webhook -> 200
		opts := inv["params"].(map[string]any)["options"].(map[string]any)
		wBody, _ := json.Marshal(map[string]any{"query": map[string]string{"station": opts["station"].(string)}})
		okResp, err := http.Post(cbURL+"/webhooks/weatherApi", "application/json", bytes.NewReader(wBody))
		if err != nil {
			t.Errorf("declared webhook call err: %v", err)
		}
		defer okResp.Body.Close()
		var wOut map[string]any
		_ = json.NewDecoder(okResp.Body).Decode(&wOut)
		delayMin := int(wOut["json"].(map[string]any)["delayMin"].(float64))

		// Mutating OSDK path -> 403
		mutResp, err := http.Post(osdkURL+"/api/v1/ontologies/mro/actions/hack/apply", "application/json", bytes.NewReader([]byte(`{}`)))
		if err != nil {
			t.Errorf("osdk write guard err: %v", err)
		}
		defer mutResp.Body.Close()
		if mutResp.StatusCode != http.StatusForbidden {
			t.Errorf("osdk write guard status = %d, want 403", mutResp.StatusCode)
		}

		// Read-only OSDK query -> sees Scenario overlay (3 aircraft)!
		searchResp, err := http.Post(osdkURL+"/api/v1/ontologies/mro/objects/Aircraft/search", "application/json", bytes.NewReader([]byte(`{}`)))
		if err != nil {
			t.Errorf("osdk search err: %v", err)
		}
		defer searchResp.Body.Close()
		var page map[string]any
		_ = json.NewDecoder(searchResp.Body).Decode(&page)
		fleetCount := len(page["data"].([]any))

		_ = json.NewEncoder(w).Encode(map[string]any{
			"output": map[string]any{
				"tailNumber":     ac["pk"],
				"aircraftStatus": acProps["status"],
				"fleetCount":     fleetCount,
				"delayMinutes":   delayMin,
				"secretRedacted": secretRedacted,
			},
		})
	}))
	defer tsRuntimeSrv.Close()

	// No ontology can name this runtime; the registry is for functions built into a service.
	ont.FunctionTypes["goSummary"].Function.Runtime = "go"
	goFns := NewQueryFunctionRegistry()
	goFns.Register("goSummary", func(_ context.Context, in QueryFuncInput) (any, error) {
		ac := in.Objects["aircraft"]
		return ac.Ref.PK + ":" + ac.Props["status"].(string), nil
	})

	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      baseStore,
		Authz:      authz.AllowAll{},
		Scenarios:  scenarios,
		Functions:  goFns,
		Webhooks:   webhookExec,
	}
	h := &Handler{Service: svc, Ontology: "mro", Auth: auth.HeaderAuthenticator{}}
	h.ConfigureOSDKCallbacks(callbacks)

	mux := http.NewServeMux()
	mux.Handle("/", h.Routes())
	mux.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", callbacks.Handler()))
	hostSrv := httptest.NewServer(mux)
	defer hostSrv.Close()

	svc.Runtimes = map[string]*action.RemoteRuntime{
		"typescript": {
			Name:        "typescript",
			URL:         tsRuntimeSrv.URL,
			CallbackURL: hostSrv.URL,
			Callbacks:   callbacks,
		},
	}

	// 1. Execute remote TS FunctionType WITH X-Onto-Scenario:
	reqBody, _ := json.Marshal(map[string]any{
		"parameters": map[string]any{
			"aircraft": "B-101",
			"fleet":    map[string]any{"base": map[string]any{"objectType": "Aircraft"}},
			"options":  map[string]any{"station": "SIN"},
		},
	})
	req, _ := http.NewRequest(http.MethodPost, hostSrv.URL+"/api/v1/ontologies/mro/functions/estimateTurnaround/execute", bytes.NewReader(reqBody))
	req.Header.Set("X-Actor", "alice")
	req.Header.Set(ScenarioHeader, scMeta.ScenarioID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var res map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("execute estimateTurnaround status = %d, body = %v", resp.StatusCode, res)
	}
	out := res["output"].(map[string]any)
	if out["aircraftStatus"] != "GROUNDED" || out["fleetCount"] != float64(3) || out["delayMinutes"] != float64(25) || out["secretRedacted"] != true {
		t.Fatalf("unexpected function output: %v", out)
	}

	// 2. Execute Go FunctionType WITHOUT X-Onto-Scenario -> sees baseline ACTIVE status!
	goBody, _ := json.Marshal(map[string]any{"parameters": map[string]any{"aircraft": "B-101"}})
	goReq, _ := http.NewRequest(http.MethodPost, hostSrv.URL+"/api/v1/ontologies/mro/functions/goSummary/execute", bytes.NewReader(goBody))
	goReq.Header.Set("X-Actor", "alice")
	goResp, err := http.DefaultClient.Do(goReq)
	if err != nil {
		t.Fatal(err)
	}
	defer goResp.Body.Close()
	var goRes map[string]any
	_ = json.NewDecoder(goResp.Body).Decode(&goRes)
	if goResp.StatusCode != http.StatusOK || goRes["output"] != "B-101:ACTIVE" {
		t.Fatalf("goSummary = %d (%v), want B-101:ACTIVE", goResp.StatusCode, goRes)
	}
}
