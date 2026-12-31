package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPurposeEmergencyAndRecertCLI(t *testing.T) {
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/iam/purposes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"purposes": []map[string]any{
					{"code": "SAFETY_AUDIT", "displayName": "Safety Audit", "status": "ACTIVE", "allowedOntologies": []string{"mro"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/iam/purposes/my":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"codes": []string{"SAFETY_AUDIT"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/purposes":
			_ = json.NewEncoder(w).Encode(map[string]any{"purpose": map[string]any{"code": "CLINICAL_CARE"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/purpose-grants":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"grant": map[string]any{"id": "pgr_1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/emergency-access/activate":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"id": "emg_1", "expiresAt": "2026-12-31T15:00:00Z"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/emergency-access/emg_1/review":
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"id": "emg_1", "status": "REVIEWED"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/access-reviews/campaigns":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"campaign": map[string]any{"id": "arc_1", "totalItems": 2}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/access-reviews/campaigns/arc_1/seal":
			_ = json.NewEncoder(w).Encode(map[string]any{"campaign": map[string]any{"id": "arc_1", "status": "SEALED"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	runCLI := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	if got := runCLI("purpose", "list", "--iam-url", srv.URL, "--actor", "alice"); !strings.Contains(got, "SAFETY_AUDIT") {
		t.Fatalf("purpose list missing SAFETY_AUDIT: %s", got)
	}
	if got := runCLI("purpose", "my", "--iam-url", srv.URL, "--actor", "alice"); !strings.Contains(got, "SAFETY_AUDIT") {
		t.Fatalf("purpose my missing SAFETY_AUDIT: %s", got)
	}
	runCLI("purpose", "upsert", "--iam-url", srv.URL, "--actor", "alice", "--code", "CLINICAL_CARE", "--name", "Clinical Care")
	if got := runCLI("purpose", "grant", "--iam-url", srv.URL, "--actor", "alice", "--purpose", "CLINICAL_CARE", "--subject", "bob"); !strings.Contains(got, "pgr_1") {
		t.Fatalf("purpose grant missing pgr_1: %s", got)
	}
	if got := runCLI("emergency", "activate", "--iam-url", srv.URL, "--actor", "alice",
		"--ticket", "INC-42", "--justification", "Emergency fleet response session", "--mfa-code", "123456", "--purpose", "CLINICAL_CARE"); !strings.Contains(got, "emg_1") {
		t.Fatalf("emergency activate missing emg_1: %s", got)
	}
	runCLI("emergency", "review", "emg_1", "--iam-url", srv.URL, "--actor", "sys_admin", "--note", "Audited all read/action logs cleanly")
	if got := runCLI("recert", "create", "--iam-url", srv.URL, "--actor", "alice", "--name", "Q4 Purpose Review", "--scope", "PURPOSE_GRANT"); !strings.Contains(got, "arc_1") {
		t.Fatalf("recert create missing arc_1: %s", got)
	}
	runCLI("recert", "seal", "arc_1", "--iam-url", srv.URL, "--actor", "alice")

	if len(seenPaths) != 8 {
		t.Fatalf("expected 8 IAM calls, got %d: %v", len(seenPaths), seenPaths)
	}
}
