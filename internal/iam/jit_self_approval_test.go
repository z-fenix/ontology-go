package iam

import (
	"net/http"
	"testing"
)

func TestPrivilegeElevationCannotBeApprovedByItsRequester(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	lin := tokenFor(t, svc, "sys_admin_lin")
	created := callAPI(t, "POST", srv.URL+"/api/v1/iam/compliance/jit", lin,
		`{"targetRoles":["business_approver"],"durationMinutes":30,"justification":"cover for an absent colleague"}`)
	id, _ := created.Body["id"].(string)
	if created.Status != http.StatusCreated || id == "" {
		t.Fatalf("request elevation: status %d %v", created.Status, created.Body)
	}
	decide := srv.URL + "/api/v1/iam/compliance/jit/" + id + "/decide"
	if got := callAPI(t, "POST", decide, lin, `{"decision":"APPROVE"}`); got.Status != http.StatusForbidden || got.Body["errorCode"] != "SELF_APPROVAL_FORBIDDEN" {
		t.Errorf("self-approval: status %d %v, want 403 SELF_APPROVAL_FORBIDDEN", got.Status, got.Body)
	}
	if got := callAPI(t, "POST", decide, tokenFor(t, svc, "sys_admin"), `{"decision":"APPROVE"}`); got.Status != http.StatusOK {
		t.Errorf("approval by another administrator: status %d %v", got.Status, got.Body)
	}
}
