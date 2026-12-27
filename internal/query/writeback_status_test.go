package query

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type wbStaticOnt struct{ ont *spec.CompiledOntology }

func (s wbStaticOnt) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s wbStaticOnt) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type memWritebackStatusStore struct {
	rows map[string][]ObjectWritebackSinkStatus
}

func (m *memWritebackStatusStore) ListObjectWritebackStatus(_ context.Context, _, _ string, pks []string) (map[string][]ObjectWritebackSinkStatus, error) {
	out := make(map[string][]ObjectWritebackSinkStatus, len(pks))
	for _, pk := range pks {
		if list, ok := m.rows[pk]; ok {
			cp := make([]ObjectWritebackSinkStatus, len(list))
			copy(cp, list)
			out[pk] = cp
		}
	}
	return out, nil
}

func TestObjectWritebackStatusVisibilityErrorRedactionAndScenarioVirtualBadge(t *testing.T) {
	now := time.Now().UTC()
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				TitleProperty: "title",
				PropertyOrder: []string{"id", "title"},
				Properties: map[string]*spec.Property{
					"id":    {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"title": {APIName: "title", Type: spec.TypeRef{Base: spec.TString}},
				},
				Markings: []string{},
			},
		},
		WritebackSinks: map[string]*spec.WritebackSink{
			"erpOrders": {APIName: "erpOrders", ObjectType: "WorkOrder", Enabled: true},
		},
	}

	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				Version:  2,
				Props:    map[string]any{"id": "WO-1", "title": "Visible Order"},
				Markings: []string{},
			},
			{
				Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-SECRET"},
				Version:  1,
				Props:    map[string]any{"id": "WO-SECRET", "title": "Secret Order"},
				Markings: []string{"COMPARTMENT:TOP_SECRET"},
			},
		},
	}
	wbStore := &memWritebackStatusStore{
		rows: map[string][]ObjectWritebackSinkStatus{
			"WO-1": {
				{
					SinkName:     "erpOrders",
					Status:       WritebackStatusFailedDLQ,
					LastOutboxID: 42,
					Attempts:     3,
					LastError:    "ERP HTTP 500: internal credential stack trace",
					UpdatedAt:    &now,
				},
			},
			"WO-SECRET": {
				{
					SinkName:     "erpOrders",
					Status:       WritebackStatusSynced,
					LastOutboxID: 43,
					Attempts:     1,
					UpdatedAt:    &now,
				},
			},
		},
	}
	svc := &Service{
		Ontologies:      wbStaticOnt{ont},
		Store:           store,
		Authz:           authz.AllowAll{},
		WritebackStatus: wbStore,
	}

	ctx := tenant.WithOrg(context.Background(), "default")
	admin := Caller{ID: "alice", OrgID: "default", Kind: "USER", Roles: []string{"role-org-admin"}, Markings: []string{"COMPARTMENT:TOP_SECRET"}}
	operator := Caller{ID: "bob", OrgID: "default", Kind: "USER"}

	// 1. Admin sees full lastError
	adminRes, _, err := svc.GetObjectWritebackStatus(ctx, admin, nil, "WorkOrder", "WO-1")
	if err != nil {
		t.Fatalf("admin get writeback status: %v", err)
	}
	if adminRes.OverallStatus != WritebackStatusFailedDLQ || len(adminRes.Sinks) != 1 || adminRes.Sinks[0].LastError == "" {
		t.Fatalf("expected admin to see FAILED_DLQ + lastError, got %+v", adminRes)
	}

	// 2. Non-admin gets status enum + timestamp, with lastError physically stripped
	opRes, _, err := svc.GetObjectWritebackStatus(ctx, operator, nil, "WorkOrder", "WO-1")
	if err != nil {
		t.Fatalf("operator get writeback status: %v", err)
	}
	if opRes.OverallStatus != WritebackStatusFailedDLQ || len(opRes.Sinks) != 1 || opRes.Sinks[0].LastError != "" {
		t.Fatalf("expected operator lastError stripped, got %+v", opRes)
	}

	// 3. Invisible object returns 404 OBJECT_NOT_FOUND (zero existence side-channel)
	_, _, err = svc.GetObjectWritebackStatus(ctx, operator, nil, "WorkOrder", "WO-SECRET")
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusNotFound || ae.Code != "OBJECT_NOT_FOUND" {
		t.Fatalf("expected 404 OBJECT_NOT_FOUND for invisible object, got %+v", ae)
	}

	// 4. Batch omits invisible objects and strips lastError for non-admin
	batchRes, _, err := svc.BatchObjectWritebackStatus(ctx, operator, BatchWritebackStatusRequest{
		ObjectType: "WorkOrder",
		PKs:        []string{"WO-1", "WO-SECRET", "WO-MISSING"},
	})
	if err != nil {
		t.Fatalf("batch writeback status: %v", err)
	}
	if len(batchRes.Results) != 1 {
		t.Fatalf("expected only visible WO-1 in batch results, got %+v", batchRes.Results)
	}
	if batchRes.Results["WO-1"].Sinks[0].LastError != "" {
		t.Fatalf("expected batch lastError stripped for operator, got %+v", batchRes.Results["WO-1"])
	}

	// 5. CoW Scenario modified object returns virtual STAGED_IN_SCENARIO without touching mainline rows
	ov := &objstore.ScenarioOverlay{
		ScenarioID: "scn_1",
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"WorkOrder": {
				"WO-1": {
					ObjectType: "WorkOrder",
					ObjectPK:   "WO-1",
					Op:         objstore.OpModify,
					FullProps:  map[string]any{"id": "WO-1", "title": "Staged Title"},
				},
			},
		},
	}
	scCtx := objstore.WithScenarioOverlay(ctx, ov)
	scRes, _, err := svc.GetObjectWritebackStatus(scCtx, operator, nil, "WorkOrder", "WO-1")
	if err != nil {
		t.Fatalf("scenario writeback status: %v", err)
	}
	if !scRes.StagedInScenario || scRes.OverallStatus != WritebackStatusStagedInScenario || len(scRes.Sinks) != 1 || scRes.Sinks[0].Status != WritebackStatusStagedInScenario {
		t.Fatalf("expected virtual STAGED_IN_SCENARIO status, got %+v", scRes)
	}
}
