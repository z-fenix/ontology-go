package action_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type staticPolicyOnt struct {
	ont *spec.CompiledOntology
}

func (s staticPolicyOnt) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s staticPolicyOnt) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type staticPolicyLoader struct {
	objs map[objstore.ObjectRef]*objstore.Object
}

func (l *staticPolicyLoader) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := l.objs[r]; ok && o != nil && !o.Deleted {
			out[r] = o
		}
	}
	return out, nil
}

func (l *staticPolicyLoader) Find(_ context.Context, _ *spec.CompiledOntology, _ string, _ objstore.Filter, _ objstore.Page) ([]*objstore.Object, string, error) {
	return nil, "", nil
}

type capturingPolicyCommitter struct {
	lastEdits []objstore.Edit
}

func (c *capturingPolicyCommitter) FindByIdempotency(_ context.Context, _, _, _ string) (*action.PriorRun, error) {
	return nil, nil
}

func (c *capturingPolicyCommitter) Commit(_ context.Context, in *action.CommitInput) (*action.ApplyResult, error) {
	c.lastEdits = append([]objstore.Edit(nil), in.Edits...)
	return in.Result, nil
}

func (c *capturingPolicyCommitter) Reserve(_ context.Context, _ *action.CommitInput) error {
	return nil
}
func (c *capturingPolicyCommitter) MarkRun(_ context.Context, _, _, _, _ string) error { return nil }
func (c *capturingPolicyCommitter) GetRun(_ context.Context, _ string) (*action.RunRecord, error) {
	return nil, nil
}

func compileMarkingAndWritePolicyOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: sec_policy
  displayName: Security Policy
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: ParentDeal
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      name: string
  - apiName: DealMemo
    primaryKey: id
    titleProperty: id
    markingInheritance:
      defaultMarkings: ["COMPARTMENT:PII"]
      inheritFromLinks: ["deal"]
    writePolicy:
      combine: ALL
      bypassRoles: ["sys_admin"]
      rules:
        - operations: ["CREATE", "MODIFY"]
          expr: "department == actor.department"
        - operations: ["DELETE"]
          expr: "'approvers' IN actor.groups"
    properties:
      id: { type: string, required: true }
      dealId: string
      department: { type: string, required: true }
      body: string
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: memoToDeal
    from: { objectType: DealMemo, apiName: deal, cardinality: ONE }
    to: { objectType: ParentDeal, apiName: memos, cardinality: MANY }
    foreignKey: { on: DealMemo, property: dealId }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: createMemo
    displayName: Create Memo
    parameters:
      id: { type: string, required: true }
      dealId: { type: string, required: false }
      department: { type: string, required: true }
      body: { type: string, required: false }
    rules:
      - createObject:
          objectType: DealMemo
          set:
            id: "{{id}}"
            dealId: "{{dealId}}"
            department: "{{department}}"
            body: "{{body}}"
  - apiName: updateMemo
    displayName: Update Memo
    parameters:
      memo: { type: "objectRef<DealMemo>", required: true }
      department: { type: string, required: true }
      body: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{memo}}"
          set:
            department: "{{department}}"
            body: "{{body}}"
  - apiName: deleteMemo
    displayName: Delete Memo
    parameters:
      memo: { type: "objectRef<DealMemo>", required: true }
    rules:
      - deleteObject:
          object: "{{memo}}"
