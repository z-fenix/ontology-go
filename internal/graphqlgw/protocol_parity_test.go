package graphqlgw

import (
	"testing"
)

func TestGraphQLProtocolParityMediaViewsAndScheduledActions(t *testing.T) {
	_, fb, url := newGateway(t, Limits{})

	// 1. mediaReference metadata query
	r1 := do(t, url, `query {
		mediaReference(objectType: "WorkOrder", pk: "WO-1", property: "manualRef") {
			objectType pk property contentUrl
			reference { mediaSet documentId filename contentType sizeBytes }
		}
	}`, nil)
	if r1.Status != 200 || len(r1.Errors) > 0 {
		t.Fatalf("mediaReference query failed: status=%d errs=%+v", r1.Status, r1.Errors)
	}
	mr := r1.Data["mediaReference"].(map[string]any)
	ref := mr["reference"].(map[string]any)
	if mr["pk"] != "WO-1" || ref["documentId"] != "doc-101" || ref["filename"] != "manual.pdf" {
		t.Fatalf("unexpected mediaReference response: %+v", mr)
	}

	// 2. workshopSavedViews query
	r2 := do(t, url, `query {
		workshopSavedViews(appName: "mroOps", pageId: "main") {
			viewId appName name visibility isDefault myRole
		}
	}`, nil)
	if r2.Status != 200 || len(r2.Errors) > 0 {
		t.Fatalf("workshopSavedViews query failed: status=%d errs=%+v", r2.Status, r2.Errors)
	}
	views := r2.Data["workshopSavedViews"].([]any)
	if len(views) != 1 || views[0].(map[string]any)["viewId"] != "wsv_1" {
		t.Fatalf("unexpected workshopSavedViews response: %+v", views)
	}

	// 3. scheduledActions query + cancelScheduledAction mutation
	r3 := do(t, url, `query {
		scheduledActions(status: "SCHEDULED", limit: 10) {
			id actionType status scheduledAt
		}
	}`, nil)
	if r3.Status != 200 || len(r3.Errors) > 0 {
		t.Fatalf("scheduledActions query failed: status=%d errs=%+v", r3.Status, r3.Errors)
	}
	scheds := r3.Data["scheduledActions"].([]any)
	if len(scheds) != 1 || scheds[0].(map[string]any)["id"] != "sch_01" {
		t.Fatalf("unexpected scheduledActions: %+v", scheds)
	}

	r4 := do(t, url, `mutation {
		cancelScheduledAction(id: "sch_01", reason: "rescheduled manually") {
			id status cancelReason cancelledBy
		}
	}`, nil)
	if r4.Status != 200 || len(r4.Errors) > 0 {
		t.Fatalf("cancelScheduledAction mutation failed: status=%d errs=%+v", r4.Status, r4.Errors)
	}
	cancelled := r4.Data["cancelScheduledAction"].(map[string]any)
	if cancelled["status"] != "CANCELLED" || cancelled["cancelReason"] != "rescheduled manually" {
		t.Fatalf("unexpected cancelScheduledAction result: %+v", cancelled)
	}
	if len(fb.calls) < 4 {
		t.Fatalf("expected >=4 backend calls, got %d", len(fb.calls))
	}
}
