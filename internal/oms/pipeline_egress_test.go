package oms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/secrets"
)

func askEgress(t *testing.T, h *Handler, token, body string) (status int, allowed bool, reason string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/internal/pipelines/egress/check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	var answer struct {
		Allowed bool   `json:"allowed"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &answer)
	return rec.Code, answer.Allowed, answer.Reason
}

func TestPipelineRunnerAsksForPermissionToConnect(t *testing.T) {
	h := NewHandler(nil, nil, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	h.SetSecrets(&secrets.Provider{}, secrets.NewEgressStore(nil, "db.example.com"))
	listed := `{"orgId":"acme","protocol":"tcp","host":"db.example.com:5432"}`

	// The answers tell about the policies of all organizations, so without a token there are none.
	if status, allowed, _ := askEgress(t, h, "", listed); status != http.StatusUnauthorized || allowed {
		t.Errorf("no token configured: %d, allowed = %v", status, allowed)
	}
	h.SetPipelineRunnerToken("runner-token")
	for _, token := range []string{"", "wrong"} {
		if status, allowed, _ := askEgress(t, h, token, listed); status != http.StatusUnauthorized || allowed {
			t.Errorf("token %q: %d, allowed = %v", token, status, allowed)
		}
	}

	for body, want := range map[string]struct {
		status  int
		allowed bool
	}{
		listed: {200, true},
		`{"orgId":"acme","protocol":"tcp","host":"db.example.com:5432","address":"10.1.2.3"}`:        {200, true},
		`{"orgId":"acme","protocol":"tcp","host":"db.example.com:5432","address":"169.254.169.254"}`: {200, false},
		`{"orgId":"acme","protocol":"https","host":"other.example.com"}`:                             {200, false},
		`{"orgId":"acme","protocol":"tcp","host":"db.example.com:5432","address":"nowhere"}`:         {400, false},
		`{"protocol":"tcp","host":"db.example.com:5432"}`:                                            {400, false},
	} {
		status, allowed, reason := askEgress(t, h, "runner-token", body)
		if status != want.status || allowed != want.allowed || status == 200 && !allowed && reason == "" {
			t.Errorf("%s: %d, allowed = %v, reason %q; want %+v", body, status, allowed, reason, want)
		}
	}
}
