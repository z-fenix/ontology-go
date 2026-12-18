package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecretCLISetListDelete(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/secrets/erp_api_key":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":          "erp_api_key",
				"scope":         "WEBHOOK",
				"keyVersion":    1,
				"maskedPreview": "sk-•••9999",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/secrets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enabled": true,
				"secrets": []map[string]any{
					{"name": "erp_api_key", "scope": "WEBHOOK", "keyVersion": 1, "maskedPreview": "sk-•••9999", "updatedBy": "alice"},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/secrets/erp_api_key":
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": "erp_api_key"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		var out, errOut bytes.Buffer
		root := newRootCmd(&out, &errOut)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errOut.String())
		}
		return out.String()
	}

	setOut := run("secret", "set", "erp_api_key", "--oms", srv.URL, "--actor", "alice", "--scope", "WEBHOOK", "--value", "sk-live-secret-9999")
	if !strings.Contains(setOut, "vault://erp_api_key") || !strings.Contains(setOut, "sk-•••9999") {
		t.Fatalf("unexpected set output: %s", setOut)
	}
	listOut := run("secret", "list", "--oms", srv.URL, "--actor", "alice")
	if !strings.Contains(listOut, "erp_api_key") || !strings.Contains(listOut, "WEBHOOK") {
		t.Fatalf("unexpected list output: %s", listOut)
	}
	delOut := run("secret", "delete", "erp_api_key", "--oms", srv.URL, "--actor", "alice")
	if !strings.Contains(delOut, "deleted vault://erp_api_key") {
		t.Fatalf("unexpected delete output: %s", delOut)
	}
	if len(methods) != 3 {
		t.Fatalf("expected 3 HTTP calls, got %v", methods)
	}
}
