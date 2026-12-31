package action

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestActionMarkingsAccessAndMutationGating(t *testing.T) {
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

	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "WorkOrder", PK: "WO-1"}: {
			Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, RID: "ri.wo.1", Version: 1,
			Markings: []string{"COMPARTMENT:FINANCE"},
			Props:    map[string]any{"workOrderId": "WO-1", "summary": "Inspect", "status": "OPEN", "priority": "HIGH", "tailNumber": "N100"},
		},
	}}
	cm := &fakeCommitter{}
	eng := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    objs,
		Authz:      fakeAuthz{},
		Committer:  cm,
	}
	mountActionSDK(t, eng, "mro_fn", "test.retag", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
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

	// 1. Caller missing object's existing marking gets OBJECT_NOT_FOUND (no existence leak).
	_, err := eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "COMPARTMENT:FINANCE"},
		Actor:      Actor{ID: "bob", Kind: ActorUser, Markings: []string{}},
	})
	if apperr.As(err).Code != "OBJECT_NOT_FOUND" {
		t.Fatalf("expected OBJECT_NOT_FOUND for caller missing object marking, got %v", err)
	}

	// 2. Caller holding the markings but NOT marking_admin cannot mutate markings -> 403 MARKING_ADMIN_REQUIRED.
	_, err = eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "COMPARTMENT:FINANCE,COMPARTMENT:PII"},
		Actor:      Actor{ID: "bob", Kind: ActorUser, Markings: []string{"COMPARTMENT:FINANCE", "COMPARTMENT:PII"}},
	})
	if apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "MARKING_ADMIN_REQUIRED" {
		t.Fatalf("expected 403 MARKING_ADMIN_REQUIRED, got %v", err)
	}

	// 3. marking_admin missing the newly added marking COMPARTMENT:PII -> 403 MARKING_NOT_HELD.
	_, err = eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "COMPARTMENT:FINANCE,COMPARTMENT:PII"},
		Actor:      Actor{ID: "alice", Kind: ActorUser, Roles: []string{"marking_admin"}, Markings: []string{"COMPARTMENT:FINANCE"}},
	})
	if apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "MARKING_NOT_HELD" {
		t.Fatalf("expected 403 MARKING_NOT_HELD, got %v", err)
	}

	// 4. marking_admin holding BOTH existing and added markings succeeds!
	res, err := eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": "COMPARTMENT:FINANCE,COMPARTMENT:PII"},
		Actor:      Actor{ID: "alice", Kind: ActorUser, Roles: []string{"marking_admin"}, Markings: []string{"COMPARTMENT:FINANCE", "COMPARTMENT:PII"}},
	})
	if err != nil {
		t.Fatalf("expected authorized marking mutation to succeed, got %v", err)
	}
	if res.Status != StatusCommitted {
		t.Fatalf("expected COMMITTED, got %s", res.Status)
	}

	// 5. Removing an existing marking without DECLASSIFY grant -> 403 DECLASSIFY_PERMISSION_REQUIRED.
	_, err = eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": ""},
		Actor: Actor{
			ID:            "alice",
			Kind:          ActorUser,
			Roles:         []string{"marking_admin"},
			Markings:      []string{"COMPARTMENT:FINANCE"},
			Justification: "Compliance sign-off ticket #991",
		},
	})
	if apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "DECLASSIFY_PERMISSION_REQUIRED" {
		t.Fatalf("expected 403 DECLASSIFY_PERMISSION_REQUIRED, got %v", err)
	}

	// 6. Removing with DECLASSIFY grant but missing/short justification -> 428 DECLASSIFICATION_JUSTIFICATION_REQUIRED.
	_, err = eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": ""},
		Actor: Actor{
			ID:                 "alice",
			Kind:               ActorUser,
			Roles:              []string{"marking_admin"},
			Markings:           []string{"COMPARTMENT:FINANCE"},
			DeclassifyMarkings: []string{"COMPARTMENT:FINANCE"},
			Justification:      "too短",
		},
	})
	if apperr.As(err).HTTPStatus != http.StatusPreconditionRequired || apperr.As(err).Code != "DECLASSIFICATION_JUSTIFICATION_REQUIRED" {
		t.Fatalf("expected 428 DECLASSIFICATION_JUSTIFICATION_REQUIRED, got %v", err)
	}

	// 7. Removing with DECLASSIFY grant and >=8-char justification succeeds.
	resDeclass, err := eng.Apply(context.Background(), ApplyRequest{
		ActionType: "retagWorkOrder",
		Parameters: map[string]any{"wo": "WO-1", "target": ""},
		Actor: Actor{
			ID:                 "alice",
			Kind:               ActorUser,
			Roles:              []string{"marking_admin"},
			Markings:           []string{"COMPARTMENT:FINANCE"},
			DeclassifyMarkings: []string{"COMPARTMENT:FINANCE"},
			Justification:      "Quarterly finance audit completed; declassifying record",
		},
	})
	if err != nil || resDeclass.Status != StatusCommitted {
		t.Fatalf("expected authorized declassification to commit, got res=%+v err=%v", resDeclass, err)
	}
}
