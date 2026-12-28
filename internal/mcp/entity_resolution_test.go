package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestMCPEntityResolutionTriageTools(t *testing.T) {
	ont := loadOntology(t)
	tools := BuildTools(ont)
	wantTools := map[string]bool{
		ToolEntityDuplicatesScan:      false,
		ToolEntityDuplicateCandidates: false,
		ToolEntityDuplicateDismiss:    false,
		ToolEntityMergePreview:        false,
	}
	for _, tl := range tools {
		if _, ok := wantTools[tl.Name]; ok {
			wantTools[tl.Name] = true
		}
	}
	for name, ok := range wantTools {
		if !ok {
			t.Fatalf("expected MCP tool %q in BuildTools", name)
		}
	}

	var paths []string
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer qSrv.Close()

	srv := &Server{
		Ontologies: fixedOnt{ont},
		Backend:    &Backend{QueryURL: qSrv.URL, Ontology: ont.APIName},
		Auth:       auth.HeaderAuthenticator{},
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("X-Actor", "alice")
	p := auth.Principal{ID: "alice", OrgID: "default"}

	if _, perr := srv.callTool(req, ont, p, ToolEntityDuplicatesScan, map[string]any{"objectType": "WorkOrder", "maxObjects": 50000}, nil, "", nil); perr != nil {
		t.Fatalf("scan tool failed: %+v", perr)
	}
	if _, perr := srv.callTool(req, ont, p, ToolEntityDuplicateCandidates, map[string]any{"objectType": "WorkOrder", "status": "PENDING_REVIEW", "limit": 20}, nil, "", nil); perr != nil {
		t.Fatalf("candidates tool failed: %+v", perr)
	}
	if _, perr := srv.callTool(req, ont, p, ToolEntityDuplicateDismiss, map[string]any{"objectType": "WorkOrder", "leftPk": "WO-1", "rightPk": "WO-2", "reason": "not duplicates"}, nil, "", nil); perr != nil {
		t.Fatalf("dismiss tool failed: %+v", perr)
	}
	if _, perr := srv.callTool(req, ont, p, ToolEntityMergePreview, map[string]any{"objectType": "WorkOrder", "targetPk": "WO-1", "sourcePks": []any{"WO-2"}}, nil, "", nil); perr != nil {
		t.Fatalf("preview tool failed: %+v", perr)
	}

	if len(paths) != 4 ||
		!strings.HasSuffix(paths[0], "/objects/WorkOrder/duplicates/scan") ||
		!strings.Contains(paths[1], "/objects/WorkOrder/duplicates/candidates?") ||
		!strings.HasSuffix(paths[2], "/objects/WorkOrder/duplicates/candidates/dismiss") ||
		!strings.HasSuffix(paths[3], "/objects/WorkOrder/duplicates/preview-merge") {
		t.Fatalf("unexpected backend calls: %v", paths)
	}
}
