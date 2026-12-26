package iam

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCipherLicensesFourEyesGovernanceAndSelfApprovalBlock(t *testing.T) {
	_, router, aliceTok, secTok := setupSecurityGovTestServer(t)

	doReq := func(method, path, tok string, body any, just string) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		if just != "" {
			req.Header.Set("X-Onto-Checkpoint-Justification", just)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Direct grant when dual approval is disabled
	rec := doReq(http.MethodPost, "/api/v1/iam/cipher/licenses", aliceTok, map[string]any{
		"ontology":      "mro",
		"channel":       "piiVault",
		"principalKind": "USER",
		"principalId":   "alice",
		"permissions":   []string{"ENCRYPT", "DECRYPT"},
	}, "initial pii vault grant")
	if rec.Code != http.StatusCreated {
		t.Fatalf("direct grant status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Enable Four-Eyes dual approval for security config changes
	rec = doReq(http.MethodPut, "/api/v1/iam/security/governance/policy", aliceTok, map[string]any{
		"requireDualApprovalForSecurity": true,
		"justification":                  "enable four-eyes cipher license review",
	}, "enable four-eyes cipher license review")
	if rec.Code != http.StatusOK {
		t.Fatalf("enable dual approval status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Granting DECRYPT license to bob now queues 202 PENDING_APPROVAL
	rec = doReq(http.MethodPost, "/api/v1/iam/cipher/licenses", aliceTok, map[string]any{
		"ontology":      "mro",
		"channel":       "piiVault",
		"principalKind": "USER",
		"principalId":   "bob",
		"permissions":   []string{"DECRYPT"},
		"justification": "grant bob decrypt license for audit",
	}, "grant bob decrypt license for audit")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 PENDING_APPROVAL under four-eyes, got %d body=%s", rec.Code, rec.Body.String())
	}
	var queued struct {
		ChangeRequest SecurityChangeRequest `json:"changeRequest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil || queued.ChangeRequest.ID == "" {
		t.Fatalf("expected changeRequest id, got %s", rec.Body.String())
	}
	if queued.ChangeRequest.ChangeKind != SecChangeCipherLicense {
		t.Fatalf("changeKind = %q, want %q", queued.ChangeRequest.ChangeKind, SecChangeCipherLicense)
	}

	// 4. Alice cannot self-approve -> 403 SELF_APPROVAL_FORBIDDEN
	rec = doReq(http.MethodPost, "/api/v1/iam/security/change-requests/"+queued.ChangeRequest.ID+"/decide", aliceTok, map[string]any{
		"approve": true,
		"note":    "self approve attempt",
	}, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 SELF_APPROVAL_FORBIDDEN, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Second independent admin approves -> executes atomically and bob appears in license list
	rec = doReq(http.MethodPost, "/api/v1/iam/security/change-requests/"+queued.ChangeRequest.ID+"/decide", secTok, map[string]any{
		"approve": true,
		"note":    "verified business need",
	}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second admin approval status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doReq(http.MethodGet, "/api/v1/iam/cipher/licenses?ontology=mro&channel=piiVault", aliceTok, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list licenses status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Licenses []CipherLicense `json:"licenses"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listed)
	if len(listed.Licenses) != 2 {
		t.Fatalf("expected 2 cipher licenses after four-eyes approval, got %d: %+v", len(listed.Licenses), listed.Licenses)
	}
}
