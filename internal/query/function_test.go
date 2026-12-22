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
	"github.com/acme/ontology/internal/webhook/webhooktest"
	"github.com/acme/ontology/pkg/functionsdk"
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
      runtime: go_fn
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

	// Standalone Go function runtime using pkg/functionsdk (unified protocol with TypeScript/Python).
	goSDK := functionsdk.NewServer(functionsdk.Options{})
	goSDK.RegisterQuery("goSummary", "aircraft status summary", func(_ context.Context, req *functionsdk.Request) (any, error) {
		ac := req.Objects["aircraft"]
		return ac.PK + ":" + ac.Props["status"].(string), nil
	})
	goRuntimeSrv := httptest.NewServer(goSDK.Handler())
	defer goRuntimeSrv.Close()

	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      baseStore,
		Authz:      authz.AllowAll{},
		Scenarios:  scenarios,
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
		"go_fn": {
			Name:        "go_fn",
			URL:         goRuntimeSrv.URL,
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

func TestWebhooksOfFunctionsUseTheCredentialsOfTheOrganization(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	sdk := functionsdk.NewServer(functionsdk.Options{})
	sdk.RegisterQuery("forecast", "weather forecast via host proxy", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		if _, err := req.Reader.CallWebhook(ctx, "weather", nil); err != nil {
			return nil, err
		}
		return "ok", nil
	})
	rtSrv := httptest.NewServer(sdk.Handler())
	defer rtSrv.Close()

	for _, tc := range []struct{ org, ref, want string }{
		{"default", "env://WEATHER", "Bearer deployment"}, {"acme", "env://WEATHER", ""}, {"acme", "vault://weather", "Bearer acme"},
	} {
		sent = nil
		ont := &spec.CompiledOntology{APIName: "mro", Version: 1,
			Webhooks: map[string]*spec.Webhook{"weather": {Name: "weather", URL: srv.URL, Auth: spec.WebhookAuth{Type: "bearer", SecretRef: tc.ref}}},
			FunctionTypes: map[string]*spec.FunctionType{"forecast": {APIName: "forecast", Webhooks: []string{"weather"},
				Output: spec.FunctionOutput{Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}}, Function: spec.ActionFunction{Runtime: "go_fn", Ref: "forecast"}}}}
		whExec := webhook.NewExecutor(webhooktest.Secrets{Deployment: map[string]string{"env://WEATHER": "deployment"},
			Organizations: map[string]map[string]string{"acme": {"vault://weather": "acme"}}}, []string{"127.0.0.1"})
		cbs := action.NewFunctionCallbacks()
		cbs.Webhooks = whExec
		cbMux := http.NewServeMux()
		cbMux.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", cbs.Handler()))
		cbSrv := httptest.NewServer(cbMux)

		svc := &Service{
			Ontologies: fakeOnt{o: ont},
			Authz:      authz.AllowAll{},
			Webhooks:   whExec,
			Runtimes: map[string]*action.RemoteRuntime{
				"go_fn": {Name: "go_fn", URL: rtSrv.URL, CallbackURL: cbSrv.URL, Callbacks: cbs},
			},
		}
		_, err := svc.ExecuteFunction(context.Background(), Caller{ID: "ann", OrgID: tc.org}, "forecast", ExecuteFunctionRequest{})
		cbSrv.Close()
		if len(sent) > 1 || (len(sent) == 1) != (tc.want != "") || len(sent) == 1 && sent[0] != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s with %s: sent %q, %v; want %q", tc.org, tc.ref, sent, err, tc.want)
		}
	}
}
