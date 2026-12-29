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

// signedIn is the account that sends a request. Like every service, it follows X-Org-Id if the account may.
type signedIn struct{ account auth.Principal }

func (s signedIn) Authenticate(r *http.Request) (auth.Principal, error) {
	return auth.ApplyOrgOverride(s.account, r)
}

// Grants made in the workbench apply to the objects of the organization that the administrator works in. A tuple can grant
// anything in any organization, so an administrator of another organization than the platform's cannot write any.
func TestOnlyAdministratorsOfThePlatformGrantPermissions(t *testing.T) {
	var written []string
	fga := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Writes struct {
				Keys []authz.Tuple `json:"tuple_keys"`
			} `json:"writes"`
			Deletes struct {
				Keys []authz.Tuple `json:"tuple_keys"`
			} `json:"deletes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, k := range append(body.Writes.Keys, body.Deletes.Keys...) {
			written = append(written, k.Object)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer fga.Close()
	platform := auth.Principal{ID: "root", OrgID: "default", Groups: []string{"sys_admin"}}
	acme := auth.Principal{ID: "carol", OrgID: "acme", Groups: []string{"sys_admin"}, Roles: []string{"platform_admin"}}
	member := auth.Principal{ID: "li", OrgID: "default", Groups: []string{"finance"}}
	for _, c := range []struct {
		name         string
		account      auth.Principal
		org, op      string
		object, want string // want is "" if the request must be refused
	}{
		{"platform", platform, "", "grant", "wb_task:T1", "wb_task:T1"},
		{"platform in acme", platform, "acme", "grant", "wb_task:T1", "wb_task:org~acme~T1"},
		{"platform in acme", platform, "acme", "revoke", "wb_task:T1", "wb_task:org~acme~T1"},
		{"platform in acme", platform, "acme", "grant", "kb_space:KB-1", "kb_space:KB-1"},
		{"platform", platform, "", "grant", "group:finance", "group:finance"},
		{"platform in acme", platform, "acme", "grant", "group:finance", "group:org~acme~finance"},
		{"platform in acme", platform, "acme", "revoke", "role:auditor", "role:org~acme~auditor"},
		{"acme", acme, "", "grant", "wb_task:T1", ""},
		{"acme", acme, "acme", "revoke", "wb_task:T1", ""},
		{"acme", acme, "", "grant", "organization:default", ""},
		{"acme", acme, "", "grant", "base:SHA", ""},
		{"member of the platform organization", member, "", "grant", "wb_task:T1", ""},
	} {
		written = nil
		h := (&Server{Auth: signedIn{c.account}, FGA: authz.NewOpenFGA(fga.URL, "s", "m")}).Routes()
		req := httptest.NewRequest(http.MethodPost, "/api/workbench/admin/permissions",
			strings.NewReader(`{"op":"`+c.op+`","userId":"li","relation":"viewer","object":"`+c.object+`"}`))
		req.Header.Set("X-Org-Id", c.org)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if c.want == "" {
			if rec.Code != http.StatusForbidden || len(written) != 0 {
				t.Errorf("%s, %s on %s = %d, wrote %v, want 403 and nothing written", c.name, c.op, c.object, rec.Code, written)
			}
		} else if rec.Code != http.StatusOK || len(written) != 1 || written[0] != c.want {
			t.Errorf("%s, %s on %s = %d, wrote %v, want %s", c.name, c.op, c.object, rec.Code, written, c.want)
		}
	}
}
