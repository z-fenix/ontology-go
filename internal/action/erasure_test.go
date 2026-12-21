package action

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

type fakeObjectEraser struct {
	tombstones map[string]objstore.ErasedTombstone
	lastActor  Actor
	lastJust   string
	lastSync   bool
}

func (f *fakeObjectEraser) EraseObject(_ context.Context, actor Actor, ont, objType, pk, just string, suppressResync bool) (*audit.ErasureReceipt, error) {
	if len([]rune(just)) < 12 {
		return nil, apperr.New(http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED", "justification must be at least 12 characters")
	}
	f.lastActor = actor
	f.lastJust = just
	f.lastSync = suppressResync
	key := ont + "/" + objType + "/" + pk
	if suppressResync {
		if f.tombstones == nil {
			f.tombstones = map[string]objstore.ErasedTombstone{}
		}
		f.tombstones[key] = objstore.ErasedTombstone{
			OrgID:      actor.OrgID,
			Ontology:   ont,
			ObjectType: objType,
			PK:         pk,
			ReceiptID:  "ers_test123",
			ErasedBy:   actor.ID,
			ErasedAt:   time.Now().UTC(),
		}
	}
	rec := &audit.ErasureReceipt{
		ID:             "ers_test123",
		OrgID:          actor.OrgID,
		TargetKind:     "OBJECT",
		Ontology:       ont,
		ObjectType:     objType,
		TargetID:       pk,
		Actor:          actor.ID,
		Justification:  just,
		SuppressResync: suppressResync,
		Summary:        map[string]any{"objectsDeleted": 1, "tombstoneWritten": suppressResync},
		RecordedAt:     time.Now().UTC(),
	}
	rec.ReceiptSHA256 = audit.ComputeErasureReceiptSHA256(*rec)
	return rec, nil
}

func (f *fakeObjectEraser) ListTombstones(_ context.Context, ont, objType string, _ int) ([]objstore.ErasedTombstone, error) {
	out := []objstore.ErasedTombstone{}
	for _, tb := range f.tombstones {
		if (ont == "" || tb.Ontology == ont) && (objType == "" || tb.ObjectType == objType) {
			out = append(out, tb)
		}
	}
	return out, nil
}

func (f *fakeObjectEraser) ClearTombstone(_ context.Context, ont, objType, pk string) error {
	key := ont + "/" + objType + "/" + pk
	if _, ok := f.tombstones[key]; !ok {
		return apperr.New(http.StatusNotFound, "TOMBSTONE_NOT_FOUND", "not found")
	}
	delete(f.tombstones, key)
	return nil
}

func TestPhysicalObjectErasureHandlerGatesAndTombstones(t *testing.T) {
	eraser := &fakeObjectEraser{}
	h := &Handler{
		Ontology: "mro",
		Identity: HeaderIdentity,
		Eraser:   eraser,
	}
	routes := h.Routes()

	// 1. Non-admin caller MUST be rejected with 403 ERASURE_FORBIDDEN.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/WO-9/erase",
		bytes.NewBufferString(`{"justification":"Valid GDPR right-to-erasure request #42"}`))
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Roles", "engineer")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Admin with short justification MUST be blocked with 428 JUSTIFICATION_REQUIRED.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/WO-9/erase",
		bytes.NewBufferString(`{"justification":"short"}`))
	req2.Header.Set("X-Actor", "alice")
	req2.Header.Set("X-Actor-Roles", "sys_admin")
	rec2 := httptest.NewRecorder()
	routes.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 for short justification, got %d body=%s", rec2.Code, rec2.Body.String())
	}

	// 3. Admin with valid justification erases object, returns SHA-256 receipt, and writes anti-resync tombstone.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/WO-9/erase",
		bytes.NewBufferString(`{"justification":"MLPS physical erasure ticket #SEC-88412"}`))
	req3.Header.Set("X-Actor", "alice")
	req3.Header.Set("X-Actor-Roles", "sys_admin")
	rec3 := httptest.NewRecorder()
	routes.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid erasure, got %d body=%s", rec3.Code, rec3.Body.String())
	}
	var receipt audit.ErasureReceipt
	if err := json.Unmarshal(rec3.Body.Bytes(), &receipt); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	if receipt.TargetKind != "OBJECT" || receipt.TargetID != "WO-9" || receipt.ReceiptSHA256 == "" || !receipt.SuppressResync {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}

	// 4. Listing tombstones shows WO-9; clearing removes it.
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/mro/erasure/tombstones", nil)
	listReq.Header.Set("X-Actor", "alice")
	listReq.Header.Set("X-Actor-Roles", "sys_admin")
	listRec := httptest.NewRecorder()
	routes.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !bytes.Contains(listRec.Body.Bytes(), []byte("WO-9")) {
		t.Fatalf("expected WO-9 in tombstones, got %d body=%s", listRec.Code, listRec.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/ontologies/mro/erasure/tombstones/WorkOrder/WO-9", nil)
	delReq.Header.Set("X-Actor", "alice")
	delReq.Header.Set("X-Actor-Roles", "sys_admin")
	delRec := httptest.NewRecorder()
	routes.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 clearing tombstone, got %d body=%s", delRec.Code, delRec.Body.String())
	}
}
