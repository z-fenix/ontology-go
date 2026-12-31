package query

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type explainStubStore struct {
	objs map[objstore.ObjectRef]*objstore.Object
}

func (s *explainStubStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := s.objs[r]; ok {
			out[r] = o
		}
	}
	return out, nil
}
func (s *explainStubStore) Links(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int) ([]*objstore.Object, error) {
	return nil, nil
}
func (s *explainStubStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return nil, false, nil
}
func (s *explainStubStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

type explainStubAuthz struct {
	tuples map[string]bool // "user|rel|obj"
}

func (a *explainStubAuthz) Check(_ context.Context, user, relation, object string) (bool, error) {
	return a.tuples[user+"|"+relation+"|"+object], nil
}

type explainStubCipherLic struct {
	allowed map[string]map[string]bool // "user:perm" -> channels
}

func (l *explainStubCipherLic) HasCipherPermission(_ context.Context, _, channel, userID string, _ []string, perm string) (bool, error) {
	return l.allowed[userID+":"+perm][channel], nil
}
func (l *explainStubCipherLic) AllowedCipherChannels(_ context.Context, _, userID string, _ []string, perm string) (map[string]bool, error) {
	if m := l.allowed[userID+":"+perm]; m != nil {
		return m, nil
	}
	return map[string]bool{}, nil
}

func compileExplainTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`
ontology:
  apiName: sec_explain
  displayName: Security Explain Test
  cipherChannels:
    - apiName: piiVault
      defaultMaskPattern: last4
`)},
		"objects/order.yaml": &fstest.MapFile{Data: []byte(`
objectType:
  apiName: WorkOrder
  displayName: WorkOrder
  primaryKey: id
  titleProperty: title
  authz:
    fgaType: work_order
  markings: [COMPARTMENT:MAINT]
  restrictedView:
    combine: ALL
    bypassRoles: [platform_admin]
    rules:
      - expr: 'base == actor.department'
  writePolicy:
    combine: ALL
    bypassRoles: [platform_admin]
    rules:
      - expr: 'base == actor.department'
  stateMachine:
    property: status
    initial: OPEN
    terminalStates: [CLOSED]
    transitions:
      - from: OPEN
        to: CLOSED
        allowedActions: [closeOrder]
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
    base: { type: string, required: true }
    status: { type: string, required: true }
    cost: { type: double, sensitivity: RESTRICTED, visibleToRelation: finance_viewer }
    contactPhone: { type: string, sensitivity: CONFIDENTIAL, cipher: { channel: piiVault, maskPattern: last4 } }
`)},
		"actions/close_order.yaml": &fstest.MapFile{Data: []byte(`
actionType:
  apiName: closeOrder
  displayName: Close Order
  permission:
    on: "{{order}}"
    relation: editor
  parameters:
    order: { type: objectRef<WorkOrder>, required: true }
  rules:
    - modifyObject:
        object: "{{order}}"
        set:
          status: CLOSED
`)},
	}
	files, ldiags := spec.LoadFS(fsys, "explain_test")
	if ldiags.HasErrors(false) {
		t.Fatalf("load: %v", ldiags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1
	return ont
}

func TestExplainObjectSecurityZeroSideChannelAndSevenLayerTrace(t *testing.T) {
	ont := compileExplainTestOntology(t)
	store := &explainStubStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "WorkOrder", PK: "WO-1"}: {
				Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				OrgID:    "default",
				Markings: []string{"COMPARTMENT:AVIONICS"},
				Props: map[string]any{
					"id":           "WO-1",
					"title":        "Turbine Check",
					"base":         "SIN",
					"status":       "CLOSED",
					"cost":         9500.0,
					"contactPhone": "CIPHER::v1::piiVault::KioqKjU2Nzg::bm9uY2U::Y3Q",
				},
			},
		},
	}
	fga := &explainStubAuthz{
		tuples: map[string]bool{
			"user:bob|viewer|work_order:WO-1": true,
			// bob has NO editor relation and NO finance_viewer relation
		},
	}
	svc := &Service{
		Ontologies: &staticOntSource{ont: ont},
		Store:      store,
		Authz:      fga,
		Clearances: authz.Clearances{
			"engineers": spec.SensConfidential,
			"sys_admin": spec.SensRestricted,
		},
		CipherLicenses: &explainStubCipherLic{
			allowed: map[string]map[string]bool{
				"bob:DECRYPT": {},
			},
		},
		RecipientAuth: &StaticRecipientAuthResolver{
			UsersByID: map[string]RecipientAuthProfile{
				"bob": {
					UserID:     "bob",
					Department: "PEK", // fails RestrictedView (base == SIN)
					Groups:     []string{"engineers"},
					Markings:   []string{"COMPARTMENT:MAINT"}, // missing COMPARTMENT:AVIONICS
				},
				"carol": {
					UserID:     "carol",
					Department: "SIN",
					Groups:     []string{"engineers"},
					Markings:   []string{"COMPARTMENT:MAINT", "COMPARTMENT:AVIONICS"},
				},
			},
		},
	}
	fga.tuples["user:carol|viewer|work_order:WO-1"] = true

	ctx := context.Background()
	admin := Caller{ID: "alice", OrgID: "default", Groups: []string{"sys_admin"}, Roles: []string{"platform_admin"}}
	bob := Caller{ID: "bob", OrgID: "default", Department: "PEK", Groups: []string{"engineers"}, Markings: []string{"COMPARTMENT:MAINT"}}
	carol := Caller{ID: "carol", OrgID: "default", Department: "SIN", Groups: []string{"engineers"}, Markings: []string{"COMPARTMENT:MAINT", "COMPARTMENT:AVIONICS"}}

	// 1. Non-admin querying another user -> 403 SECURITY_EXPLAIN_FORBIDDEN.
	_, err := svc.ExplainObjectSecurity(ctx, bob, SecurityExplainRequest{UserID: "carol", ObjectType: "WorkOrder", PK: "WO-1"})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "SECURITY_EXPLAIN_FORBIDDEN" {
		t.Fatalf("expected 403 SECURITY_EXPLAIN_FORBIDDEN, got %v", err)
	}

	// 2. Non-admin self-diagnosis on an object invisible to bob -> 404 OBJECT_NOT_FOUND (zero side channel!).
	_, err = svc.ExplainObjectSecurity(ctx, bob, SecurityExplainRequest{ObjectType: "WorkOrder", PK: "WO-1"})
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusNotFound || ae.Code != "OBJECT_NOT_FOUND" {
		t.Fatalf("expected 404 OBJECT_NOT_FOUND on invisible object for non-admin, got %v", err)
	}

	// 3. Admin inspecting bob sees full 7-layer trace pinning L4 RestrictedView & L5 CBAC Markings denials.
	adminRes, err := svc.ExplainObjectSecurity(ctx, admin, SecurityExplainRequest{
		UserID:     "bob",
		ObjectType: "WorkOrder",
		PK:         "WO-1",
		ActionType: "closeOrder",
	})
	if err != nil {
		t.Fatalf("admin explain bob: %v", err)
	}
	if adminRes.Mode != ExplainModeAdmin || adminRes.Visible || len(adminRes.Layers) != 9 {
		t.Fatalf("unexpected admin explain result: mode=%s visible=%t layers=%d", adminRes.Mode, adminRes.Visible, len(adminRes.Layers))
	}
	if adminRes.Layers[7].Layer != "L8_CELL_MASKING" || adminRes.Layers[7].Status != LayerStatusNotApplicable {
		t.Fatalf("expected L8_CELL_MASKING NOT_APPLICABLE, got %+v", adminRes.Layers[7])
	}
	if adminRes.Layers[8].Layer != "L9_PURPOSE_BINDING" || adminRes.Layers[8].Status != LayerStatusNotApplicable {
		t.Fatalf("expected L9_PURPOSE_BINDING NOT_APPLICABLE, got %+v", adminRes.Layers[8])
	}
	if adminRes.Layers[3].Layer != "L4_RESTRICTED_VIEW" || adminRes.Layers[3].Status != LayerStatusDeny {
		t.Fatalf("expected L4 DENY for bob, got %+v", adminRes.Layers[3])
	}
	if adminRes.Layers[4].Layer != "L5_CBAC_MARKINGS" || adminRes.Layers[4].Status != LayerStatusDeny {
		t.Fatalf("expected L5 DENY for bob, got %+v", adminRes.Layers[4])
	}

	// 4. Non-admin self-diagnosis on a VISIBLE object (carol) explains redacted cost, masked Cipher phone,
	//    and why closeOrder is disabled (missing editor relation + terminal state CLOSED).
	selfRes, err := svc.ExplainObjectSecurity(ctx, carol, SecurityExplainRequest{
		ObjectType: "WorkOrder",
		PK:         "WO-1",
		ActionType: "closeOrder",
	})
	if err != nil {
		t.Fatalf("carol self explain: %v", err)
	}
	if selfRes.Mode != ExplainModeSelf || !selfRes.Visible || len(selfRes.Layers) != 9 {
		t.Fatalf("unexpected carol self explain: %+v", selfRes)
	}
	var costProp, phoneProp *SecurityExplainProperty
	for i := range selfRes.Properties {
		switch selfRes.Properties[i].Property {
		case "cost":
			costProp = &selfRes.Properties[i]
		case "contactPhone":
			phoneProp = &selfRes.Properties[i]
		}
	}
	if costProp == nil || costProp.Status != "REDACTED_SENSITIVITY" {
		t.Fatalf("expected cost REDACTED_SENSITIVITY, got %+v", costProp)
	}
	if phoneProp == nil || phoneProp.Status != "MASKED_CIPHER" || phoneProp.CanDecrypt {
		t.Fatalf("expected contactPhone MASKED_CIPHER canDecrypt=false, got %+v", phoneProp)
	}
	if len(selfRes.Actions) != 1 || selfRes.Actions[0].Allowed || selfRes.Actions[0].PermissionOK || selfRes.Actions[0].StateMachineOK {
		t.Fatalf("expected closeOrder blocked by permission + terminal stateMachine, got %+v", selfRes.Actions)
	}
}

