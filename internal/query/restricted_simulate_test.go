package query

import (
	"context"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func TestRestrictedViewSimulationShowsOnlyWhatTheCallerMayRead(t *testing.T) {
	s, _ := fixture(t)
	restrictWorkOrders(s.Ontologies.(fakeOnt).o)
	s.Authz = denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-3": true}}
	ctx := context.Background()
	everything := &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "status == 'OPEN'"}}}

	// A member may check how the published policy treats them, on rows and fields they can read anyway.
	res, err := s.SimulateRestrictedView(ctx, tailOne, RestrictedViewSimulateRequest{ObjectType: "WorkOrder"})
	if err != nil {
		t.Fatal(err)
	}
	if res.VisibleCount != 2 || res.HiddenCount != 0 || res.TotalEvaluated != 2 {
		t.Errorf("member simulation counted visible %d, hidden %d, total %d; want only the 2 readable rows", res.VisibleCount, res.HiddenCount, res.TotalEvaluated)
	}
	for _, row := range res.SampleVisible {
		if row.PK == "WO-3" || row.Properties["estimatedCost"] != nil {
			t.Errorf("member simulation returned %+v", row)
		}
	}
	for name, req := range map[string]RestrictedViewSimulateRequest{
		"policy of their own":     {ObjectType: "WorkOrder", CustomPolicy: everything},
		"attributes of their own": {ObjectType: "WorkOrder", Actor: authz.ActorContext{ID: "alice", Attributes: map[string]any{"tail": "B-2"}}},
		"someone else":            {ObjectType: "WorkOrder", Actor: authz.ActorContext{ID: "bob"}},
	} {
		if _, err := s.SimulateRestrictedView(ctx, tailOne, req); err == nil || apperr.As(err).HTTPStatus != http.StatusForbidden {
			t.Errorf("member simulating %s: err = %v, want 403", name, err)
		}
	}

	// Administrators may try any policy, still with fields above their clearance redacted.
	admin := Caller{ID: "root", Kind: "USER", Groups: []string{"sys_admin"}}
	res, err = s.SimulateRestrictedView(ctx, admin, RestrictedViewSimulateRequest{ObjectType: "WorkOrder", Actor: authz.ActorContext{ID: "alice"}, CustomPolicy: everything})
	if err != nil || res.VisibleCount != 5 {
		t.Fatalf("admin simulation = %+v, %v", res, err)
	}
	if res.SampleVisible[0].Properties["estimatedCost"] != nil {
		t.Errorf("admin without clearance sees the cost: %+v", res.SampleVisible[0])
	}
}