`)},
	}
	files, loadDiags := spec.LoadFS(fs, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("Compile: %v", diags)
	}
	return ont
}

func TestMarkingInheritanceUnionAndForbiddenEscape(t *testing.T) {
	ont := compileMarkingAndWritePolicyOntology(t)
	loader := &staticPolicyLoader{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "ParentDeal", PK: "DEAL-1"}: {
				Ref:      objstore.ObjectRef{Type: "ParentDeal", PK: "DEAL-1"},
				Props:    map[string]any{"id": "DEAL-1", "name": "Secret Merger"},
				Markings: []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"},
				Version:  1,
			},
		},
	}
	committer := &capturingPolicyCommitter{}
	eng := &action.Engine{
		Ontologies: staticPolicyOnt{ont},
		Objects:    loader,
		Committer:  committer,
	}

	// 1. Caller holding ONLY COMPARTMENT:PII tries to create DealMemo linked to high-marking ParentDeal -> blocked with 403 MARKING_INHERITANCE_FORBIDDEN.
	lowCaller := action.Actor{
		ID:         "usr-low",
		Department: "Finance",
		Markings:   []string{"COMPARTMENT:PII"},
	}
	_, err := eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "createMemo",
		Actor:      lowCaller,
		Parameters: map[string]any{"id": "MEMO-1", "dealId": "DEAL-1", "department": "Finance", "body": "attempt"},
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "MARKING_INHERITANCE_FORBIDDEN" {
		t.Fatalf("expected 403 MARKING_INHERITANCE_FORBIDDEN, got %v", err)
	}
	missing, _ := ae.Details["missingMarkings"].([]string)
	if !slices.Contains(missing, "COMPARTMENT:FINANCE") || !slices.Contains(missing, "EXPORT_CONTROL:CN_ONLY") {
		t.Fatalf("expected structured missingMarkings in details, got %+v", ae.Details)
	}

	// 2. Caller holding the full inherited union succeeds and the committed edit carries default + parent markings union!
	clearedCaller := action.Actor{
		ID:         "usr-cleared",
		Department: "Finance",
		Markings:   []string{"COMPARTMENT:PII", "COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"},
	}
	if _, err := eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "createMemo",
		Actor:      clearedCaller,
		Parameters: map[string]any{"id": "MEMO-2", "dealId": "DEAL-1", "department": "Finance", "body": "approved"},
	}); err != nil {
		t.Fatalf("cleared caller create failed: %v", err)
	}
	if len(committer.lastEdits) != 1 || !committer.lastEdits[0].SetMarkings {
		t.Fatalf("expected committed edit with SetMarkings=true, got %+v", committer.lastEdits)
	}
	wantMarks := []string{"COMPARTMENT:FINANCE", "COMPARTMENT:PII", "EXPORT_CONTROL:CN_ONLY"}
	if !slices.Equal(committer.lastEdits[0].Markings, wantMarks) {
		t.Fatalf("inherited markings = %v, want %v", committer.lastEdits[0].Markings, wantMarks)
	}
}

func TestWritePolicyEnforcedAcrossCreateModifyAndDelete(t *testing.T) {
	ont := compileMarkingAndWritePolicyOntology(t)
	loader := &staticPolicyLoader{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "DealMemo", PK: "MEMO-FIN"}: {
				Ref:      objstore.ObjectRef{Type: "DealMemo", PK: "MEMO-FIN"},
				Props:    map[string]any{"id": "MEMO-FIN", "department": "Finance", "body": "orig"},
				Markings: []string{"COMPARTMENT:PII"},
				Version:  1,
			},
		},
	}
	committer := &capturingPolicyCommitter{}
	eng := &action.Engine{
		Ontologies: staticPolicyOnt{ont},
		Objects:    loader,
		Committer:  committer,
	}

	engUser := action.Actor{ID: "usr-eng", Department: "Engineering", Markings: []string{"COMPARTMENT:PII"}}
	finUser := action.Actor{ID: "usr-fin", Department: "Finance", Markings: []string{"COMPARTMENT:PII"}}
	approver := action.Actor{ID: "usr-apr", Department: "Legal", Groups: []string{"approvers"}, Markings: []string{"COMPARTMENT:PII"}}
	admin := action.Actor{ID: "usr-adm", Department: "Platform", Groups: []string{"sys_admin"}, Markings: []string{"COMPARTMENT:PII"}}

	// 1. Engineering user cannot CREATE a Finance memo -> 403 WRITE_POLICY_DENIED.
	_, err := eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "createMemo",
		Actor:      engUser,
		Parameters: map[string]any{"id": "MEMO-X", "department": "Finance", "body": "denied"},
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "WRITE_POLICY_DENIED" {
		t.Fatalf("expected 403 WRITE_POLICY_DENIED on cross-dept create, got %v", err)
	}

	// 2. Finance user cannot reassign Finance memo to Engineering (post-edit writePolicy check) -> 403 WRITE_POLICY_DENIED.
	_, err = eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "updateMemo",
		Actor:      finUser,
		Parameters: map[string]any{"memo": "MEMO-FIN", "department": "Engineering", "body": "tamper"},
	})
	if !errors.As(err, &ae) || ae.Code != "WRITE_POLICY_DENIED" {
		t.Fatalf("expected 403 WRITE_POLICY_DENIED on post-edit reassignment, got %v", err)
	}

	// 3. Finance user CAN modify within Finance.
	if _, err := eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "updateMemo",
		Actor:      finUser,
		Parameters: map[string]any{"memo": "MEMO-FIN", "department": "Finance", "body": "updated"},
	}); err != nil {
		t.Fatalf("same-department modify should succeed: %v", err)
	}

	// 4. Finance user without approvers group cannot DELETE -> 403 WRITE_POLICY_DENIED.
	_, err = eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "deleteMemo",
		Actor:      finUser,
		Parameters: map[string]any{"memo": "MEMO-FIN"},
	})
	if !errors.As(err, &ae) || ae.Code != "WRITE_POLICY_DENIED" {
		t.Fatalf("expected 403 WRITE_POLICY_DENIED on non-approver delete, got %v", err)
	}

	// 5. Approver CAN DELETE, and sys_admin bypassRole CAN CREATE Finance memo.
	if _, err := eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "deleteMemo",
		Actor:      approver,
		Parameters: map[string]any{"memo": "MEMO-FIN"},
	}); err != nil {
		t.Fatalf("approver delete should succeed: %v", err)
	}
	if _, err := eng.Apply(context.Background(), action.ApplyRequest{
		ActionType: "createMemo",
		Actor:      admin,
		Parameters: map[string]any{"id": "MEMO-ADM", "department": "Finance", "body": "bypass"},
	}); err != nil {
		t.Fatalf("sys_admin bypass create should succeed: %v", err)
	}
}
