package query

import (
	"context"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type stubHistoryStore struct {
	stubObjStore
	snaps []objstore.ObjectSnapshot
}

func (s stubHistoryStore) ListObjectHistory(_ context.Context, _, _, _ string, _ int) ([]objstore.ObjectSnapshot, error) {
	return s.snaps, nil
}

func (s stubHistoryStore) GetObjectAtTimestamp(_ context.Context, _ *spec.CompiledOntology, objectType, pk string, asOf time.Time) (*objstore.Object, *objstore.ObjectSnapshot, error) {
	var best *objstore.ObjectSnapshot
	for i := range s.snaps {
		sn := s.snaps[i]
		if !sn.RecordedAt.After(asOf) {
			if best == nil || sn.RecordedAt.After(best.RecordedAt) {
				cp := sn
				best = &cp
			}
		}
	}
	if best == nil || best.Op == "DELETE" {
		return nil, best, nil
	}
	return &objstore.Object{
		Ref:     objstore.ObjectRef{Type: objectType, PK: pk},
		Version: best.Version,
		Props:   best.AfterProps,
	}, best, nil
}

// GetDeleted returns the state before the newest snapshot when that one is a deletion.
func (s stubHistoryStore) GetDeleted(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	if len(s.snaps) == 0 || s.snaps[0].Op != "DELETE" {
		return nil, nil
	}
	return map[objstore.ObjectRef]*objstore.Object{refs[0]: {Ref: refs[0], Deleted: true, Props: s.snaps[0].BeforeProps}}, nil
}

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s staticOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestTimeTravelHistoryRedactionAndAsOfSnapshot(t *testing.T) {
	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Minute)
	t3 := t1.Add(60 * time.Minute)

	ont := &spec.CompiledOntology{
		APIName: "supply_chain",
		Version: 4,
		ObjectTypes: map[string]*spec.ObjectType{
			"SupplyOrder": {
				APIName:       "SupplyOrder",
				PrimaryKey:    "orderId",
				PropertyOrder: []string{"orderId", "status", "totalValueUsd"},
				Properties: map[string]*spec.Property{
					"orderId":       {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"status":        {APIName: "status", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"totalValueUsd": {APIName: "totalValueUsd", Type: spec.TypeRef{Base: spec.TDouble}, Sensitivity: spec.SensConfidential, Markings: []string{"COMPARTMENT:FINANCE"}},
				},
			},
		},
	}

	st := stubHistoryStore{
		snaps: []objstore.ObjectSnapshot{
			{
				ID: 3, Version: 3, Op: "DELETE", Source: "ACTION", Actor: "alice",
				BeforeProps:   map[string]any{"orderId": "ORD-1", "status": "EXPEDITED", "totalValueUsd": 95000.0},
				ChangedFields: []string{"orderId", "status", "totalValueUsd"},
				RecordedAt:    t3,
			},
			{
				ID: 2, Version: 2, Op: "MODIFY", Source: "ACTION", Actor: "alice",
				BeforeProps:   map[string]any{"orderId": "ORD-1", "status": "AT_RISK", "totalValueUsd": 95000.0},
				AfterProps:    map[string]any{"orderId": "ORD-1", "status": "EXPEDITED", "totalValueUsd": 95000.0},
				ChangedFields: []string{"status"},
				RecordedAt:    t2,
			},
			{
				ID: 1, Version: 1, Op: "CREATE", Source: "DATASOURCE", Actor: "indexer",
				AfterProps:    map[string]any{"orderId": "ORD-1", "status": "AT_RISK", "totalValueUsd": 95000.0},
				ChangedFields: []string{"orderId", "status", "totalValueUsd"},
				RecordedAt:    t1,
			},
		},
	}

	svc := &Service{
		Ontologies: staticOntSource{ont: ont},
		Store:      st,
		Clearances: authz.Clearances{},
	}

	// 1. Caller without COMPARTMENT:FINANCE marking must see totalValueUsd redacted in BOTH beforeProps & afterProps.
	restrictedCaller := Caller{ID: "bob", OrgID: "default", Clearance: "INTERNAL"}
	hist, err := svc.History(context.Background(), restrictedCaller, nil, "SupplyOrder", "ORD-1", 20)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(hist.Snapshots) != 3 {
		t.Fatalf("expected 3 snapshots, got %d", len(hist.Snapshots))
	}
	if hist.Snapshots[1].AfterProps["totalValueUsd"] != nil || hist.Snapshots[1].BeforeProps["totalValueUsd"] != nil {
		t.Fatalf("expected totalValueUsd redacted in history, got before=%+v after=%+v", hist.Snapshots[1].BeforeProps, hist.Snapshots[1].AfterProps)
	}
	if hist.Snapshots[1].AfterProps["status"] != "EXPEDITED" {
		t.Fatalf("expected status=EXPEDITED, got %v", hist.Snapshots[1].AfterProps["status"])
	}

	// 2. Time-travel GetAt(t1 + 10m) returns v1 (AT_RISK) with financial value visible to finance caller.
	finCaller := Caller{ID: "alice", OrgID: "default", Clearance: "RESTRICTED", Markings: []string{"COMPARTMENT:FINANCE"}}
	vAt1, _, err := svc.GetAt(context.Background(), finCaller, nil, "SupplyOrder", "ORD-1", t1.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("GetAt(t1+10m): %v", err)
	}
	if vAt1.Properties["status"] != "AT_RISK" || vAt1.Properties["totalValueUsd"] != 95000.0 {
		t.Fatalf("unexpected vAt1 props: %+v", vAt1.Properties)
	}

	// 3. Time-travel GetAt(t2 + 5m) returns v2 (EXPEDITED).
	vAt2, _, err := svc.GetAt(context.Background(), finCaller, nil, "SupplyOrder", "ORD-1", t2.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("GetAt(t2+5m): %v", err)
	}
	if vAt2.Properties["status"] != "EXPEDITED" {
		t.Fatalf("expected EXPEDITED at t2+5m, got %+v", vAt2.Properties)
	}

	// 4. Time-travel GetAt(t3 + 5m) after DELETE returns 404 NotFound.
	if _, _, err := svc.GetAt(context.Background(), finCaller, nil, "SupplyOrder", "ORD-1", t3.Add(5*time.Minute)); err == nil {
		t.Fatalf("expected 404 after DELETE timestamp")
	}
}
