package functions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestEnterpriseAgentOntologyCompilesAndEnforcesInvariants(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "examples", "enterprise-agent")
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

	// T09: CopyWorkbenchTask strips files & signatures, re-verifies published rule
	srcTask := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "WorkbenchTask", PK: "TASK-FIN-202611"}, Version: 1,
		Props: map[string]any{
			"title": "11月核对", "appId": "APP-FIN-RECON", "taskType": "FINANCE_RECON",
			"period": "2026-11", "ruleId": "RULE-FIN-STD-V1", "ruleVersion": int64(1),
			"sourceAttachmentId": "att-secret", "lockedBy": "reviewer_chen",
		},
	}
	ruleObj := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "ReconciliationRule", PK: "RULE-FIN-STD-V1"}, Version: 1,
		Props: map[string]any{"status": "PUBLISHED", "versionNumber": int64(2)},
	}
	edits, err := CopyWorkbenchTask(context.Background(), action.FuncInput{
		Actor:   action.Actor{ID: "finance_zhang"},
		Params:  map[string]any{"newTitle": "12月核对", "newPeriod": "2026-12"},
		Objects: map[string]*objstore.Object{"sourceTask": srcTask},
		Reader:  stubReader{objs: map[objstore.ObjectRef]*objstore.Object{ruleObj.Ref: ruleObj}},
	})
	if err != nil {
		t.Fatalf("CopyWorkbenchTask: %v", err)
	}
	if _, leaked := edits[0].Changes["sourceAttachmentId"]; leaked {
		t.Fatalf("T09 copy must NOT copy sourceAttachmentId")
	}
	if _, leaked := edits[0].Changes["lockedBy"]; leaked {
		t.Fatalf("T09 copy must NOT copy reviewer signature lockedBy")
	}
	if edits[0].Changes["ruleVersion"] != int64(2) {
		t.Fatalf("T09 copy must re-verify and pick latest published ruleVersion=2, got %v", edits[0].Changes["ruleVersion"])
	}

	// T09: Late transition MUST NOT overwrite CANCELLED task
	cancelledTask := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "WorkbenchTask", PK: "TASK-C"}, Version: 2,
		Props: map[string]any{"status": "CANCELLED"},
	}
	if _, err := TransitionTaskState(context.Background(), action.FuncInput{
		Actor: action.Actor{ID: "finance_zhang"}, Params: map[string]any{"operation": "READY_FOR_REVIEW"},
		Objects: map[string]*objstore.Object{"task": cancelledTask},
	}); err == nil {
		t.Fatalf("T09 expected error when late result tries to overwrite CANCELLED task")
	}

	// T10: BatchConfirmItems rejects QTY_DIFF and UNABLE_TO_RECONCILE, only confirms MATCHED
	matched := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "ReconciliationItem", PK: "REC-M"}, Version: 1,
		Props: map[string]any{"taskId": "TASK-FIN-202611", "batchNo": "P003", "conclusion": "MATCHED"},
	}
	diffItem := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "ReconciliationItem", PK: "REC-D"}, Version: 1,
		Props: map[string]any{"taskId": "TASK-FIN-202611", "batchNo": "P001", "conclusion": "QTY_DIFF"},
	}
	unableItem := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "ReconciliationItem", PK: "REC-U"}, Version: 1,
		Props: map[string]any{"taskId": "TASK-FIN-202611", "batchNo": "P005", "conclusion": "UNABLE_TO_RECONCILE"},
	}
	bEdits, err := BatchConfirmItems(context.Background(), action.FuncInput{
		Actor:   action.Actor{ID: "reviewer_chen"},
		Params:  map[string]any{"itemIds": "REC-M,REC-D,REC-U"},
		Objects: map[string]*objstore.Object{"task": srcTask},
		Reader:  stubReader{objs: map[objstore.ObjectRef]*objstore.Object{matched.Ref: matched, diffItem.Ref: diffItem, unableItem.Ref: unableItem}},
	})
	if err != nil {
		t.Fatalf("BatchConfirmItems: %v", err)
	}
	if len(bEdits) != 1 || bEdits[0].Ref.PK != "REC-M" {
		t.Fatalf("T10 expected ONLY REC-M confirmed, got %+v", bEdits)
	}

	// T10: Official delivery blocked when unresolved gaps exist without approved exception
	if _, err := FinalizeTaskDelivery(context.Background(), action.FuncInput{
		Actor:   action.Actor{ID: "reviewer_chen"},
		Params:  map[string]any{"deliveryKind": "OFFICIAL", "fileName": "report.xlsx"},
		Objects: map[string]*objstore.Object{"task": srcTask},
		Reader:  stubReader{list: map[string][]*objstore.Object{"ReconciliationItem": {matched, unableItem}}},
	}); err == nil || !strings.Contains(err.Error(), "拦截") {
		t.Fatalf("T10 expected OFFICIAL delivery block with unconfirmed/unable gaps, got err=%v", err)
	}

	// T16: ImpactRecheckTask invalidates ONLY items citing updated entry KE-001, preserving unrelated items
	qTask := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "WorkbenchTask", PK: "TASK-QST-202612"}, Version: 1,
		Props: map[string]any{"taskType": "QUESTIONNAIRE"},
	}
	qAffected := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "QuestionItem", PK: "QIT-001"}, Version: 1,
		Props: map[string]any{"taskId": "TASK-QST-202612", "matchedEntryId": "KE-001", "reviewStatus": "CONFIRMED"},
	}
	qUnaffected := &objstore.Object{
		Ref: objstore.ObjectRef{Type: "QuestionItem", PK: "QIT-006"}, Version: 1,
		Props: map[string]any{"taskId": "TASK-QST-202612", "matchedEntryId": "KE-006", "reviewStatus": "CONFIRMED"},
	}
	rEdits, err := ImpactRecheckTask(context.Background(), action.FuncInput{
		Actor:   action.Actor{ID: "sales_li"},
		Params:  map[string]any{"triggerKind": "KNOWLEDGE_UPDATED", "changedEntryId": "KE-001"},
		Objects: map[string]*objstore.Object{"task": qTask},
		Reader:  stubReader{list: map[string][]*objstore.Object{"QuestionItem": {qAffected, qUnaffected}}},
	})
	if err != nil {
		t.Fatalf("ImpactRecheckTask: %v", err)
	}
	if len(rEdits) != 2 || rEdits[0].Ref.PK != "QIT-001" || rEdits[0].Changes["reviewStatus"] != "NEEDS_RECHECK" {
		t.Fatalf("T16 expected only QIT-001 invalidated + task updated, got %+v", rEdits)
	}
}
