package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupSCIMTestServer(t *testing.T) (*Service, *MemStore, http.Handler, string) {
	t.Helper()
	ctx := context.Background()
	store := NewMemStore()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := NewSecretBox(key)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://iam.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertOrganization(ctx, &Organization{ID: "default", Name: "default", DisplayName: "Default", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertOrganization(ctx, &Organization{ID: "org-beta", Name: "org-beta", DisplayName: "Beta Org", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertUser(ctx, &User{ID: "u-admin", OrgID: "default", Username: "admin", DisplayName: "Admin", Status: UserStatusActive}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRole(ctx, &Role{ID: "r-admin", OrgID: "default", Name: "platform_admin", DisplayName: "Platform Admin"}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddRoleAssignment(ctx, RoleAssignment{RoleID: "r-admin", SubjectType: "user", SubjectID: "u-admin"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.ResolveIdentity(ctx, "u-admin")
	if err != nil {
		t.Fatal(err)
	}
	tokResp, err := svc.IssueTokens(ctx, res, IssueOptions{ClientID: "ontology-console", Scopes: []string{"openid", "profile", "iam:admin"}})
	if err != nil {
		t.Fatal(err)
	}
	adminJWT := tokResp.AccessToken
	h := NewHandler(svc)
	return svc, store, h.Routes(), adminJWT
}

