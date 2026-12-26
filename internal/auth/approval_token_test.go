package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/tenant"
)

func unsignedToken(claims string) string {
	return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".sig"
}

func TestRequesterHasThePresentRights(t *testing.T) {
	var asked map[string]string
	reply := func(status int, token, message string) *RequesterTokens {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/iam/approval-token" || r.Header.Get("Authorization") != "Bearer service" {
				t.Errorf("asked %s with %q", r.URL.Path, r.Header.Get("Authorization"))
			}
			_ = json.NewDecoder(r.Body).Decode(&asked)
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": token, "message": message})
		}))
		t.Cleanup(srv.Close)
		return &RequesterTokens{IAMURL: srv.URL, ServiceToken: "service", HTTP: srv.Client()}
	}
	ctx := tenant.WithOrg(t.Context(), "acme")

	token := unsignedToken(`{"sub":"alice","org_id":"acme","groups":["crew"],"roles":["planner"],"clearance":"internal","markings":["export"]}`)
	p, header, err := reply(http.StatusOK, token, "").Requester(ctx, ScheduledExecution, "sch-1")
	if err != nil || header != "Bearer "+token {
		t.Fatalf("header %q, %v", header, err)
	}
	if asked["orgId"] != "acme" || asked["kind"] != "scheduled" || asked["approvalId"] != "sch-1" {
		t.Errorf("asked for %v", asked)
	}
	if p.ID != "alice" || p.OrgID != "acme" || p.Kind != KindUser || len(p.Groups) != 1 || p.Clearance != "INTERNAL" || len(p.Markings) != 1 {
		t.Errorf("requester = %+v", p)
	}

	for name, tc := range map[string]struct {
		tokens *RequesterTokens
		want   error // nil: any other error
	}{
		"account disabled":           {reply(http.StatusForbidden, "", "not active"), ErrRequesterRefused},
		"no built-in IAM":            {&RequesterTokens{}, ErrRequesterNeeded},
		"iam-service has a problem":  {reply(http.StatusInternalServerError, "", "no"), nil},
		"unreadable token":           {reply(http.StatusOK, "opaque", ""), nil},
		"token of no organization":   {reply(http.StatusOK, unsignedToken(`{"sub":"alice"}`), ""), nil},
		"development without tokens": {&RequesterTokens{Unverified: true}, nil},
	} {
		p, header, err := tc.tokens.Requester(ctx, ScheduledExecution, "sch-1")
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || (tc.want == nil && errors.Is(err, ErrRequesterRefused)) {
			t.Errorf("%s: %+v %q, %v; want error %v", name, p, header, err, tc.want)
		}
	}
}

func TestAutomationsNeedTheBuiltInIAM(t *testing.T) {
	for name, tokens := range map[string]*RequesterTokens{"unset": nil, "other identity provider": {}, "no service token": {IAMURL: "http://iam"}} {
		if header, err := tokens.AutomationHeader(t.Context(), "mro", "escalate"); header != "" || !errors.Is(err, ErrNoAutomationTokens) {
			t.Errorf("%s: %q, %v", name, header, err)
		}
	}
	if header, err := (&RequesterTokens{Unverified: true}).AutomationHeader(context.Background(), "mro", "escalate"); header != "" || err != nil {
		t.Errorf("development: %q, %v", header, err)
	}
}

func TestOutlives(t *testing.T) {
	until := func(d time.Duration) string {
		raw, _ := json.Marshal(map[string]any{"exp": time.Now().Add(d).Unix()})
		return "Bearer " + unsignedToken(string(raw))
	}
	for header, want := range map[string]bool{
		until(5 * time.Minute):          true,
		until(30 * time.Second):         false,
		until(-time.Minute):             false,
		"Bearer onto_pat_abc":           true,
		"Bearer opaque":                 false,
		"Bearer " + unsignedToken(`{}`): false,
		"":                              false,
	} {
		if got := Outlives(header, time.Minute); got != want {
			t.Errorf("Outlives(%q) = %v, want %v", header, got, want)
		}
	}
}
