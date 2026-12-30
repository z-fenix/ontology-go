package action

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func buildOrderSubgraphFixture(t *testing.T) (*Engine, *fakeCommitter, *fakeObjects) {
	t.Helper()
	files, ldiags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: procurement
  displayName: Procurement
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: poId
    titleProperty: vendor
    properties:
      poId: { type: string, required: true }
      vendor: { type: string }
      totalAmount: { type: double }
  - apiName: POLineItem
    primaryKey: lineId
    titleProperty: sku
    properties:
      lineId: { type: string, required: true }
      poId: { type: string }
      sku: { type: string }
      amount: { type: double }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: poHasLines
    from: { objectType: PurchaseOrder, apiName: lines, cardinality: MANY }
    to: { objectType: POLineItem, apiName: po, cardinality: ONE }
    foreignKey:
      on: POLineItem
      property: poId
`)},
		"actions.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: createPO
    displayName: Create PO
    parameters:
      poId: { type: string, required: true }
      vendor: { type: string, required: true }
      totalAmount: { type: double, required: true }
    rules:
      - createObject:
          objectType: PurchaseOrder
          set:
            poId: "{{poId}}"
            vendor: "{{vendor}}"
            totalAmount: "{{totalAmount}}"
  - apiName: addPOLine
    displayName: Add PO Line
    parameters:
      lineId: { type: string, required: true }
      poId: { type: string, required: true }
      sku: { type: string, required: true }
      amount: { type: double, required: true }
    rules:
      - createObject:
          objectType: POLineItem
          set:
            lineId: "{{lineId}}"
            poId: "{{poId}}"
            sku: "{{sku}}"
            amount: "{{amount}}"
`)},
	}, ".")
	if ldiags.HasErrors(false) {
		t.Fatalf("load procurement: %v", ldiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile procurement: %v", diags)
	}
	ont.Version = 1
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	c := &fakeCommitter{}
	e := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    objs,
		Committer:  batchCommitter{c},
	}
	return e, c, objs
}

func TestHeterogeneousApplyBatchResolvesStepPKReferences(t *testing.T) {
	e, c, _ := buildOrderSubgraphFixture(t)
	h := &Handler{Engine: e, Ontology: "procurement", Identity: func(*http.Request) (Actor, error) { return user, nil }}

	body := `{
  "atomic": true,
  "requests": [
    {
      "stepId": "root",
      "actionType": "createPO",
      "parameters": {"poId": "PO-9001", "vendor": "AeroParts Inc", "totalAmount": 1250.5}
    },
    {
      "stepId": "line_1",
      "actionType": "addPOLine",
      "parameters": {"lineId": "LN-1", "poId": "{{$batch.root}}", "sku": "BOLT-M8", "amount": 500.5}
    },
    {
      "stepId": "line_2",
      "actionType": "addPOLine",
      "parameters": {"lineId": "LN-2", "poId": "{{$batch.root.PurchaseOrder}}", "sku": "VALVE-A1", "amount": 750.0}
    }
  ]
}`
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/procurement/actions/applyBatch", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("applyBatch status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(c.commits) != 3 {
		t.Fatalf("expected 3 atomic commits, got %d", len(c.commits))
	}
	line1Props := c.commits[1].Edits[0].Changes
	line2Props := c.commits[2].Edits[0].Changes
	if line1Props["poId"] != "PO-9001" || line2Props["poId"] != "PO-9001" {
		t.Fatalf("expected resolved poId=PO-9001 on both child lines, got line1=%v line2=%v", line1Props["poId"], line2Props["poId"])
	}

	var resp struct {
		Atomic  bool `json:"atomic"`
		Results []struct {
			Status            string `json:"status"`
			StepID            string `json:"stepId"`
			ActionType        string `json:"actionType"`
			CreatedPrimaryKey string `json:"createdPrimaryKey"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.Atomic || len(resp.Results) != 3 || resp.Results[0].CreatedPrimaryKey != "PO-9001" ||
		resp.Results[1].CreatedPrimaryKey != "LN-1" || resp.Results[2].CreatedPrimaryKey != "LN-2" {
		t.Fatalf("unexpected applyBatch response: %+v", resp)
	}
}

func TestHeterogeneousApplyBatchRejectsInvalidDuplicateAndUnresolvedStepRefs(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name:     "invalid stepId",
			body:     `{"atomic":true,"requests":[{"stepId":"123-bad","actionType":"createPO","parameters":{"poId":"PO-1","vendor":"V","totalAmount":10}}]}`,
			wantCode: "INVALID_BATCH_STEP_ID",
		},
		{
			name: "duplicate stepId",
			body: `{"atomic":true,"requests":[
				{"stepId":"root","actionType":"createPO","parameters":{"poId":"PO-1","vendor":"V","totalAmount":10}},
				{"stepId":"root","actionType":"createPO","parameters":{"poId":"PO-2","vendor":"V","totalAmount":20}}
			]}`,
			wantCode: "DUPLICATE_BATCH_STEP_ID",
		},
		{
			name: "forward unresolved step reference",
			body: `{"atomic":true,"requests":[
				{"stepId":"line_1","actionType":"addPOLine","parameters":{"lineId":"LN-1","poId":"{{$batch.future_root}}","sku":"S","amount":5}}
			]}`,
			wantCode: "UNRESOLVED_BATCH_STEP_REF",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, c, _ := buildOrderSubgraphFixture(t)
			h := &Handler{Engine: e, Ontology: "procurement", Identity: func(*http.Request) (Actor, error) { return user, nil }}
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/procurement/actions/applyBatch", strings.NewReader(tc.body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
			}
			var got struct {
				ErrorCode string `json:"errorCode"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &got)
			if got.ErrorCode != tc.wantCode {
				t.Fatalf("errorCode = %q, want %q (body=%s)", got.ErrorCode, tc.wantCode, rec.Body.String())
			}
			if len(c.commits) != 0 {
				t.Fatalf("expected 0 commits on rejected batch, got %d", len(c.commits))
			}
		})
	}
}