func doSCIMReq(t *testing.T, handler http.Handler, method, path, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", SCIMContentType)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func TestSCIMDiscoveryTokenLifecycleAndRFC7644UsersGroups(t *testing.T) {
	svc, store, handler, adminJWT := setupSCIMTestServer(t)
	ctx := context.Background()

	// 1. Discovery endpoints return application/scim+json metadata.
	for _, ep := range []string{"/scim/v2/ServiceProviderConfig", "/scim/v2/Schemas", "/scim/v2/ResourceTypes"} {
		rr := doSCIMReq(t, handler, http.MethodGet, ep, "", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s = %d body=%s", ep, rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Header().Get("Content-Type"), "application/scim+json") {
			t.Fatalf("GET %s unexpected content-type %q", ep, rr.Header().Get("Content-Type"))
		}
	}

	// 2. Unauthenticated /Users call rejected with RFC 7644 401 Error JSON.
	if rr := doSCIMReq(t, handler, http.MethodGet, "/scim/v2/Users", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without SCIM bearer, got %d", rr.Code)
	}

	// 3. Issue SCIM bearer tokens for default & org-beta via IAM Admin API.
	createResp := doSCIMReq(t, handler, http.MethodPost, "/api/v1/iam/scim/tokens", adminJWT, map[string]any{
		"orgId":         "default",
		"name":          "okta-prod",
		"description":   "Okta SCIM sync",
		"expiresInDays": 90,
	})
	if createResp.Code != http.StatusCreated {
		t.Fatalf("create SCIM token = %d body=%s", createResp.Code, createResp.Body.String())
	}
	var issued struct {
		Token    SCIMToken `json:"token"`
		Secret   string    `json:"secret"`
		Endpoint string    `json:"endpoint"`
	}
	if err := json.Unmarshal(createResp.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(issued.Secret, "onto_scim_") || issued.Token.ID == "" {
		t.Fatalf("unexpected issued SCIM token: %+v", issued)
	}
	_, betaSecret, err := svc.CreateSCIMToken(ctx, "org-beta", "entra-beta", "Beta sync", "admin", 30, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Listing tokens must NEVER leak secret or hash.
	listTokResp := doSCIMReq(t, handler, http.MethodGet, "/api/v1/iam/scim/tokens?orgId=default", adminJWT, nil)
	if listTokResp.Code != http.StatusOK || strings.Contains(listTokResp.Body.String(), issued.Secret) {
		t.Fatalf("token list failed or leaked secret: %d %s", listTokResp.Code, listTokResp.Body.String())
	}

	// 4. POST /scim/v2/Users with Enterprise User extension.
	active := true
	createUserResp := doSCIMReq(t, handler, http.MethodPost, "/scim/v2/Users", issued.Secret, map[string]any{
		"schemas":     []string{SCIMSchemaUser, SCIMSchemaEnterpriseUser},
		"externalId":  "ext-emp-001",
		"userName":    "scim.alice@acme.test",
		"displayName": "Alice SCIM",
		"title":       "Reliability Engineer",
		"active":      active,
		"emails":      []map[string]any{{"value": "alice@acme.test", "type": "work", "primary": true}},
		SCIMSchemaEnterpriseUser: map[string]any{
			"employeeNumber": "E-1001",
			"department":     "Aviation MRO",
			"costCenter":     "CC-42",
			"organization":   "Acme Aero",
		},
	})
	if createUserResp.Code != http.StatusCreated {
		t.Fatalf("POST /scim/v2/Users = %d body=%s", createUserResp.Code, createUserResp.Body.String())
	}
	var alice scimUserResource
	if err := json.Unmarshal(createUserResp.Body.Bytes(), &alice); err != nil {
		t.Fatal(err)
	}
	if alice.ID == "" || alice.ExternalID != "ext-emp-001" || alice.Enterprise == nil || alice.Enterprise.Department != "Aviation MRO" {
		t.Fatalf("unexpected created SCIM user: %+v", alice)
	}
	// Verify zero plaintext password stored.
	storedAlice, err := store.GetUser(ctx, alice.ID)
	if err != nil || storedAlice.PasswordHash != "" {
		t.Fatalf("SCIM user must have empty PasswordHash, got %+v err=%v", storedAlice, err)
	}

	// Duplicate userName or externalId returns 409 uniqueness.
	dupResp := doSCIMReq(t, handler, http.MethodPost, "/scim/v2/Users", issued.Secret, map[string]any{
		"userName": "scim.alice@acme.test",
	})
	if dupResp.Code != http.StatusConflict || !strings.Contains(dupResp.Body.String(), `"uniqueness"`) {
		t.Fatalf("expected 409 uniqueness on duplicate userName, got %d %s", dupResp.Code, dupResp.Body.String())
	}
	dupExtResp := doSCIMReq(t, handler, http.MethodPost, "/scim/v2/Users", issued.Secret, map[string]any{
		"userName":   "another@acme.test",
		"externalId": "ext-emp-001",
	})
	if dupExtResp.Code != http.StatusConflict || !strings.Contains(dupExtResp.Body.String(), `"uniqueness"`) {
		t.Fatalf("expected 409 uniqueness on duplicate externalId, got %d %s", dupExtResp.Code, dupExtResp.Body.String())
	}

	// Create second user Bob for group membership & DELETE test.
	bobResp := doSCIMReq(t, handler, http.MethodPost, "/scim/v2/Users", issued.Secret, map[string]any{
		"userName":    "scim.bob@acme.test",
		"externalId":  "ext-emp-002",
		"displayName": "Bob SCIM",
		"emails":      []map[string]any{{"value": "bob@acme.test", "primary": true}},
	})
	if bobResp.Code != http.StatusCreated {
		t.Fatalf("create bob = %d %s", bobResp.Code, bobResp.Body.String())
	}
	var bob scimUserResource
	_ = json.Unmarshal(bobResp.Body.Bytes(), &bob)

	// 5. Filter & pagination tests.
	filterResp := doSCIMReq(t, handler, http.MethodGet, `/scim/v2/Users?filter=externalId+eq+%22ext-emp-001%22+and+active+eq+true`, issued.Secret, nil)
	if filterResp.Code != http.StatusOK {
		t.Fatalf("filter users = %d %s", filterResp.Code, filterResp.Body.String())
	}
	var listRes struct {
		TotalResults int                `json:"totalResults"`
		ItemsPerPage int                `json:"itemsPerPage"`
		Resources    []scimUserResource `json:"Resources"`
	}
	_ = json.Unmarshal(filterResp.Body.Bytes(), &listRes)
	if listRes.TotalResults != 1 || len(listRes.Resources) != 1 || listRes.Resources[0].ID != alice.ID {
		t.Fatalf("unexpected filter result: %+v", listRes)
	}
	badFilterResp := doSCIMReq(t, handler, http.MethodGet, `/scim/v2/Users?filter=not_valid_syntax`, issued.Secret, nil)
	if badFilterResp.Code != http.StatusBadRequest || !strings.Contains(badFilterResp.Body.String(), `"invalidFilter"`) {
		t.Fatalf("expected 400 invalidFilter, got %d %s", badFilterResp.Code, badFilterResp.Body.String())
	}

	// 6. Cross-tenant isolation: beta token CANNOT read or touch default org's Alice.
	if crossResp := doSCIMReq(t, handler, http.MethodGet, "/scim/v2/Users/"+alice.ID, betaSecret, nil); crossResp.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant GET user must return 404, got %d", crossResp.Code)
	}

	// 7. Groups CRUD & incremental PatchOp add/remove members.
	grpCreate := doSCIMReq(t, handler, http.MethodPost, "/scim/v2/Groups", issued.Secret, map[string]any{
		"schemas":     []string{SCIMSchemaGroup},
		"externalId":  "ext-grp-ops",
		"displayName": "Flight Ops",
		"members":     []map[string]any{{"value": alice.ID}},
	})
	if grpCreate.Code != http.StatusCreated {
		t.Fatalf("create group = %d %s", grpCreate.Code, grpCreate.Body.String())
	}
	var grp scimGroupResource
	_ = json.Unmarshal(grpCreate.Body.Bytes(), &grp)
	if len(grp.Members) != 1 || grp.Members[0].Value != alice.ID {
		t.Fatalf("expected 1 initial group member, got %+v", grp)
	}

	// PatchOp add Bob, then remove Alice using value-path filter syntax.
	grpPatchAdd := doSCIMReq(t, handler, http.MethodPatch, "/scim/v2/Groups/"+grp.ID, issued.Secret, map[string]any{
		"schemas": []string{SCIMSchemaPatchOp},
		"Operations": []map[string]any{
			{"op": "add", "path": "members", "value": []map[string]any{{"value": bob.ID}}},
		},
	})
	if grpPatchAdd.Code != http.StatusOK {
		t.Fatalf("patch add member = %d %s", grpPatchAdd.Code, grpPatchAdd.Body.String())
	}
	_ = json.Unmarshal(grpPatchAdd.Body.Bytes(), &grp)
	if len(grp.Members) != 2 {
		t.Fatalf("expected 2 members after add, got %+v", grp.Members)
	}

	grpPatchRem := doSCIMReq(t, handler, http.MethodPatch, "/scim/v2/Groups/"+grp.ID, issued.Secret, map[string]any{
		"schemas": []string{SCIMSchemaPatchOp},
		"Operations": []map[string]any{
			{"op": "remove", "path": `members[value eq "` + alice.ID + `"]`},
		},
	})
	if grpPatchRem.Code != http.StatusOK {
		t.Fatalf("patch remove member = %d %s", grpPatchRem.Code, grpPatchRem.Body.String())
	}
	_ = json.Unmarshal(grpPatchRem.Body.Bytes(), &grp)
	if len(grp.Members) != 1 || grp.Members[0].Value != bob.ID {
		t.Fatalf("expected only Bob remaining, got %+v", grp.Members)
	}

	// Cross-tenant group creation referencing default org's Alice must fail.
	crossGrp := doSCIMReq(t, handler, http.MethodPost, "/scim/v2/Groups", betaSecret, map[string]any{
		"displayName": "Beta Hijack",
		"members":     []map[string]any{{"value": alice.ID}},
	})
	if crossGrp.Code != http.StatusBadRequest {
		t.Fatalf("cross-tenant member binding must fail with 400, got %d %s", crossGrp.Code, crossGrp.Body.String())
	}

	// 8. Deactivation via PATCH active=false immediately revokes ALL sessions AND PATs!
	sessA := &Session{ID: "sess-a1", UserID: alice.ID, OrgID: "default", ExpiresAt: time.Now().UTC().Add(time.Hour)}
	patA := &PersonalAccessToken{ID: "pat-a1", UserID: alice.ID, OrgID: "default", Name: "cli", Prefix: "onto_pat_1", TokenHash: "hash-a1"}
	_ = store.CreateSession(ctx, sessA)
	_ = store.CreatePAT(ctx, patA)

	patchDeact := doSCIMReq(t, handler, http.MethodPatch, "/scim/v2/Users/"+alice.ID, issued.Secret, map[string]any{
		"schemas": []string{SCIMSchemaPatchOp},
		"Operations": []map[string]any{
			{"op": "replace", "path": "active", "value": false},
		},
	})
	if patchDeact.Code != http.StatusOK {
		t.Fatalf("patch active=false = %d %s", patchDeact.Code, patchDeact.Body.String())
	}
	uAlice, _ := store.GetUser(ctx, alice.ID)
	if uAlice.Status != UserStatusDisabled {
		t.Fatalf("expected DISABLED after active=false, got %s", uAlice.Status)
	}
	activeSessA, _ := store.ListSessions(ctx, alice.ID, true)
	if len(activeSessA) != 0 {
		t.Fatalf("expected all active sessions revoked on active=false, got %d", len(activeSessA))
	}
	patsA, _ := store.ListPATs(ctx, alice.ID)
	if len(patsA) != 1 || patsA[0].RevokedAt == nil {
		t.Fatalf("expected PAT revoked on active=false, got %+v", patsA)
	}

	// 9. DELETE /scim/v2/Users/{id} soft-disables Bob and immediately revokes sessions & PATs.
	_ = store.CreateSession(ctx, &Session{ID: "sess-b1", UserID: bob.ID, OrgID: "default", ExpiresAt: time.Now().UTC().Add(time.Hour)})
	_ = store.CreatePAT(ctx, &PersonalAccessToken{ID: "pat-b1", UserID: bob.ID, OrgID: "default", Name: "cli-b", Prefix: "onto_pat_2", TokenHash: "hash-b1"})
	delBob := doSCIMReq(t, handler, http.MethodDelete, "/scim/v2/Users/"+bob.ID, issued.Secret, nil)
	if delBob.Code != http.StatusNoContent {
		t.Fatalf("DELETE user = %d %s", delBob.Code, delBob.Body.String())
	}
	uBob, _ := store.GetUser(ctx, bob.ID)
	if uBob.Status != UserStatusDisabled {
		t.Fatalf("DELETE user must soft-disable, got %s", uBob.Status)
	}
	if sB, _ := store.ListSessions(ctx, bob.ID, true); len(sB) != 0 {
		t.Fatalf("expected Bob sessions revoked on DELETE")
	}
	if pB, _ := store.ListPATs(ctx, bob.ID); len(pB) != 1 || pB[0].RevokedAt == nil {
		t.Fatalf("expected Bob PAT revoked on DELETE")
	}

	// 10. Revoking SCIM token immediately blocks subsequent SCIM requests & writes audit trail.
	revResp := doSCIMReq(t, handler, http.MethodDelete, "/api/v1/iam/scim/tokens/"+issued.Token.ID+"?orgId=default", adminJWT, nil)
	if revResp.Code != http.StatusOK {
		t.Fatalf("revoke SCIM token = %d %s", revResp.Code, revResp.Body.String())
	}
	if afterRev := doSCIMReq(t, handler, http.MethodGet, "/scim/v2/Users", issued.Secret, nil); afterRev.Code != http.StatusUnauthorized {
		t.Fatalf("revoked SCIM token must return 401, got %d", afterRev.Code)
	}

	// Verify immutable iam.audit_log captured SCIM lifecycle actions.
	logs, err := store.ListAuditLogs(ctx, "default", 100, "", "")
	if err != nil {
		t.Fatal(err)
	}
	seenActions := map[string]bool{}
	for _, lg := range logs {
		seenActions[lg.Action] = true
	}
	for _, want := range []string{
		"scim.token_created", "scim.user_created", "scim.user_patched", "scim.user_deactivated",
		"scim.group_created", "scim.group_patched", "scim.token_revoked",
	} {
		if !seenActions[want] {
			t.Errorf("missing expected audit action %q in iam.audit_log", want)
		}
	}
}
