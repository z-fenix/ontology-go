package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestParseCommentMentions(t *testing.T) {
	body := "请 @bob 和 @group:qa_reviewers 复核，联系 ops@example.com，另外 @bob 与 (@carol.lin) 已确认。"
	all, users, groups := ParseCommentMentions(body)
	wantAll := []string{"bob", "group:qa_reviewers", "carol.lin"}
	wantUsers := []string{"bob", "carol.lin"}
	wantGroups := []string{"qa_reviewers"}
	if !reflect.DeepEqual(all, wantAll) {
		t.Fatalf("all mentions = %v, want %v", all, wantAll)
	}
	if !reflect.DeepEqual(users, wantUsers) {
		t.Fatalf("users = %v, want %v", users, wantUsers)
	}
	if !reflect.DeepEqual(groups, wantGroups) {
		t.Fatalf("groups = %v, want %v", groups, wantGroups)
	}
}

func buildCommentsTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"wo.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  primaryKey: woId
  titleProperty: title
  markings: [COMPARTMENT:MRO_OPS]
  authz:
    fgaType: work_order
  properties:
    woId: { type: string, required: true }
    title: { type: string, required: true }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load spec: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile spec: %v", cd)
	}
	ont.Version = 1
	return ont
}

func TestObjectCommentsPermissionsMentionsAndStrictRLS(t *testing.T) {
	pool := openQueryTestPGPool(t)
	ont := buildCommentsTestOntology(t)

	orgAlpha := "org_cmt_alpha_" + time.Now().Format("150405")
	orgBeta := "org_cmt_beta_" + time.Now().Format("150405")
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgAlpha), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgBeta), true)
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("strict RLS check failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.object_comment WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM notify.inbox_item WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
	})

	store := &memObjStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "WorkOrder", PK: "WO-77"}: {
				Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-77"},
				RID:      "ri.obj.WorkOrder.WO-77",
				Version:  1,
				Markings: []string{"COMPARTMENT:MRO_OPS"},
				Props:    map[string]any{"woId": "WO-77", "title": "Replace fuel pump"},
			},
		},
	}
	// OpenFGA grants viewer on WO-77 (scoped to orgAlpha) to alice, bob, dave, and admin_u — NOT eve.
	woObj := authz.ObjectName(ctxAlpha, "work_order", "WO-77")
	fga := mapAuthorizer{
		"user:alice|viewer|" + woObj:   true,
		"user:bob|viewer|" + woObj:     true,
		"user:carol|viewer|" + woObj:   true,
		"user:dave|viewer|" + woObj:    true,
		"user:frank|viewer|" + woObj:   true,
		"user:admin_u|viewer|" + woObj: true,
	}
	notifyStore := notify.NewPGStore(pool)
	resolver := &notify.StaticRecipientResolver{
		UsersByGroup: map[string][]notify.ResolvedRecipient{
			"qa_reviewers": {{UserID: "carol", DisplayName: "Carol QA"}},
		},
	}
	notifySvc := notify.NewService(notifyStore, resolver, nil, nil)
	cmtStore := NewPGCommentStore(pool)

	h := &Handler{
		Service: &Service{
			Ontologies: fixedOntSource{ont},
			Store:      store,
			Authz:      fga,
			Comments:   cmtStore,
			Notify:     notifySvc,
			RecipientAuth: &StaticRecipientAuthResolver{
				UsersByID: map[string]RecipientAuthProfile{
					"bob":   {UserID: "bob", Clearance: "INTERNAL", Markings: []string{"COMPARTMENT:MRO_OPS"}},
					"carol": {UserID: "carol", Groups: []string{"qa_reviewers"}, Clearance: "INTERNAL", Markings: []string{"COMPARTMENT:MRO_OPS"}},
					"frank": {UserID: "frank", Clearance: "INTERNAL", Markings: []string{"COMPARTMENT:MRO_OPS"}},
					"eve":   {UserID: "eve", Clearance: "INTERNAL", Markings: []string{}},
				},
				UsersByGroup: map[string][]RecipientAuthProfile{
					"qa_reviewers": {{UserID: "carol", Groups: []string{"qa_reviewers"}, Clearance: "INTERNAL", Markings: []string{"COMPARTMENT:MRO_OPS"}}},
				},
			},
		},
		Ontology: "mro",
		Auth:     auth.HeaderAuthenticator{},
	}
	router := h.Routes()

	doReq := func(method, path, orgID, actor, markings, roles string, payload any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if payload != nil {
			_ = json.NewEncoder(&buf).Encode(payload)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Org-Id", orgID)
		req.Header.Set("X-Actor", actor)
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		if roles != "" {
			req.Header.Set("X-Actor-Roles", roles)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	baseURL := "/api/v1/ontologies/mro/objects/WorkOrder/WO-77/comments"

	// 1. Authorized user alice posts comment mentioning @bob, @group:qa_reviewers, unauthorized @eve, and herself (@alice).
	createRec := doReq(http.MethodPost, baseURL, orgAlpha, "alice", "COMPARTMENT:MRO_OPS", "", map[string]any{
		"body": "Please double-check torque spec @bob, @group:qa_reviewers, and @eve (ignore ops@example.com, self @alice).",
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create comment status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	var createOut struct {
		Comment       ObjectComment `json:"comment"`
		NotifiedCount int           `json:"notifiedCount"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &createOut)
	if createOut.Comment.ID == "" || createOut.NotifiedCount != 2 {
		t.Fatalf("expected comment + 2 notified recipients (bob, carol; excluding alice), got %+v", createOut)
	}

	// Verify real PG 19 COMMENT_MENTION notifications for bob and carol, and NONE for alice.
	bobInbox, _, err := notifyStore.ListInbox(ctxAlpha, "bob", notify.InboxFilter{Category: notify.CategoryCommentMention})
	if err != nil || len(bobInbox) != 1 || !strings.Contains(bobInbox[0].DeepLink, "page=object-explorer") || !strings.Contains(bobInbox[0].DeepLink, "tab=comments") {
		t.Fatalf("unexpected bob inbox: %+v err=%v", bobInbox, err)
	}
	carolInbox, _, err := notifyStore.ListInbox(ctxAlpha, "carol", notify.InboxFilter{Category: notify.CategoryCommentMention})
	if err != nil || len(carolInbox) != 1 {
		t.Fatalf("expected group member carol to receive COMMENT_MENTION, got %+v err=%v", carolInbox, err)
	}
	aliceInbox, _, _ := notifyStore.ListInbox(ctxAlpha, "alice", notify.InboxFilter{Category: notify.CategoryCommentMention})
	if len(aliceInbox) != 0 {
		t.Fatalf("author alice must not receive self-mention notification, got %+v", aliceInbox)
	}

	// 2. Unauthorized user eve (no OpenFGA viewer) MUST NOT read or post comments (returns 404).
	if r := doReq(http.MethodGet, baseURL, orgAlpha, "eve", "COMPARTMENT:MRO_OPS", "", nil); r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
		t.Fatalf("expected unauthorized eve GET to be denied (404/403), got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(http.MethodPost, baseURL, orgAlpha, "eve", "COMPARTMENT:MRO_OPS", "", map[string]any{"body": "hijack"}); r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
		t.Fatalf("expected unauthorized eve POST to be denied (404/403), got %d %s", r.Code, r.Body.String())
	}

	// 3. User dave (has viewer, lacks required CBAC Marking COMPARTMENT:MRO_OPS) MUST NOT read or post comments.
	if r := doReq(http.MethodGet, baseURL, orgAlpha, "dave", "", "", nil); r.Code != http.StatusNotFound && r.Code != http.StatusForbidden {
		t.Fatalf("expected unmarked dave GET to be denied (404/403), got %d %s", r.Code, r.Body.String())
	}

	// 4. Authorized bob can post a threaded reply, but CANNOT edit or delete alice's comment (403).
	replyRec := doReq(http.MethodPost, baseURL, orgAlpha, "bob", "COMPARTMENT:MRO_OPS", "", map[string]any{
		"body":     "Verified torque spec on bay 3.",
		"parentId": createOut.Comment.ID,
	})
	if replyRec.Code != http.StatusCreated {
		t.Fatalf("bob reply status=%d body=%s", replyRec.Code, replyRec.Body.String())
	}
	if r := doReq(http.MethodPatch, baseURL+"/"+createOut.Comment.ID, orgAlpha, "bob", "COMPARTMENT:MRO_OPS", "", map[string]any{"body": "tamper"}); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when bob edits alice's comment, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(http.MethodDelete, baseURL+"/"+createOut.Comment.ID, orgAlpha, "bob", "COMPARTMENT:MRO_OPS", "", nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when bob deletes alice's comment, got %d %s", r.Code, r.Body.String())
	}

	// 5. Author alice can edit her comment and newly added @frank receives a notification.
	editRec := doReq(http.MethodPatch, baseURL+"/"+createOut.Comment.ID, orgAlpha, "alice", "COMPARTMENT:MRO_OPS", "", map[string]any{
		"body": "Updated note for @bob and newly added @frank.",
	})
	if editRec.Code != http.StatusOK {
		t.Fatalf("alice edit status=%d body=%s", editRec.Code, editRec.Body.String())
	}
	var editOut struct {
		Comment       ObjectComment `json:"comment"`
		NotifiedCount int           `json:"notifiedCount"`
	}
	_ = json.Unmarshal(editRec.Body.Bytes(), &editOut)
	if editOut.Comment.EditedAt == nil || editOut.NotifiedCount != 1 {
		t.Fatalf("expected editedAt set and 1 newly notified user (frank), got %+v", editOut)
	}

	// 6. Strict PG 19 RLS: orgBeta cannot see orgAlpha's comments.
	betaComments, err := cmtStore.ListComments(ctxBeta, "mro", "WorkOrder", "WO-77", 50)
	if err != nil || len(betaComments) != 0 {
		t.Fatalf("strict RLS violation: orgBeta read orgAlpha comments: %+v err=%v", betaComments, err)
	}

	// 7. Ontology admin can soft-delete alice's comment; list returns only bob's remaining reply.
	delRec := doReq(http.MethodDelete, baseURL+"/"+createOut.Comment.ID, orgAlpha, "admin_u", "COMPARTMENT:MRO_OPS", "ontology_admin", nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("admin delete status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	listRec := doReq(http.MethodGet, baseURL, orgAlpha, "alice", "COMPARTMENT:MRO_OPS", "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list comments status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listOut struct {
		Comments []ObjectComment `json:"comments"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listOut)
	if len(listOut.Comments) != 1 || listOut.Comments[0].AuthorID != "bob" {
		t.Fatalf("expected 1 remaining comment (bob's reply), got %+v", listOut.Comments)
	}
}
