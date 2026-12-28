package action

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuditorsOnlyRead(t *testing.T) {
	h, _ := auditHandler()
	h.Engine, _, _ = fixture(t)
	h.Engine.ApproverGroups = []string{"approvers"}
	for _, tc := range []struct {
		groups string
		denied bool   // to force an undo or skip its writeback
		erase  string // what comes of erasing an object
	}{
		{"auditors", true, "ERASURE_FORBIDDEN"},
		{"platform_admin", false, "ERASURE_UNAVAILABLE"},
	} {
		post := func(path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro"+path, strings.NewReader(body))
			r.Header.Set("X-Actor", "ann")
			r.Header.Set("X-Actor-Groups", tc.groups)
			rec := httptest.NewRecorder()
			h.Routes().ServeHTTP(rec, r)
			return rec
		}
		for _, body := range []string{`{"force":true}`, `{"skipWriteback":true}`} {
			rec := post("/actionRuns/r1/undo", body)
			if denied := strings.Contains(rec.Body.String(), "PERMISSION_DENIED"); denied != tc.denied {
				t.Errorf("%s undoes with %s: %d %s", tc.groups, body, rec.Code, rec.Body)
			}
		}
		if rec := post("/objects/WorkOrder/WO-1/erase", `{"justification":"request of the data subject"}`); !strings.Contains(rec.Body.String(), tc.erase) {
			t.Errorf("%s erases an object: %d %s", tc.groups, rec.Code, rec.Body)
		}
	}
}
