package iam

import (
	"net/http"
	"strings"
	"testing"
)

func TestAuditLogDoesNotTrustForwardedAddresses(t *testing.T) {
	_, _, srv, store := newTestIAM(t)
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/iam/auth/login", strings.NewReader(`{"username":"sales_li","password":"wrong"}`))
	req.Header.Set("X-Forwarded-For", "203.0.113.200")
	doAPI(t, req)
	logs, err := store.ListAuditLogs(t.Context(), "", 10, "", "")
	if err != nil || len(logs) == 0 {
		t.Fatalf("audit log = %v, %v", logs, err)
	}
	for _, l := range logs {
		if l.IPAddr == "203.0.113.200" {
			t.Errorf("the caller chose the address of %s", l.Action)
		}
	}
}
