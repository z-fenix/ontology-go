package workbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
)

// Grants made in the workbench apply to the objects of the administrator's organization.
func TestPermissionGrantsNameTheOrganization(t *testing.T) {
	var written []string
	fga := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Writes struct {
				Keys []authz.Tuple `json:"tuple_keys"`
			} `json:"writes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, k := range body.Writes.Keys {
			written = append(written, k.Object)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer fga.Close()
	h := (&Server{Auth: auth.HeaderAuthenticator{}, FGA: authz.NewOpenFGA(fga.URL, "s", "m")}).Routes()
	for _, c := range []struct{ org, object, want string }{
		{"", "wb_task:T1", "wb_task:T1"},
		{"acme", "wb_task:T1", "wb_task:org~acme~T1"},
		{"acme", "kb_space:KB-1", "kb_space:KB-1"},
	} {
		written = nil
		req := httptest.NewRequest(http.MethodPost, "/api/workbench/admin/permissions",
			strings.NewReader(`{"op":"grant","userId":"li","relation":"viewer","object":"`+c.object+`"}`))
		req.Header.Set("X-Actor", "root")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		req.Header.Set("X-Org-Id", c.org)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || len(written) != 1 || written[0] != c.want {
			t.Errorf("%s in %q = %d, wrote %v, want %s", c.object, c.org, rec.Code, written, c.want)
		}
	}
}
