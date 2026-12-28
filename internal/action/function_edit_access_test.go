package action

import (
	"context"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

// groundWith makes groundAircraft return edits and declares the relations its function needs to edit objects that
// are not parameters (nil: none declared). The aircraft B-1234 is the only parameter object. The edits are sent with
// version 1, which all existing objects have.
func groundWith(t *testing.T, declared map[string]string, deny map[string]bool, edits ...objstore.Edit) (*Engine, *fakeCommitter, func() error) {
	t.Helper()
	e, c, objs := fixture(t)
	other := obj("Aircraft", "B-9999", map[string]any{"tailNumber": "B-9999", "status": "ACTIVE"})
	objs.objs[other.Ref] = other
	ga := e.Ontologies.(fakeOnt).o.ActionTypes["groundAircraft"]
	ga.Function.EditRelations = declared
	e.Authz = fakeAuthz{deny: deny}
	sdkEdits := make([]functionsdk.Edit, 0, len(edits))
	for _, ed := range edits {
		se := functionsdk.Edit{
			Op:       functionsdk.EditOp(ed.Op),
			Type:     ed.Ref.Type,
			PK:       ed.Ref.PK,
			Changes:  ed.Changes,
			LinkType: ed.LinkType,
		}
		if ed.Op != objstore.OpCreate {
			se.ExpectedVersion = functionsdk.Ptr[int64](1)
		}
		if ed.Target.Type != "" || ed.Target.PK != "" {
			se.Target = &functionsdk.TargetRef{Type: ed.Target.Type, PK: ed.Target.PK, ExpectedVersion: functionsdk.Ptr[int64](1)}
		}
		sdkEdits = append(sdkEdits, se)
	}
	mountActionSDK(t, e, ga.Function.Runtime, ga.Function.Ref, func(context.Context, *functionsdk.Request) ([]functionsdk.Edit, error) {
		return sdkEdits, nil
	})
	return e, c, func() error {
		_, err := e.Apply(context.Background(), ApplyRequest{ActionType: "groundAircraft", Actor: user, Mode: ModeApply,
			Parameters: map[string]any{"aircraft": "B-1234", "reason": "bird strike"}})
		return err
	}
}

func TestFunctionEditsNeedTheDeclaredRelation(t *testing.T) {
	aircraft, hidden := objstore.ObjectRef{Type: "Aircraft", PK: "B-1234"}, objstore.ObjectRef{Type: "Aircraft", PK: "B-9999"}
	wo := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	prioritize := objstore.Edit{Op: objstore.OpModify, Ref: wo, Changes: map[string]any{"priority": int64(1)}}
	link := func(op objstore.EditOp, from objstore.ObjectRef) objstore.Edit {
		return objstore.Edit{Op: op, LinkType: "aircraftWorkOrders", Ref: from, Target: wo}
	}
	canUpdate := map[string]string{"WorkOrder": "can_update"}
	noUpdate := map[string]bool{"user:alice|can_update|work_order:WO-1": true}
	created := objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-NEW"},
		Changes: map[string]any{"workOrderId": "WO-NEW", "summary": "check", "status": "OPEN", "tailNumber": "B-1234"}}

	for name, tc := range map[string]struct {
		declared map[string]string
		deny     map[string]bool
		edits    []objstore.Edit
		message  string // empty: allowed
	}{
		"viewer is not enough to modify":     {canUpdate, noUpdate, []objstore.Edit{prioritize}, "not allowed to edit"},
		"viewer is not enough to delete":     {canUpdate, noUpdate, []objstore.Edit{{Op: objstore.OpDelete, Ref: wo}}, "not allowed to edit"},
		"undeclared type":                    {nil, nil, []objstore.Edit{prioritize}, "editRelations"},
		"undeclared type in a link":          {nil, nil, []objstore.Edit{link(objstore.OpLink, aircraft)}, "editRelations"},
		"link target":                        {canUpdate, noUpdate, []objstore.Edit{link(objstore.OpLink, aircraft)}, "not allowed to edit"},
		"removed link":                       {canUpdate, noUpdate, []objstore.Edit{link(objstore.OpUnlink, aircraft)}, "not allowed to edit"},
		"link source that is no parameter":   {canUpdate, nil, []objstore.Edit{link(objstore.OpLink, hidden)}, "editRelations"},
		"hidden object":                      {canUpdate, map[string]bool{"user:alice|viewer|work_order:WO-1": true}, []objstore.Edit{prioritize}, "not allowed to edit"},
		"declared and held":                  {canUpdate, nil, []objstore.Edit{prioritize, link(objstore.OpUnlink, aircraft)}, ""},
		"parameter objects need no relation": {nil, nil, []objstore.Edit{{Op: objstore.OpModify, Ref: aircraft, Changes: map[string]any{"status": "GROUNDED"}}}, ""},
		"new objects need no relation": {nil, map[string]bool{"user:alice|viewer|work_order:WO-NEW": true}, []objstore.Edit{created,
			{Op: objstore.OpModify, Ref: created.Ref, Changes: map[string]any{"priority": int64(1)}},
			{Op: objstore.OpLink, LinkType: "aircraftWorkOrders", Ref: aircraft, Target: created.Ref}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, c, run := groundWith(t, tc.declared, tc.deny, tc.edits...)
			err := run()
			if tc.message == "" {
				if err != nil || len(c.commits) != 1 {
					t.Fatalf("err = %v, commits = %d", err, len(c.commits))
				}
				return
			}
			if err == nil || code(t, err) != "PERMISSION_DENIED" || apperr.As(err).HTTPStatus != 403 || !strings.Contains(err.Error(), tc.message) {
				t.Errorf("err = %v, want 403 PERMISSION_DENIED mentioning %q", err, tc.message)
			}
			if len(c.commits) != 0 {
				t.Error("the edit was committed")
			}
		})
	}
}

func TestFunctionLinksRespectMarkingsAndRestrictedViews(t *testing.T) {
	aircraft, wo := objstore.ObjectRef{Type: "Aircraft", PK: "B-1234"}, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	edit := objstore.Edit{Op: objstore.OpUnlink, LinkType: "aircraftWorkOrders", Ref: aircraft, Target: wo}

	e, _, run := groundWith(t, map[string]string{"WorkOrder": "can_update"}, nil, edit)
	e.Objects.(*fakeObjects).objs[wo].Markings = []string{"COMPARTMENT:FINANCE"}
	if err := run(); err == nil || code(t, err) != "PERMISSION_DENIED" {
		t.Errorf("marked link target: err = %v", err)
	}

	e, _, run = groundWith(t, map[string]string{"WorkOrder": "can_update"}, nil, edit)
	e.Ontologies.(fakeOnt).o.ObjectTypes["WorkOrder"].RestrictedView = &spec.RestrictedViewPolicy{
		Rules: []spec.RestrictedViewRule{{Expr: `object.technicianId == actor.id`}}}
	if err := run(); err == nil || code(t, err) != "PERMISSION_DENIED" {
		t.Errorf("link target outside the restricted view: err = %v", err)
	}
}
