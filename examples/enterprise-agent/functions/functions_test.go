package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestEnterpriseAgentFunctionsRuntimeInvariants(t *testing.T) {
	// 1. Validate ontology compiles cleanly with all pluggable runtime declarations.
	dir := filepath.Join("..")
	files, diags := spec.LoadFS(os.DirFS(dir), dir)
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile errors: %v", cdiags)
	}
	if ont.APIName != "enterprise_agent" {
		t.Fatalf("apiName = %q, want enterprise_agent", ont.APIName)
	}
	ke := ont.ObjectTypes["KnowledgeEntry"]
	if ke == nil || ke.Properties["sourceAttachmentId"].VisibleToRelation != "can_view_source" {
		t.Fatalf("P02 KnowledgeEntry.sourceAttachmentId must bind visibleToRelation=can_view_source")
	}

	// 2. Stand up mock platform reader/OSDK callback server + enterprise_fn runtime server.
	objs := map[string]*functionsdk.Object{
		"ReconciliationRule:RULE-FIN-STD-V1": {
			Type: "ReconciliationRule", PK: "RULE-FIN-STD-V1", Version: 1,
			Props: map[string]any{"status": "PUBLISHED", "versionNumber": int64(2)},
		},
		"ReconciliationItem:REC-M": {
			Type: "ReconciliationItem", PK: "REC-M", Version: 1,
			Props: map[string]any{"taskId": "TASK-FIN-202611", "batchNo": "P003", "conclusion": "MATCHED", "reviewStatus": "CONFIRMED"},
		},
		"ReconciliationItem:REC-D": {
			Type: "ReconciliationItem", PK: "REC-D", Version: 1,
			Props: map[string]any{"taskId": "TASK-FIN-202611", "batchNo": "P001", "conclusion": "QTY_DIFF", "reviewStatus": "PENDING"},
		},
		"ReconciliationItem:REC-U": {
			Type: "ReconciliationItem", PK: "REC-U", Version: 1,
			Props: map[string]any{"taskId": "TASK-FIN-202611", "batchNo": "P005", "conclusion": "UNABLE_TO_RECONCILE", "reviewStatus": "PENDING"},
		},
	}
	lists := map[string][]*functionsdk.Object{
		"ReconciliationItem": {objs["ReconciliationItem:REC-M"], objs["ReconciliationItem:REC-U"]},
		"QuestionItem": {
			{Type: "QuestionItem", PK: "QIT-001", Version: 1, Props: map[string]any{"taskId": "TASK-QST-202612", "matchedEntryId": "KE-001", "reviewStatus": "CONFIRMED"}},
			{Type: "QuestionItem", PK: "QIT-006", Version: 1, Props: map[string]any{"taskId": "TASK-QST-202612", "matchedEntryId": "KE-006", "reviewStatus": "CONFIRMED"}},
		},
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

	invoke := func(ref string, body map[string]any) (int, map[string]any) {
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

	// T09: CopyWorkbenchTask strips sourceAttachmentId & lockedBy and re-verifies published rule version.
	srcTask := map[string]any{
		"type": "WorkbenchTask", "pk": "TASK-FIN-202611", "version": 1,
		"props": map[string]any{
			"title": "11月核对", "appId": "APP-FIN-RECON", "taskType": "FINANCE_RECON",
			"period": "2026-11", "ruleId": "RULE-FIN-STD-V1", "ruleVersion": 1,
			"reviewerId": "reviewer_chen", "sourceAttachmentId": "att-secret", "lockedBy": "reviewer_chen",
		},
	}
	code, res := invoke("copyWorkbenchTask", map[string]any{
		"actor":   map[string]any{"id": "finance_zhang"},
		"params":  map[string]any{"newTitle": "12月核对", "newPeriod": "2026-12"},
		"objects": map[string]any{"sourceTask": srcTask},
	})
	if code != 200 {
		t.Fatalf("copyWorkbenchTask status=%d body=%v", code, res)
	}
	edits := res["edits"].([]any)
	ch := edits[0].(map[string]any)["changes"].(map[string]any)
	if _, leaked := ch["sourceAttachmentId"]; leaked {
		t.Fatalf("T09 copy must NOT copy sourceAttachmentId")
	}
	if _, leaked := ch["lockedBy"]; leaked {
		t.Fatalf("T09 copy must NOT copy lockedBy")
	}
	if ch["ruleVersion"].(json.Number).String() != "2" {
		t.Fatalf("T09 ruleVersion = %v, want 2", ch["ruleVersion"])
	}

	// T09: Late transition MUST NOT overwrite CANCELLED task.
	code, _ = invoke("transitionTaskState", map[string]any{
		"actor":   map[string]any{"id": "finance_zhang"},
		"params":  map[string]any{"operation": "READY_FOR_REVIEW"},
		"objects": map[string]any{"task": map[string]any{"type": "WorkbenchTask", "pk": "TASK-C", "version": 2, "props": map[string]any{"status": "CANCELLED"}}},
	})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("T09 expected 422 on CANCELLED task, got %d", code)
	}

	// T10: BatchConfirmItems confirms ONLY MATCHED items.
	code, res = invoke("batchConfirmItems", map[string]any{
		"actor":   map[string]any{"id": "reviewer_chen"},
		"params":  map[string]any{"itemIds": "REC-M,REC-D,REC-U"},
		"objects": map[string]any{"task": srcTask},
	})
	if code != 200 {
		t.Fatalf("batchConfirmItems status=%d body=%v", code, res)
	}
	bEdits := res["edits"].([]any)
	if len(bEdits) != 1 || bEdits[0].(map[string]any)["pk"] != "REC-M" {
		t.Fatalf("T10 expected ONLY REC-M confirmed, got %v", bEdits)
	}

	// R04/R05: Non-reviewer blocked from OFFICIAL delivery with HTTP 403 (zero username backdoors).
	code, res = invoke("finalizeTaskDelivery", map[string]any{
		"actor":   map[string]any{"id": "finance_zhang", "groups": []string{"finance"}},
		"params":  map[string]any{"deliveryKind": "OFFICIAL", "fileName": "report.xlsx"},
		"objects": map[string]any{"task": srcTask},
	})
	if code != http.StatusForbidden || res["errorCode"] != "OFFICIAL_DELIVERY_REVIEWER_ONLY" {
		t.Fatalf("R04 expected 403 OFFICIAL_DELIVERY_REVIEWER_ONLY, got %d %v", code, res)
	}

	// T10: Authorized reviewer still blocked from OFFICIAL delivery when unresolved gaps exist.
	code, res = invoke("finalizeTaskDelivery", map[string]any{
		"actor":   map[string]any{"id": "reviewer_chen", "groups": []string{"approvers"}},
		"params":  map[string]any{"deliveryKind": "OFFICIAL", "fileName": "report.xlsx"},
		"objects": map[string]any{"task": srcTask},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(res["message"].(string), "拦截") {
		t.Fatalf("T10 expected 422 gap block, got %d %v", code, res)
	}

	// P01: Proposer cannot self-approve KnowledgeProposal (zero hardcoded "alice" exemption).
	code, res = invoke("reviewKnowledgeProposal", map[string]any{
		"actor":  map[string]any{"id": "alice"},
		"params": map[string]any{"decision": "APPROVED", "reviewComment": "self"},
		"objects": map[string]any{
			"proposal": map[string]any{"type": "KnowledgeProposal", "pk": "PROP-1", "version": 1, "props": map[string]any{"proposerId": "alice"}},
		},
	})
	if code != http.StatusForbidden {
		t.Fatalf("P01 expected 403 self-approval block even for alice, got %d %v", code, res)
	}

	// T16: ImpactRecheckTask invalidates ONLY items citing updated entry KE-001.
	code, res = invoke("impactRecheckTask", map[string]any{
		"actor":  map[string]any{"id": "sales_li"},
		"params": map[string]any{"triggerKind": "KNOWLEDGE_UPDATED", "changedEntryId": "KE-001"},
		"objects": map[string]any{
			"task": map[string]any{"type": "WorkbenchTask", "pk": "TASK-QST-202612", "version": 1, "props": map[string]any{"taskType": "QUESTIONNAIRE"}},
		},
	})
	if code != 200 {
		t.Fatalf("impactRecheckTask status=%d body=%v", code, res)
	}
	rEdits := res["edits"].([]any)
	if len(rEdits) != 2 || rEdits[0].(map[string]any)["pk"] != "QIT-001" {
		t.Fatalf("T16 expected only QIT-001 invalidated + task updated, got %v", rEdits)
	}
}
