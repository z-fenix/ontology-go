package graphqlgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestGraphQLEntityResolutionTriageQueriesAndMutations(t *testing.T) {
	ont := loadOntology(t)
	be := &fakeBackend{}
	h := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}

	exec := func(query string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if errs, _ := resp["errors"].([]any); len(errs) > 0 {
			t.Fatalf("GraphQL errors: %+v", errs)
		}
		data, _ := resp["data"].(map[string]any)
		return data
	}

	d1 := exec(`mutation { scanEntityDuplicates(objectType: "WorkOrder", maxObjects: 50000) { objectType scannedObjects newlyCreated suppressedDismissed } }`)
	scan := d1["scanEntityDuplicates"].(map[string]any)
	if scan["scannedObjects"].(float64) != 250 || scan["newlyCreated"].(float64) != 2 {
		t.Fatalf("unexpected scanEntityDuplicates: %+v", scan)
	}

	d2 := exec(`query { duplicateCandidates(objectType: "WorkOrder", status: "PENDING_REVIEW", limit: 20) { objectType status candidates { score status pairFingerprint fieldScores { property matcher score } } } }`)
	list := d2["duplicateCandidates"].(map[string]any)
	cands := list["candidates"].([]any)
	if len(cands) != 1 || cands[0].(map[string]any)["pairFingerprint"] != "fp-123" {
		t.Fatalf("unexpected duplicateCandidates: %+v", list)
	}

	d3 := exec(`mutation { dismissDuplicateCandidate(objectType: "WorkOrder", leftPk: "WO-1", rightPk: "WO-2", reason: "separate units") { status leftPk rightPk pairFingerprint } }`)
	dis := d3["dismissDuplicateCandidate"].(map[string]any)
	if dis["status"] != "DISMISSED" {
		t.Fatalf("unexpected dismissDuplicateCandidate: %+v", dis)
	}

	d4 := exec(`query { previewEntityMerge(objectType: "WorkOrder", targetPk: "WO-1", sourcePks: ["WO-2"]) { objectType fields { property strategy winnerPk resolvedValue explanation } } }`)
	prev := d4["previewEntityMerge"].(map[string]any)
	fields := prev["fields"].([]any)
	if len(fields) != 1 || fields[0].(map[string]any)["strategy"] != "MOST_RECENT_EDIT" {
		t.Fatalf("unexpected previewEntityMerge: %+v", prev)
	}
}
