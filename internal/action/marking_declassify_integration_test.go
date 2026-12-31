//go:build integration

package action

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestIntegrationDualModeMarkingsSQLAndControlledDeclassifyCheckpoint(t *testing.T) {
	ctx, pool, e, store := integrationEngine(t)
	ctx = tenant.WithOrg(ctx, "default")
	ont := loadOntology(t)
	ont.ActionTypes["retagWorkOrder"] = &spec.ActionType{
		APIName: "retagWorkOrder",
		Parameters: map[string]*spec.ActionParam{
			"wo":     {APIName: "wo", Type: spec.ParamType{Kind: spec.KindObjectRef, ObjectType: "WorkOrder"}, Required: true},
			"target": {APIName: "target", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
		},
		ParamOrder: []string{"wo", "target"},
		Function:   &spec.ActionFunction{Runtime: "mro_fn", Ref: "test.retag"},
	}
	e.Ontologies = fakeOnt{ont}
	mountActionSDK(t, e, "mro_fn", "test.retag", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
		wo := req.Objects["wo"]
		raw, _ := req.Params["target"].(string)
		var next []string
		for _, s := range strings.Split(raw, ",") {
			if s = strings.TrimSpace(s); s != "" {
				next = append(next, s)
			}
		}
		return []functionsdk.Edit{{
			Op:              functionsdk.OpModify,
			Type:            wo.Type,
			PK:              wo.PK,
			ExpectedVersion: &wo.Version,
			Markings:        next,
			SetMarkings:     true,
			Changes:         map[string]any{"status": "IN_PROGRESS"},
		}}, nil
	})

	// Tag WO-1 with two ORGANIZATION:* markings (OR) + one mandatory COMPARTMENT:FINANCE (AND).
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{{
			Op:          objstore.OpModify,
			Ref:         objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			Markings:    []string{"ORGANIZATION:NORTH", "ORGANIZATION:SOUTH", "COMPARTMENT:FINANCE"},
			SetMarkings: true,
		}})
		return err
	}); err != nil {
		t.Fatalf("seed markings: %v", err)
	}

	// 1. Dual-mode SQL pushdown visibility:
	//    - NORTH + FINANCE => visible
	//    - SOUTH + FINANCE => visible
	//    - WEST + FINANCE  => hidden (0 matching ORGANIZATION:*)
	//    - NORTH only      => hidden (missing mandatory COMPARTMENT:FINANCE)
	for _, tc := range []struct {
		name     string
		markings []string
		want     int
	}{
		{"north_and_finance", []string{"ORGANIZATION:NORTH", "COMPARTMENT:FINANCE"}, 1},
		{"south_and_finance", []string{"ORGANIZATION:SOUTH", "COMPARTMENT:FINANCE"}, 1},
		{"west_and_finance", []string{"ORGANIZATION:WEST", "COMPARTMENT:FINANCE"}, 0},
		{"north_missing_finance", []string{"ORGANIZATION:NORTH"}, 0},
	} {
		rows, _, err := store.Search(objstore.WithCallerMarkings(ctx, tc.markings), ont, "WorkOrder", objstore.SearchQuery{})
		if err != nil {
			t.Fatalf("%s search failed: %v", tc.name, err)
		}
		if len(rows) != tc.want {
			t.Fatalf("%s: got %d rows, want %d", tc.name, len(rows), tc.want)
		}
	}

	// 2. Controlled Declassification: removing COMPARTMENT:FINANCE from WO-1.
	baseActor := Actor{
		ID:       "alice",
		OrgID:    "default",
		Kind:     ActorUser,
		Roles:    []string{"marking_admin"},
		Markings: []string{"ORGANIZATION:NORTH", "ORGANIZATION:SOUTH", "COMPARTMENT:FINANCE"},
	}
	// 2a. Missing DECLASSIFY grant -> 403 DECLASSIFY_PERMISSION_REQUIRED.
	_, err := e.Apply(ctx, ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "ORGANIZATION:NORTH,ORGANIZATION:SOUTH"},
		Actor:      baseActor,
	})
	if apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "DECLASSIFY_PERMISSION_REQUIRED" {
		t.Fatalf("expected 403 DECLASSIFY_PERMISSION_REQUIRED, got %v", err)
	}

	// 2b. With DECLASSIFY grant but missing/short justification -> 428 DECLASSIFICATION_JUSTIFICATION_REQUIRED.
	actorWithGrant := baseActor
	actorWithGrant.DeclassifyMarkings = []string{"COMPARTMENT:FINANCE"}
	actorWithGrant.Justification = "short"
	_, err = e.Apply(ctx, ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "ORGANIZATION:NORTH,ORGANIZATION:SOUTH"},
		Actor:      actorWithGrant,
	})
	if apperr.As(err).HTTPStatus != http.StatusPreconditionRequired || apperr.As(err).Code != "DECLASSIFICATION_JUSTIFICATION_REQUIRED" {
		t.Fatalf("expected 428 DECLASSIFICATION_JUSTIFICATION_REQUIRED, got %v", err)
	}

	// 2c. With DECLASSIFY grant and >= 8-char justification -> commits & writes hash-chained iam.checkpoint_event!
	actorWithGrant.Justification = "Board compliance review approved finance marking declassification"
	res, err := e.Apply(ctx, ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "ORGANIZATION:NORTH,ORGANIZATION:SOUTH"},
		Actor:      actorWithGrant,
	})
	if err != nil || res.Status != StatusCommitted {
		t.Fatalf("expected controlled declassification commit, got res=%+v err=%v", res, err)
	}

	var count int
	if err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT count(*) FROM iam.checkpoint_event
WHERE org_id = 'default' AND scope_kind = 'MARKING_DECLASSIFY' AND resource_type = 'WorkOrder' AND resource_id = 'WO-1'`).Scan(&count)
	}); err != nil {
		t.Fatalf("query checkpoint_event: %v", err)
	}
	if count < 1 {
		t.Fatalf("expected MARKING_DECLASSIFY row in iam.checkpoint_event, got %d", count)
	}
	comp := iam.NewPGComplianceStore(pool)
	events, err := comp.ListCheckpointEvents(ctx, "default", nil, nil, 100)
	if err != nil || !iam.VerifyCheckpointChain(events) {
		t.Fatalf("VerifyCheckpointChain = (len=%d, err=%v), want verified chain", len(events), err)
	}
}
