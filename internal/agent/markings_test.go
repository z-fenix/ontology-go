package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestAgentTenantIsolationAndSessionMarkingsEnforcement(t *testing.T) {
	store := NewMemoryStore()
	rt := NewRuntime(store, nil, nil, RuntimeConfig{})
	h := &Handler{Runtime: rt}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Tool marking extraction catches both top-level and nested markings arrays.
	raw := `{"nodes":[{"pk":"WO-1","markings":["compartment:finance"]}],"markings":["EXPORT_CONTROL:CN_ONLY"]}`
	extracted := extractToolMarkings(raw)
	if !slices.Contains(extracted, "COMPARTMENT:FINANCE") || !slices.Contains(extracted, "EXPORT_CONTROL:CN_ONLY") {
		t.Fatalf("extractToolMarkings = %v", extracted)
	}

	// 2. Store a marked session in org "acme".
	ctxAcme := tenant.WithOrg(context.Background(), "acme")
	if err := store.CreateSession(ctxAcme, &Session{
		SessionID: "ags-sec-1",
		Ontology:  "mro",
		ActorID:   "alice",
		Markings:  []string{"COMPARTMENT:FINANCE"},
		Status:    SessionCompleted,
		Title:     "Finance Audit",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Cross-tenant caller in org "beta" cannot see acme's session (404).
	reqBeta, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/agent/sessions/ags-sec-1", nil)
	reqBeta.Header.Set("X-Actor", "alice")
	reqBeta.Header.Set("X-Org-Id", "beta")
	reqBeta.Header.Set("X-Actor-Markings", "COMPARTMENT:FINANCE")
	respBeta, err := http.DefaultClient.Do(reqBeta)
	if err != nil {
		t.Fatal(err)
	}
	respBeta.Body.Close()
	if respBeta.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant GET session status = %d, want 404", respBeta.StatusCode)
	}

	// 4. Same-tenant auditor WITHOUT COMPARTMENT:FINANCE is blocked by Mandatory CBAC (403).
	reqUnmarked, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/agent/sessions/ags-sec-1", nil)
	reqUnmarked.Header.Set("X-Actor", "auditor_chen")
	reqUnmarked.Header.Set("X-Org-Id", "acme")
	reqUnmarked.Header.Set("X-Actor-Groups", "auditors")
	respUnmarked, err := http.DefaultClient.Do(reqUnmarked)
	if err != nil {
		t.Fatal(err)
	}
	respUnmarked.Body.Close()
	if respUnmarked.StatusCode != http.StatusForbidden {
		t.Fatalf("unmarked auditor GET session status = %d, want 403", respUnmarked.StatusCode)
	}

	// 5. Same-tenant auditor WITH COMPARTMENT:FINANCE succeeds (200).
	reqOK, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/agent/sessions/ags-sec-1", nil)
	reqOK.Header.Set("X-Actor", "auditor_chen")
	reqOK.Header.Set("X-Org-Id", "acme")
	reqOK.Header.Set("X-Actor-Groups", "auditors")
	reqOK.Header.Set("X-Actor-Markings", "COMPARTMENT:FINANCE")
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("marked auditor GET session status = %d, want 200", respOK.StatusCode)
	}
}
