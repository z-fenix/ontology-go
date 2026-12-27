package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlScheduledActionsAndSavedViewsCLI(t *testing.T) {
	var cancelledReason string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/scheduled-actions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"scheduledActions": []map[string]any{
					{"id": "sched_abc123", "actionType": "assignWorkOrder", "status": "SCHEDULED", "scheduledAt": "2026-12-26T10:00:00Z", "actorId": "alice"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/scheduled-actions/sched_abc123/cancel":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			cancelledReason = body["reason"]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sched_abc123", "status": "CANCELLED"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/workshopSavedViews":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"viewId": "wsview_001", "appName": "dispatchHub", "pageId": "board", "name": "Open Critical", "visibility": "ORG", "isDefault": true},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/workshopSavedViews/wsview_001":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"viewId": "wsview_001", "appName": "dispatchHub", "name": "Open Critical", "state": map[string]any{"filters": map[string]any{"orders": map[string]any{"status": "OPEN"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"scheduled-actions", "list", "--action-url", srv.URL, "--ontology", "mro"}, "sched_abc123"},
		{[]string{"scheduled-actions", "cancel", "sched_abc123", "--action-url", srv.URL, "--ontology", "mro", "--reason", "superseded"}, "CANCELLED"},
		{[]string{"saved-views", "list", "--query-url", srv.URL, "--ontology", "mro", "--app", "dispatchHub"}, "wsview_001"},
		{[]string{"saved-views", "export", "wsview_001", "--query-url", srv.URL, "--ontology", "mro"}, `"status": "OPEN"`},
	} {
		var stdout, stderr bytes.Buffer
		c := newRootCmd(&stdout, &stderr)
		c.SetArgs(tc.args)
		if err := c.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", tc.args, err, stderr.String())
		}
		if !strings.Contains(stdout.String(), tc.want) {
			t.Fatalf("ontoctl %v output = %q, want %q", tc.args, stdout.String(), tc.want)
		}
	}
	if cancelledReason != "superseded" {
		t.Fatalf("expected cancel reason 'superseded', got %q", cancelledReason)
	}
}
