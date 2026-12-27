package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlCipherLicensesAndDecrypt(t *testing.T) {
	var seenMethod, seenPath string
	var seenBody map[string]any
	iamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenPath = r.URL.Path
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&seenBody)
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/iam/cipher/licenses":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            "lic-1",
				"ontology":      "mro",
				"channel":       "pii_ch",
				"principalKind": "USER",
				"principalId":   "alice",
				"permissions":   []string{"ENCRYPT", "DECRYPT"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/iam/cipher/licenses":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"licenses": []map[string]any{
					{"id": "lic-1", "ontology": "mro", "channel": "pii_ch", "principalKind": "USER", "principalId": "alice", "permissions": []string{"ENCRYPT", "DECRYPT"}},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/iam/cipher/licenses/lic-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer iamSrv.Close()

	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/objects/Customer/C-1/cipher/phone/decrypt" {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["justification"] == "" {
				w.WriteHeader(http.StatusPreconditionRequired)
				_, _ = w.Write([]byte(`{"code":"CIPHER_DECRYPT_JUSTIFICATION_REQUIRED"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType":   "Customer",
				"pk":           "C-1",
				"property":     "phone",
				"channel":      "pii_ch",
				"value":        "13800135678",
				"maskedValue":  "****5678",
				"auditEventId": "evt-42",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer querySrv.Close()

	run := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	out, err := run("cipher", "licenses", "grant", "--iam-url", iamSrv.URL, "--ontology", "mro", "--channel", "pii_ch", "--principal-id", "alice", "--permissions", "ENCRYPT,DECRYPT")
	if err != nil {
		t.Fatalf("grant: %v", err)
	}
	if !strings.Contains(out, "Granted Cipher license lic-1") || seenMethod != http.MethodPost {
		t.Fatalf("unexpected grant output=%q method=%q path=%q", out, seenMethod, seenPath)
	}

	out, err = run("cipher", "licenses", "list", "--iam-url", iamSrv.URL, "--ontology", "mro")
	if err != nil || !strings.Contains(out, "mro/pii_ch") {
		t.Fatalf("list: out=%q err=%v", out, err)
	}

	out, err = run("cipher", "licenses", "revoke", "lic-1", "--iam-url", iamSrv.URL)
	if err != nil || !strings.Contains(out, "Revoked Cipher license lic-1") {
		t.Fatalf("revoke: out=%q err=%v", out, err)
	}

	if _, err := run("cipher", "decrypt", "--query-url", querySrv.URL, "--ontology", "mro", "--type", "Customer", "--pk", "C-1", "--property", "phone"); err == nil || !strings.Contains(err.Error(), "428") {
		t.Fatalf("expected 428 on empty justification, got %v", err)
	}

	out, err = run("cipher", "decrypt", "--query-url", querySrv.URL, "--ontology", "mro", "--type", "Customer", "--pk", "C-1", "--property", "phone", "--justification", "ticket-123")
	if err != nil || !strings.Contains(out, "13800135678") || !strings.Contains(out, "evt-42") {
		t.Fatalf("decrypt: out=%q err=%v", out, err)
	}
}