// The diagnosis answers why an action is blocked, but it must not tell the state to someone who cannot read it.
func TestExplainObjectSecurityHidesUnreadableState(t *testing.T) {
	ref := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	engineer := Caller{ID: "carol", OrgID: "default", Department: "SIN", Groups: []string{"engineers"}, Markings: []string{"COMPARTMENT:MAINT"}}
	admin := Caller{ID: "alice", OrgID: "default", Groups: []string{"sys_admin"}, Roles: []string{"platform_admin"}, Markings: []string{"COMPARTMENT:MAINT"}}
	orgAdmin := Caller{ID: "olga", OrgID: "default", Department: "SIN", Groups: []string{"engineers"}, Roles: []string{"org_admin"}, Markings: []string{"COMPARTMENT:MAINT"}}
	viewers := map[string]bool{
		"user:carol|viewer|work_order:WO-1": true, "user:alice|viewer|work_order:WO-1": true, "user:olga|viewer|work_order:WO-1": true,
	}
	restricted := func(p *spec.Property) { p.Sensitivity = spec.SensRestricted }

	for name, tc := range map[string]struct {
		caller  Caller
		user    string
		state   string
		protect func(*spec.Property)
		tuples  map[string]bool
		shown   bool
	}{
		"readable":                         {caller: engineer, state: "CLOSED", shown: true},
		"above the clearance":              {caller: engineer, state: "CLOSED", protect: restricted},
		"not terminal, no transition":      {caller: engineer, state: "ON_HOLD", protect: restricted},
		"needs a marking":                  {caller: engineer, state: "CLOSED", protect: func(p *spec.Property) { p.Markings = []string{"COMPARTMENT:AVIONICS"} }},
		"unlocked by a relation":           {caller: engineer, state: "CLOSED", protect: func(p *spec.Property) { restricted(p); p.VisibleToRelation = "finance_viewer" }, tuples: map[string]bool{"user:carol|finance_viewer|work_order:WO-1": true}, shown: true},
		"admin with the clearance":         {caller: admin, user: "carol", state: "CLOSED", protect: restricted, shown: true},
		"admin without the clearance":      {caller: orgAdmin, user: "carol", state: "CLOSED", protect: restricted},
		"admin who cannot see the object":  {caller: admin, user: "carol", state: "CLOSED", tuples: map[string]bool{"user:alice|viewer|work_order:WO-1": false}},
		"admin asking about a cleared one": {caller: orgAdmin, user: "dana", state: "CLOSED", protect: restricted},
	} {
		t.Run(name, func(t *testing.T) {
			ont := compileExplainTestOntology(t)
			if tc.protect != nil {
				tc.protect(ont.ObjectTypes["WorkOrder"].Properties["status"])
			}
			tuples := maps.Clone(viewers)
			maps.Copy(tuples, tc.tuples)
			svc := &Service{
				Ontologies: &staticOntSource{ont: ont},
				Store: &explainStubStore{objs: map[objstore.ObjectRef]*objstore.Object{ref: {Ref: ref, OrgID: "default",
					Props: map[string]any{"id": "WO-1", "title": "Turbine Check", "base": "SIN", "status": tc.state}}}},
				Authz:      &explainStubAuthz{tuples: tuples},
				Clearances: authz.Clearances{"engineers": spec.SensConfidential, "sys_admin": spec.SensRestricted},
				RecipientAuth: &StaticRecipientAuthResolver{UsersByID: map[string]RecipientAuthProfile{
					"carol": {UserID: "carol", Department: "SIN", Groups: []string{"engineers"}, Markings: []string{"COMPARTMENT:MAINT"}},
					"dana":  {UserID: "dana", Department: "SIN", Groups: []string{"sys_admin"}, Markings: []string{"COMPARTMENT:MAINT"}},
				}},
			}
			res, err := svc.ExplainObjectSecurity(context.Background(), tc.caller, SecurityExplainRequest{UserID: tc.user, ObjectType: "WorkOrder", PK: "WO-1"})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			if shown := strings.Contains(string(raw), tc.state); shown != tc.shown {
				t.Errorf("answer tells the state = %t, want %t: %s", shown, tc.shown, raw)
			}
			if a := res.Actions[0]; a.StateMachineOK || a.Allowed || !strings.Contains(strings.Join(a.Reasons, " "), "StateMachine") {
				t.Errorf("the state must still block the action: %+v", a)
			}
		})
	}
}
