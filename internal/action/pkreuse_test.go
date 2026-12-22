package action

import (
	"context"
	"fmt"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

// deletedObjects adds soft-deleted objects (DeletedLoader) to the fake store.
type deletedObjects struct {
	*fakeObjects
	deleted map[objstore.ObjectRef]*objstore.Object
}

func (d deletedObjects) GetDeleted(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := d.deleted[r]; ok {
			out[r] = o
		}
	}
	return out, nil
}

func TestCreateReusingDeletedPrimaryKey(t *testing.T) {
	e, c, objs := fixture(t)
	gone := obj("WorkOrder", "WO-OLD", map[string]any{"workOrderId": "WO-OLD", "summary": "old", "status": "DONE", "tailNumber": "B-1234"})
	gone.RID = "ri.object.old"
	e.Objects = deletedObjects{objs, map[objstore.ObjectRef]*objstore.Object{gone.Ref: gone}}
	ga := e.Ontologies.(fakeOnt).o.ActionTypes["groundAircraft"]
	mountActionSDK(t, e, ga.Function.Runtime, ga.Function.Ref, func(context.Context, *functionsdk.Request) ([]functionsdk.Edit, error) {
		return []functionsdk.Edit{{Op: functionsdk.OpCreate, Type: gone.Ref.Type, PK: gone.Ref.PK, Changes: map[string]any{
			"workOrderId": "WO-OLD", "summary": "new", "status": "OPEN", "tailNumber": "B-1234"}}}, nil
	})
	req := ApplyRequest{ActionType: "groundAircraft", Actor: user, Mode: ModeApply,
		Parameters: map[string]any{"aircraft": "B-1234", "reason": "bird strike"}}

	// pkReuse: allow (the default) — the create goes ahead and the old object is audited.
	if _, err := e.Apply(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	b := c.commits[0].Before[gone.Ref]
	if b["_previousRid"] != "ri.object.old" || b["summary"] != "old" || b["_deleted"] != true {
		t.Errorf("before = %v", b)
	}

	// pkReuse: forbid — rejected before anything is committed.
	e.Ontologies.(fakeOnt).o.ObjectTypes["WorkOrder"].PKReuse = spec.PKReuseForbid
	_, err := e.Apply(context.Background(), req)
	if code(t, err) != "PK_REUSE_FORBIDDEN" {
		t.Fatalf("code = %s", code(t, err))
	}
	if len(c.commits) != 1 {
		t.Errorf("commits = %d, want 1", len(c.commits))
	}
}

func TestCommitErrorForForbiddenReuse(t *testing.T) {
	err := mapCommitErr(&objstore.EditError{Index: 0, Edit: objstore.Edit{Op: objstore.OpCreate},
		Err: fmt.Errorf("%w: %w", objstore.ErrAlreadyExists, objstore.ErrPKReuseForbidden)})
	if code(t, err) != "PK_REUSE_FORBIDDEN" {
		t.Errorf("code = %s", code(t, err))
	}
}
