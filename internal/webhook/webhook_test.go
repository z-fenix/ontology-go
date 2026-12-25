package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook/webhooktest"
)

func server(status int, capture func(r *http.Request, body map[string]any)) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if capture != nil {
			capture(r, body)
		}
		if status == http.StatusFound {
			w.Header().Set("Location", "https://evil.example/")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
}

func TestDoSuccessSendsAuthAndIdempotencyKey(t *testing.T) {
	var auth, idem string
	var body map[string]any
	srv := server(http.StatusOK, func(r *http.Request, b map[string]any) {
		auth, idem, body = r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"), b
	})
	defer srv.Close()
	t.Setenv("MRO_TOKEN", "s3cret")
	x := NewExecutor(EnvSecrets{}, []string{"127.0.0.1"})
	resp, err := x.Do(context.Background(), Request{Name: "w", Method: "POST", URL: srv.URL + "/assign",
		Body: map[string]any{"technician": "T-1"}, Auth: spec.WebhookAuth{Type: "bearer", SecretRef: "env://MRO_TOKEN"}}, "rid:w:WRITEBACK")
	if err != nil || resp.Status != 200 {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if auth != "Bearer s3cret" || idem != "rid:w:WRITEBACK" || body["technician"] != "T-1" {
		t.Errorf("auth=%q idem=%q body=%v", auth, idem, body)
	}
}

func TestDoClassification(t *testing.T) {
	cases := []struct {
		status    int
		permanent bool
	}{{500, false}, {503, false}, {429, false}, {400, true}, {404, true}, {http.StatusFound, true}}
	for _, c := range cases {
		srv := server(c.status, nil)
		x := NewExecutor(nil, []string{"127.0.0.1"})
		_, err := x.Do(context.Background(), Request{URL: srv.URL}, "")
		srv.Close()
		if err == nil {
			t.Errorf("status %d: expected an error", c.status)
			continue
		}
		if IsPermanent(err) != c.permanent {
			t.Errorf("status %d: permanent=%v, want %v (%v)", c.status, IsPermanent(err), c.permanent, err)
		}
	}
}

func TestDoRejectsBeforeSending(t *testing.T) {
	called := false
	srv := server(200, func(*http.Request, map[string]any) { called = true })
	defer srv.Close()
	x := NewExecutor(EnvSecrets{}, []string{"mro.internal"})
	if _, err := x.Do(context.Background(), Request{URL: srv.URL}, ""); !IsPermanent(err) {
		t.Errorf("disallowed host: err=%v", err)
	}
	x.AllowedHosts = []string{"127.0.0.1"}
	if _, err := x.Do(context.Background(), Request{URL: srv.URL, Auth: spec.WebhookAuth{Type: "bearer", SecretRef: "env://NOT_SET_ANYWHERE"}}, ""); !IsPermanent(err) {
		t.Errorf("missing secret: err=%v", err)
	}
	if _, err := x.Do(context.Background(), Request{URL: "ftp://127.0.0.1/x"}, ""); !IsPermanent(err) {
		t.Errorf("bad scheme: err=%v", err)
	}
	if called {
		t.Error("no request may be sent when validation fails")
	}
}

func TestWebhooksAreNotSentWithAnEmptySecret(t *testing.T) {
	sent := 0
	srv := server(http.StatusOK, func(*http.Request, map[string]any) { sent++ })
	defer srv.Close()
	for _, secret := range []string{"", " \n"} {
		x := NewExecutor(webhooktest.Secrets{
			Deployment:    map[string]string{"vault://erp": secret},
			Organizations: map[string]map[string]string{"acme": {"vault://erp": secret}},
		}, []string{"127.0.0.1"})
		for _, org := range []string{"default", "acme"} {
			for _, kind := range []string{"bearer", "basic", "hmac_sha256", "oauth2_client_credentials"} {
				_, err := x.Do(tenant.WithOrg(context.Background(), org), Request{URL: srv.URL, Auth: spec.WebhookAuth{Type: kind, SecretRef: "vault://erp"}}, "")
				if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "vault://erp is empty") || sent != 0 {
					t.Errorf("%s, %s with %q: %v after %d requests; want a permanent error that names the reference", org, kind, secret, err, sent)
				}
				sent = 0
			}
		}
	}
}

func TestWildcardAllowlist(t *testing.T) {
	x := NewExecutor(nil, []string{"*.internal"})
	if !x.hostAllowed("mro.internal") || x.hostAllowed("internal.evil.com") {
		t.Error("wildcard matching is wrong")
	}
}

// Whoever writes an ontology chooses both the host and the reference, so an organization must not be able to send the
// deployment's secrets to a host of its own.
func TestOrganizationsSendTheirOwnCredentialsOnly(t *testing.T) {
	var requests []string
	var header http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		if r.URL.Path == "/token" {
			id, secret, _ := r.BasicAuth()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":"token-of-%s-%s","token_type":"Bearer","expires_in":3600}`, id, secret)
			return
		}
		header = r.Header
	}))
	defer srv.Close()
	client := func(owner string) string {
		return `{"clientId":"` + owner + `","clientSecret":"s","tokenUrl":"` + srv.URL + `/token"}`
	}
	x := NewExecutor(webhooktest.Secrets{
		Deployment: map[string]string{"env://ERP": "deployment:pw", "vault://erp": "external:pw", "env://CLIENT": client("deployment"), "vault://client": client("external")},
		Organizations: map[string]map[string]string{"acme": {"vault://own": "acme:pw", "vault://own-client": client("acme")},
			"other": {"vault://others": "other:pw"}},
	}, []string{"127.0.0.1"})
	call := func(org, kind, ref string) error {
		requests, header = nil, nil
		_, err := x.Do(tenant.WithOrg(context.Background(), org), Request{URL: srv.URL + "/hook", Body: map[string]any{"id": "1"}, Auth: spec.WebhookAuth{Type: kind, SecretRef: ref}}, "")
		return err
	}
	for _, kind := range []string{"bearer", "basic", "hmac_sha256", "oauth2_client_credentials"} {
		refs, own := []string{"env://ERP", "vault://erp", "vault://others"}, "vault://own"
		if kind == "oauth2_client_credentials" {
			refs, own = []string{"env://CLIENT", "vault://client"}, "vault://own-client"
		}
		for _, ref := range refs[:2] {
			if err := call("default", kind, ref); err != nil {
				t.Errorf("default organization, %s with %s: %v", kind, ref, err)
			}
		}
		for _, ref := range refs {
			if err := call("acme", kind, ref); err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), ref) || len(requests) != 0 {
				t.Errorf("acme, %s with %s: %v after requests to %v; want a permanent error that names the reference", kind, ref, err, requests)
			}
		}
		if err := call("acme", kind, own); err != nil || len(header) == 0 {
			t.Errorf("acme, %s with its own secret: %v", kind, err)
		}
		if auth := header.Get("Authorization"); kind != "hmac_sha256" && !map[string]bool{"Bearer acme:pw": true, "Basic YWNtZTpwdw==": true, "Bearer token-of-acme-s": true}[auth] {
			t.Errorf("acme, %s: Authorization = %q", kind, auth)
		}
	}
	if err := call("acme", "none", ""); err != nil {
		t.Errorf("acme, no credentials: %v", err)
	}

	// EnvSecrets knows the deployment's secrets only.
	t.Setenv("ERP", "deployment:pw")
	x.Secrets = EnvSecrets{}
	if err := call("acme", "bearer", "env://ERP"); err == nil || len(requests) != 0 {
		t.Errorf("provider without secrets of organizations: %v, requests to %v", err, requests)
	}
}
