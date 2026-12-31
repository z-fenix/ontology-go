package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type memCommentStore struct {
	comments []ObjectComment
}

func (m *memCommentStore) ListComments(_ context.Context, ont, ot, pk string, _ int) ([]ObjectComment, error) {
	out := []ObjectComment{}
	for _, c := range m.comments {
		if c.Ontology == ont && c.ObjectType == ot && c.ObjectPK == pk {
			out = append(out, c)
		}
	}
	return out, nil
}
func (m *memCommentStore) GetComment(_ context.Context, ont, ot, pk, id string) (*ObjectComment, error) {
	for i := range m.comments {
		if m.comments[i].ID == id && m.comments[i].Ontology == ont && m.comments[i].ObjectType == ot && m.comments[i].ObjectPK == pk {
			cp := m.comments[i]
			return &cp, nil
		}
	}
	return nil, http.ErrNoLocation
}
func (m *memCommentStore) CreateComment(_ context.Context, c ObjectComment) (*ObjectComment, error) {
	c.ID = "cmt_test_1"
	c.CreatedAt = time.Now().UTC()
	c.UpdatedAt = c.CreatedAt
	m.comments = append(m.comments, c)
	cp := c
	return &cp, nil
}
func (m *memCommentStore) UpdateComment(_ context.Context, _, _, _, id, body string, mentions []string) (*ObjectComment, error) {
	for i := range m.comments {
		if m.comments[i].ID == id {
			m.comments[i].Body = body
			m.comments[i].Mentions = mentions
			cp := m.comments[i]
			return &cp, nil
		}
	}
	return nil, http.ErrNoLocation
}
func (m *memCommentStore) SoftDeleteComment(_ context.Context, _, _, _, _ string) error { return nil }

