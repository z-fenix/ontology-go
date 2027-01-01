package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestPortalWorkspacesCRUDAndServerSideTrimming(t *testing.T) {
	mem := NewMemPortalStore()
	mem.SeedReport("default", "supply_chain", "rpt_public", "Public Daily Brief", "ORG", "alice", nil, nil)
	mem.SeedReport("default", "supply_chain", "rpt_secret", "Executive Private Brief", "PRIVATE", "alice", nil, nil)
	mem.SeedReport("default", "supply_chain", "rpt_ops", "Supply Ops Brief", "SHARED", "alice", nil, []string{"supply-ops"})
	mem.SeedBoard("default", "supply_chain", "qvb_ops", "Supply KPI Board", "SHARED", "alice", nil, []string{"supply-ops"})
	mem.SeedBoard("default", "supply_chain", "qvb_secret", "Executive Finance Board", "PRIVATE", "alice", nil, nil)

	compiled := &spec.CompiledOntology{
		APIName:     "supply_chain",
		DisplayName: "Supply Chain",
		WorkshopApps: map[string]*spec.WorkshopApp{
			"controlTower": {
				APIName:     "controlTower",
				DisplayName: "Control Tower",
				Pages: []spec.WorkshopPage{
					{ID: "overview", Title: "Overview"},
					{ID: "execOnly", Title: "Exec Only", Access: &spec.WorkshopAccessPolicy{AllowedGroups: []string{"executives"}}},
				},
			},
			"restrictedBoard": {
				APIName:     "restrictedBoard",
				DisplayName: "Restricted Board",
				Access:      &spec.WorkshopAccessPolicy{RequiredMarkings: []string{"CLASSIFICATION:SECRET"}},
				Widgets:     []spec.WorkshopWidget{{ID: "w1", Kind: "metric_card"}},
			},
		},
		AgentTypes: map[string]*spec.AgentType{
			"supplyCopilot": {APIName: "supplyCopilot", DisplayName: "Supply Copilot"},
		},
	}

	h := NewHandler(nil, nil, auth.HeaderAuthenticator{}, []string{"platform_admin"})
	h.SetPortalStore(mem)
	h.portalOntologiesFn = func(_ context.Context) ([]*spec.CompiledOntology, error) {
		return []*spec.CompiledOntology{compiled}, nil
	}
	routes := h.Routes()

	doReq := func(method, path, actor, groups, markings string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		if groups != "" {
			req.Header.Set("X-Actor-Groups", groups)
		}
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// Non-admin cannot create workspace (403).
	if rec := doReq(http.MethodPost, "/api/v1/portal/workspaces", "bob", "supply-ops", "", map[string]any{
		"slug": "ops-desk", "displayName": "Ops Desk",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /workspaces = %d, want 403", rec.Code)
	}

	// Admin creates a supply-ops workspace pinning public + forbidden apps/pages/reports.
	recCreate := doReq(http.MethodPost, "/api/v1/portal/workspaces", "alice", "platform_admin", "", map[string]any{
		"slug":               "supply-ops-desk",
		"displayName":        "Supply Ops Desk",
		"description":        "Frontline logistics launcher",
		"targetGroups":       []string{"supply-ops"},
		"showInbox":          true,
		"allowConsoleSwitch": false,
		"defaultItem":        map[string]any{"kind": "app", "ontology": "supply_chain", "resourceId": "restrictedBoard"},
		"pinnedApps": []map[string]any{
			{"ontology": "supply_chain", "appName": "controlTower", "pageId": "overview"},
			{"ontology": "supply_chain", "appName": "controlTower", "pageId": "execOnly"},
			{"ontology": "supply_chain", "appName": "restrictedBoard"},
		},
		"pinnedReports": []map[string]any{
			{"ontology": "supply_chain", "reportId": "rpt_public"},
			{"ontology": "supply_chain", "reportId": "rpt_ops"},
			{"ontology": "supply_chain", "reportId": "rpt_secret"},
		},
		"pinnedBoards": []map[string]any{
			{"ontology": "supply_chain", "boardId": "qvb_ops"},
			{"ontology": "supply_chain", "boardId": "qvb_secret"},
		},
		"pinnedAgents": []map[string]any{
			{"ontology": "supply_chain", "agentName": "supplyCopilot"},
			{"ontology": "supply_chain", "agentName": "missingAgent"},
		},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("admin POST /workspaces = %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created PortalWorkspace
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}

	// Admin creates an executives-only workspace that bob must NOT see.
	if rec := doReq(http.MethodPost, "/api/v1/portal/workspaces", "alice", "platform_admin", "", map[string]any{
		"slug":         "exec-desk",
		"displayName":  "Executive Desk",
		"targetGroups": []string{"executives"},
	}); rec.Code != http.StatusCreated {
		t.Fatalf("admin POST exec workspace = %d %s", rec.Code, rec.Body.String())
	}

	// Duplicate slug fails with 409 PORTAL_WORKSPACE_EXISTS.
	if rec := doReq(http.MethodPost, "/api/v1/portal/workspaces", "alice", "platform_admin", "", map[string]any{
		"slug":        "supply-ops-desk",
		"displayName": "Dup",
	}); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate slug = %d, want 409", rec.Code)
	}

	// Bob (supply-ops, non-admin, no SECRET marking) calls GET /api/v1/portal/me:
	// - DefaultMode must be "portal", CanSwitchConsole must be false
	// - Sees ONLY supply-ops-desk (not exec-desk)
	// - PinnedApps trimmed to ONLY controlTower/overview (execOnly page & restrictedBoard stripped!)
	// - PinnedReports trimmed to rpt_public & rpt_ops (rpt_secret stripped!)
	// - PinnedAgents trimmed to supplyCopilot (missingAgent stripped!)
	// - DefaultItem cleared because restrictedBoard was stripped!
	recBob := doReq(http.MethodGet, "/api/v1/portal/me", "bob", "supply-ops", "", nil)
	if recBob.Code != http.StatusOK {
		t.Fatalf("bob GET /portal/me = %d %s", recBob.Code, recBob.Body.String())
	}
	var bobMe PortalMeResponse
	if err := json.Unmarshal(recBob.Body.Bytes(), &bobMe); err != nil {
		t.Fatalf("unmarshal bob /portal/me: %v", err)
	}
	if bobMe.IsAdmin || bobMe.DefaultMode != "portal" || bobMe.CanSwitchConsole {
		t.Fatalf("unexpected bob portal mode: %+v", bobMe)
	}
	if len(bobMe.Workspaces) != 1 || bobMe.Workspaces[0].Slug != "supply-ops-desk" {
		t.Fatalf("expected only supply-ops-desk for bob, got %+v", bobMe.Workspaces)
	}
	ws := bobMe.Workspaces[0]
	if len(ws.PinnedApps) != 1 || ws.PinnedApps[0].AppName != "controlTower" || ws.PinnedApps[0].PageID != "overview" {
		t.Fatalf("expected only controlTower/overview pinned for bob, got %+v", ws.PinnedApps)
	}
	if len(ws.PinnedReports) != 2 {
		t.Fatalf("expected 2 visible reports for bob (rpt_secret stripped), got %+v", ws.PinnedReports)
	}
	if len(ws.PinnedBoards) != 1 || ws.PinnedBoards[0].BoardID != "qvb_ops" {
		t.Fatalf("expected 1 visible pinned board qvb_ops for bob (qvb_secret stripped), got %+v", ws.PinnedBoards)
	}
	if len(ws.PinnedAgents) != 1 || ws.PinnedAgents[0].AgentName != "supplyCopilot" {
		t.Fatalf("expected 1 valid pinned agent for bob, got %+v", ws.PinnedAgents)
	}
	if ws.DefaultItem != nil {
		t.Fatalf("expected stripped defaultItem to be cleared, got %+v", ws.DefaultItem)
	}

	// Bob calls GET /api/v1/portal/search: returns ONLY caller-visible operational assets (zero admin routes, zero secret board/report).
	recSearch := doReq(http.MethodGet, "/api/v1/portal/search?q=Supply", "bob", "supply-ops", "", nil)
	if recSearch.Code != http.StatusOK {
		t.Fatalf("bob GET /portal/search = %d %s", recSearch.Code, recSearch.Body.String())
	}
	var searchResp struct {
		Query string            `json:"query"`
		Hits  []PortalSearchHit `json:"hits"`
	}
	if err := json.Unmarshal(recSearch.Body.Bytes(), &searchResp); err != nil {
		t.Fatalf("unmarshal /portal/search: %v", err)
	}
	foundBoard := false
	for _, hit := range searchResp.Hits {
		if hit.Kind != "app" && hit.Kind != "report" && hit.Kind != "board" && hit.Kind != "agent" {
			t.Fatalf("portal search leaked non-operational kind: %+v", hit)
		}
		if hit.ResourceID == "qvb_secret" || hit.ResourceID == "rpt_secret" || hit.ResourceID == "restrictedBoard" {
			t.Fatalf("portal search leaked unauthorized asset: %+v", hit)
		}
		if hit.Kind == "board" && hit.ResourceID == "qvb_ops" {
			foundBoard = true
		}
	}
	if !foundBoard {
		t.Fatalf("expected qvb_ops board in /portal/search hits, got %+v", searchResp.Hits)
	}

	// Admin (alice with SECRET marking) calls GET /api/v1/portal/me:
	// - IsAdmin=true, DefaultMode="console", CanSwitchConsole=true
	// - Sees both workspaces + rpt_secret + restrictedBoard.
	recAlice := doReq(http.MethodGet, "/api/v1/portal/me", "alice", "platform_admin", "CLASSIFICATION:SECRET", nil)
	if recAlice.Code != http.StatusOK {
		t.Fatalf("alice GET /portal/me = %d %s", recAlice.Code, recAlice.Body.String())
	}
	var aliceMe PortalMeResponse
	if err := json.Unmarshal(recAlice.Body.Bytes(), &aliceMe); err != nil {
		t.Fatalf("unmarshal alice /portal/me: %v", err)
	}
	if !aliceMe.IsAdmin || aliceMe.DefaultMode != "console" || !aliceMe.CanSwitchConsole {
		t.Fatalf("unexpected alice portal mode: %+v", aliceMe)
	}
	if len(aliceMe.Workspaces) != 2 {
		t.Fatalf("expected 2 workspaces for admin alice, got %d", len(aliceMe.Workspaces))
	}

	// Admin updates and deletes workspace.
	recUpd := doReq(http.MethodPut, "/api/v1/portal/workspaces/"+created.ID, "alice", "platform_admin", "", map[string]any{
		"slug":               "supply-ops-desk",
		"displayName":        "Updated Supply Ops Desk",
		"targetGroups":       []string{"supply-ops"},
		"allowConsoleSwitch": true,
		"showInbox":          true,
	})
	if recUpd.Code != http.StatusOK {
		t.Fatalf("admin PUT /workspaces = %d %s", recUpd.Code, recUpd.Body.String())
	}
	recDel := doReq(http.MethodDelete, "/api/v1/portal/workspaces/"+created.ID, "alice", "platform_admin", "", nil)
	if recDel.Code != http.StatusOK {
		t.Fatalf("admin DELETE /workspaces = %d %s", recDel.Code, recDel.Body.String())
	}
}
