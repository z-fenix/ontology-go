package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEpisodicMemoryMonotonicMarkingsDualModeCBACAndErasure(t *testing.T) {
	store := NewMemoryStore()
	rt := NewRuntime(store, nil, &ProviderRouter{}, RuntimeConfig{
		AdminGroups: []string{"sys_admin"},
	})
	h := &Handler{Runtime: rt}
	router := h.Routes()

	// Seed a session whose read tools accumulated COMPARTMENT:EXPORT_A and ORGANIZATION:NORTH.
	sess := &Session{
		SessionID: "sess_ep_1",
		OrgID:     "default",
		Ontology:  "mro",
		ActorID:   "alice",
		Markings:  []string{"COMPARTMENT:EXPORT_A", "ORGANIZATION:NORTH"},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.CreateSession(context.Background(), sess); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	doReq := func(method, path, actor, groups, markings, just string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("X-Actor", actor)
		if groups != "" {
			req.Header.Set("X-Actor-Groups", groups)
		}
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		if just != "" {
			req.Header.Set("X-Justification", just)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Create episodic memory linked to sess_ep_1 -> inherits BOTH caller & session markings monotonically.
	rec := doReq(http.MethodPost, "/api/v1/agent/episodic-memory", "alice", "sys_admin", "COMPARTMENT:FINANCE,ORGANIZATION:NORTH", "", map[string]any{
		"ontology":         "mro",
		"scope":            "OBJECT",
		"anchorObjectType": "WorkOrder",
		"anchorObjectPk":   "WO-42",
		"summary":          "Hydraulic seal vendor preference",
		"content":          "Always check torque logs on WO-42 before dispatch.",
		"sessionId":        "sess_ep_1",
		"ttlHours":         24,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create episodic memory: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created EpisodicMemory
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	markSet := map[string]bool{}
	for _, m := range created.Markings {
		markSet[m] = true
	}
	for _, want := range []string{"COMPARTMENT:EXPORT_A", "COMPARTMENT:FINANCE", "ORGANIZATION:NORTH"} {
		if !markSet[want] {
			t.Fatalf("expected inherited marking %s in %v", want, created.Markings)
		}
	}

	// 2. Attempt to downgrade markings via PUT with empty markings -> existing markings MUST remain monotonically.
	upd := doReq(http.MethodPut, "/api/v1/agent/episodic-memory/"+created.ID, "alice", "sys_admin", "COMPARTMENT:EXPORT_A,COMPARTMENT:FINANCE,ORGANIZATION:NORTH", "", map[string]any{
		"summary":  "Updated hydraulic checklist",
		"markings": []string{},
	})
	if upd.Code != http.StatusOK {
		t.Fatalf("update episodic memory: status=%d body=%s", upd.Code, upd.Body.String())
	}
	var updated EpisodicMemory
	_ = json.Unmarshal(upd.Body.Bytes(), &updated)
	if len(updated.Markings) != 3 {
		t.Fatalf("monotonic marking invariant violated: got %v", updated.Markings)
	}

	// 3. Retrieval enforces dual-mode CBAC Markings: caller missing COMPARTMENT:EXPORT_A sees 0 memories.
	listDenied := doReq(http.MethodGet, "/api/v1/agent/episodic-memory?ontology=mro&anchorObjectType=WorkOrder&anchorObjectPk=WO-42", "bob", "", "COMPARTMENT:FINANCE,ORGANIZATION:NORTH", "", nil)
	var deniedOut struct{ Memories []EpisodicMemory }
	_ = json.Unmarshal(listDenied.Body.Bytes(), &deniedOut)
	if len(deniedOut.Memories) != 0 {
		t.Fatalf("bob without COMPARTMENT:EXPORT_A must not see memory, got %+v", deniedOut.Memories)
	}

	// Caller with all required markings sees it.
	listOK := doReq(http.MethodGet, "/api/v1/agent/episodic-memory?ontology=mro&anchorObjectType=WorkOrder&anchorObjectPk=WO-42", "alice", "", "COMPARTMENT:EXPORT_A,COMPARTMENT:FINANCE,ORGANIZATION:NORTH", "", nil)
	var okOut struct{ Memories []EpisodicMemory }
	_ = json.Unmarshal(listOK.Body.Bytes(), &okOut)
	if len(okOut.Memories) != 1 || okOut.Memories[0].ID != created.ID {
		t.Fatalf("alice should see episodic memory, got %+v", okOut.Memories)
	}

	// 4. Bulk physical erasure requires HTTP 428 X-Justification (>=12 chars), then deletes cleanly.
	noJust := doReq(http.MethodPost, "/api/v1/agent/episodic-memory/erase", "alice", "sys_admin", "", "", map[string]any{
		"userId": "alice",
	})
	if noJust.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 without justification, got %d %s", noJust.Code, noJust.Body.String())
	}
	erased := doReq(http.MethodPost, "/api/v1/agent/episodic-memory/erase", "alice", "sys_admin", "", "GDPR Article 17 subject episodic memory erasure", map[string]any{
		"userId": "alice",
	})
	if erased.Code != http.StatusOK {
		t.Fatalf("expected 200 on bulk erase, got %d %s", erased.Code, erased.Body.String())
	}
	var eraseRes struct{ ErasedCount int64 }
	_ = json.Unmarshal(erased.Body.Bytes(), &eraseRes)
	if eraseRes.ErasedCount != 1 {
		t.Fatalf("expected erasedCount=1, got %d", eraseRes.ErasedCount)
	}
}