func TestPurposeBindingLayer9ExplainAndCommentAntiExfiltration(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "health",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"PatientRecord": {
				APIName:         "PatientRecord",
				PrimaryKey:      "id",
				TitleProperty:   "name",
				RequirePurpose:  true,
				AllowedPurposes: []string{"CLINICAL_CARE", "SAFETY_AUDIT"},
				PropertyOrder:   []string{"id", "name", "diagnosis"},
				Properties: map[string]*spec.Property{
					"id":   {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"name": {APIName: "name", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"diagnosis": {
						APIName:         "diagnosis",
						Type:            spec.TypeRef{Base: spec.TString},
						Sensitivity:     spec.SensInternal,
						RequirePurpose:  true,
						AllowedPurposes: []string{"CLINICAL_CARE"},
					},
				},
			},
		},
	}
	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:     objstore.ObjectRef{Type: "PatientRecord", PK: "P-1"},
				RID:     "ri.obj.patient.P-1",
				Version: 1,
				Props: map[string]any{
					"id":        "P-1",
					"name":      "Patient Alpha",
					"diagnosis": "Sensitive Diagnosis Details",
				},
			},
		},
	}
	readAudit := audit.NewMemoryReadAuditStore()
	notifyStore := notify.NewMemStore()
	notifySvc := notify.NewService(notifyStore, nil, nil, nil)

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{
			"sys_admin": spec.SensRestricted,
			"staff":     spec.SensInternal,
			"audit":     spec.SensInternal,
		},
		ReadAudit: readAudit,
		Comments:  &memCommentStore{},
		Notify:    notifySvc,
		RecipientAuth: &StaticRecipientAuthResolver{
			UsersByID: map[string]RecipientAuthProfile{
				"alice": {UserID: "alice", Groups: []string{"sys_admin"}, Clearance: "RESTRICTED", Purposes: []string{"CLINICAL_CARE", "SAFETY_AUDIT"}},
				"bob":   {UserID: "bob", Groups: []string{"staff"}, Clearance: "INTERNAL", Purposes: []string{}}, // lacks purpose!
				"carol": {UserID: "carol", Groups: []string{"audit"}, Clearance: "INTERNAL", Purposes: []string{"SAFETY_AUDIT"}},
			},
		},
	}
	h := &Handler{
		Service:          svc,
		AllowAnyOntology: true,
		Auth:             auth.HeaderAuthenticator{},
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path string, headers map[string]string, body any) (*http.Response, map[string]any) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Missing X-Onto-Purpose -> 403 PURPOSE_REQUIRED on Get & Search.
	resp, body := doReq("GET", "/api/v1/ontologies/health/objects/PatientRecord/P-1", map[string]string{"X-Actor": "carol"}, nil)
	if resp.StatusCode != http.StatusForbidden || body["errorCode"] != "PURPOSE_REQUIRED" {
		t.Fatalf("expected 403 PURPOSE_REQUIRED without X-Onto-Purpose, got %d %v", resp.StatusCode, body)
	}

	// 2. SAFETY_AUDIT allows ObjectType read, masks diagnosis property into __redacted, and blocks filtering on diagnosis!
	resp, body = doReq("GET", "/api/v1/ontologies/health/objects/PatientRecord/P-1", map[string]string{
		"X-Actor":                "carol",
		"X-Onto-Purpose":         "SAFETY_AUDIT",
		"X-Emergency-Session-Id": "emg_test_999",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with SAFETY_AUDIT, got %d %v", resp.StatusCode, body)
	}
	props := body["properties"].(map[string]any)
	if props["diagnosis"] != nil {
		t.Fatalf("expected diagnosis masked to nil under SAFETY_AUDIT, got %v", props["diagnosis"])
	}
	redRaw, _ := body["__redacted"].([]any)
	if len(redRaw) != 1 || redRaw[0] != "diagnosis" {
		t.Fatalf("expected __redacted=[diagnosis], got %v", redRaw)
	}

	// Verify read audit ledger captured BOTH purposeId and emergencySessionId!
	audits, _ := readAudit.ListReads(context.Background(), audit.ReadAuditFilter{OrgID: "default", EmergencySessionID: "emg_test_999"})
	if len(audits) == 0 || audits[0].PurposeID != "SAFETY_AUDIT" || audits[0].EmergencySessionID != "emg_test_999" {
		t.Fatalf("expected read_log stamped with SAFETY_AUDIT + emg_test_999, got %+v", audits)
	}

	// Filtering on diagnosis under SAFETY_AUDIT MUST be rejected with 403 PURPOSE_REQUIRED (anti-side-channel)!
	resp, body = doReq("POST", "/api/v1/ontologies/health/objects/PatientRecord/search", map[string]string{
		"X-Actor":        "carol",
		"X-Onto-Purpose": "SAFETY_AUDIT",
	}, map[string]any{
		"where": map[string]any{"eq": map[string]any{"field": "diagnosis", "value": "Sensitive Diagnosis Details"}},
	})
	if resp.StatusCode != http.StatusForbidden || body["errorCode"] != "PURPOSE_REQUIRED" {
		t.Fatalf("expected 403 PURPOSE_REQUIRED filtering purpose-protected property, got %d %v", resp.StatusCode, body)
	}

	// 3. Layer 9 purposeBinding in SecurityExplain reports PARTIAL for carol (SAFETY_AUDIT) and DENY for bob (no purpose).
	explainCarol, err := svc.ExplainObjectSecurity(context.Background(), Caller{
		ID:                 "alice",
		OrgID:              "default",
		Groups:             []string{"sys_admin"},
		Roles:              []string{"platform_admin"},
		AuthorizedPurposes: []string{"CLINICAL_CARE"},
	}, SecurityExplainRequest{
		UserID:     "carol",
		ObjectType: "PatientRecord",
		PK:         "P-1",
		Purpose:    "SAFETY_AUDIT",
	})
	if err != nil {
		t.Fatalf("ExplainObjectSecurity carol: %v", err)
	}
	if len(explainCarol.Layers) != 9 || explainCarol.Layers[8].Layer != "L9_PURPOSE_BINDING" || explainCarol.Layers[8].Status != LayerStatusPartial {
		t.Fatalf("expected Layer 9 L9_PURPOSE_BINDING PARTIAL for carol, got %+v", explainCarol.Layers)
	}
	explainBob, err := svc.ExplainObjectSecurity(context.Background(), Caller{
		ID:     "alice",
		OrgID:  "default",
		Groups: []string{"sys_admin"},
		Roles:  []string{"platform_admin"},
	}, SecurityExplainRequest{
		UserID:     "bob",
		ObjectType: "PatientRecord",
		PK:         "P-1",
	})
	if err != nil {
		t.Fatalf("ExplainObjectSecurity bob: %v", err)
	}
	if explainBob.Visible || explainBob.Layers[8].Status != LayerStatusDeny {
		t.Fatalf("expected Layer 9 L9_PURPOSE_BINDING DENY and visible=false for bob, got visible=%v layer=%+v", explainBob.Visible, explainBob.Layers[8])
	}

	// 4. @mention anti-exfiltration: alice mentions @bob (unauthorized) and @carol (authorized).
	//    Only carol must receive an inbox notification; bob must receive ZERO notifications!
	resp, cmtBody := doReq("POST", "/api/v1/ontologies/health/objects/PatientRecord/P-1/comments", map[string]string{
		"X-Actor":        "alice",
		"X-Onto-Purpose": "CLINICAL_CARE",
	}, map[string]any{
		"body": "Reviewing case with @bob and @carol urgently",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create comment expected 201, got %d %v", resp.StatusCode, cmtBody)
	}
	if notified := int(cmtBody["notifiedCount"].(float64)); notified != 1 {
		t.Fatalf("expected exactly 1 authorized @mention notification (carol only), got %d", notified)
	}
	bobInbox, _, _ := notifyStore.ListInbox(context.Background(), "bob", notify.InboxFilter{Limit: 20})
	if len(bobInbox) != 0 {
		t.Fatalf("SECURITY VIOLATION: unauthorized @bob received comment notification: %+v", bobInbox)
	}
	carolInbox, _, _ := notifyStore.ListInbox(context.Background(), "carol", notify.InboxFilter{Limit: 20})
	if len(carolInbox) != 1 {
		t.Fatalf("expected authorized @carol to receive 1 comment notification, got %d", len(carolInbox))
	}

	// 5. Listing comments on purpose-protected PatientRecord writes audit.read_log(channel='comments').
	resp, _ = doReq("GET", "/api/v1/ontologies/health/objects/PatientRecord/P-1/comments", map[string]string{
		"X-Actor":        "carol",
		"X-Onto-Purpose": "SAFETY_AUDIT",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list comments expected 200, got %d", resp.StatusCode)
	}
	cmtAudits, _ := readAudit.ListReads(context.Background(), audit.ReadAuditFilter{OrgID: "default", Channel: "comments"})
	if len(cmtAudits) == 0 || cmtAudits[0].Operation != "COMMENT_LIST" || cmtAudits[0].PurposeID != "SAFETY_AUDIT" {
		t.Fatalf("expected audit.read_log(channel='comments', purposeId='SAFETY_AUDIT'), got %+v", cmtAudits)
	}
	if !slices.Contains(cmtAudits[0].SamplePKs, "P-1") {
		t.Fatalf("expected SamplePKs to contain P-1, got %v", cmtAudits[0].SamplePKs)
	}
}
