package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestProposeEntityMergesStagesScenarioPendingApprovalWithoutTouchingBaseline(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mdm_auto\n  displayName: MDM Auto\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      email: { type: string }
    entityResolution:
      enabled: true
      threshold: 0.6
      autoProposeThreshold: 0.85
      matchFields:
        - property: name
          weight: 1.0
          matcher: trigram
      survivorship:
        defaultStrategy: NON_NULL
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load mdm_auto ontology: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile mdm_auto ontology: %v", cd)
	}
	ont.Version = 1

	sup2 := &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "Supplier", PK: "SUP-2"},
		Version: 1,
		Props:   map[string]any{"id": "SUP-2", "name": "Acme Aviation Parts Ltd", "email": "ops@acme.aero"},
	}
	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:     objstore.ObjectRef{Type: "Supplier", PK: "SUP-1"},
				Version: 1,
				Props:   map[string]any{"id": "SUP-1", "name": "Acme Aviation Parts Ltd", "email": nil},
			},
			sup2,
			{
				Ref:     objstore.ObjectRef{Type: "Supplier", PK: "SUP-3"},
				Version: 1,
				Props:   map[string]any{"id": "SUP-3", "name": "Completely Unrelated Vendor", "email": "other@vendor.test"},
			},
		},
	}

	scenarios := objstore.NewMemScenarioStore()
	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Scenarios:  scenarios,
	}
	h := &Handler{
		Service:  svc,
		Ontology: "mdm_auto",
		Auth:     auth.HeaderAuthenticator{},
	}

	// 1. Lowering minScore below configured autoProposeThreshold (0.85) must be rejected with 400.
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mdm_auto/objects/Supplier/duplicates/propose-merges",
		bytes.NewBufferString(`{"minScore":0.65}`))
	badReq.Header.Set("X-Actor", "alice")
	badRec := httptest.NewRecorder()
	h.Routes().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for minScore < autoProposeThreshold, got %d body=%s", badRec.Code, badRec.Body.String())
	}

	// 2. Valid auto-propose stages SUP-1/SUP-2 into a new PENDING_APPROVAL CoW Scenario and keeps baseline intact.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mdm_auto/objects/Supplier/duplicates/propose-merges",
		bytes.NewBufferString(`{"reason":"Nightly high-confidence supplier dedup"}`))
	req.Header.Set("X-Actor", "alice")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d body=%s", rec.Code, rec.Body.String())
	}
	var out ProposeEntityMergesResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.StagedPairs != 1 || out.ScenarioID == "" || out.ScenarioStatus != objstore.ScenarioPendingApproval {
		t.Fatalf("unexpected proposal result: %+v", out)
	}
	if out.Pairs[0].TargetPK != "SUP-1" || out.Pairs[0].SourcePK != "SUP-2" {
		t.Fatalf("unexpected pair: %+v", out.Pairs[0])
	}
	if out.Pairs[0].FieldResolutions["email"] != "ops@acme.aero" {
		t.Fatalf("expected NON_NULL survivorship to resolve email=ops@acme.aero, got %+v", out.Pairs[0].FieldResolutions)
	}

	// Verify Scenario contains staged merge step with RequiresApproval=true and baseline SUP-2 is still untouched!
	scRec, err := scenarios.GetScenario(context.Background(), "mdm_auto", out.ScenarioID)
	if err != nil {
		t.Fatalf("GetScenario: %v", err)
	}
	if scRec.Meta.Status != objstore.ScenarioPendingApproval || len(scRec.Actions) != 1 {
		t.Fatalf("unexpected scenario record: meta=%+v actions=%d", scRec.Meta, len(scRec.Actions))
	}
	if scRec.Actions[0].RequiresApproval == nil || !*scRec.Actions[0].RequiresApproval {
		t.Fatalf("staged MDM merge must require approval: %+v", scRec.Actions[0])
	}
	if scRec.Overlay.Objects["Supplier"]["SUP-2"].Deleted != true {
		t.Fatalf("expected SUP-2 deleted in scenario overlay: %+v", scRec.Overlay.Objects["Supplier"]["SUP-2"])
	}
	if sup2.Deleted {
		t.Fatalf("baseline SUP-2 must NOT be mutated before approval!")
	}
}
