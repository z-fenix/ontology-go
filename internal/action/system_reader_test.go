package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

// compileRegisterOntology has an action that registers an invoice number, whose function reads invoices as svc-check.
func compileRegisterOntology(t *testing.T, version int64, systemReader string) *spec.CompiledOntology {
	t.Helper()
	loaded, d := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology: { apiName: register_test, displayName: Register }\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Invoice
    primaryKey: id
    titleProperty: id
    authz: { fgaType: invoice }
    properties:
      id: { type: string, required: true }
      number: string
      status: string
      buyer: { type: string, sensitivity: CONFIDENTIAL, visibleToRelation: auditor }
      margin: { type: string, sensitivity: RESTRICTED }
      note: { type: string, markings: ["COMPARTMENT:FINANCE"] }
  - apiName: Contract
    primaryKey: id
    titleProperty: id
    restrictedView:
      rules:
        - expr: "unit == actor.attributes.unit"
    properties:
      id: { type: string, required: true }
      unit: string
  - apiName: Registration
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      number: string
`)},
		"actions.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: register
    parameters:
      number: { type: string, required: true }
    function:
      runtime: finance_fn
      ref: register
` + systemReader)},
	}, "mem")
	if d.HasErrors(false) {
		t.Fatalf("load: %v", d)
	}
	ont, d := spec.Compile(loaded)
	if d.HasErrors(false) {
		t.Fatalf("compile: %v", d)
	}
	ont.Version = version
	return ont
}

const readsInvoices = `      systemReader:
        principalId: svc-check
        objectTypes:
          Invoice: [number, status]
          Contract: [unit]
`

// versionedOnt has an active version and others that a request can ask for.
type versionedOnt struct {
	active *spec.CompiledOntology
	others []*spec.CompiledOntology
}

func (v versionedOnt) Active(context.Context) (*spec.CompiledOntology, error) { return v.active, nil }
func (v versionedOnt) Get(_ context.Context, version int64) (*spec.CompiledOntology, error) {
	for _, o := range append(v.others, v.active) {
		if o.Version == version {
			return o, nil
		}
	}
	return nil, errors.New("no such version")
}

type fakeAccounts struct {
	profile *serviceprincipal.Profile
	err     error
	asked   int
}

func (f *fakeAccounts) ResolveGranted(_ context.Context, ontology, principalID string) (*serviceprincipal.Profile, error) {
	f.asked++
	if ontology != "register_test" || principalID != "svc-check" {
		return nil, fmt.Errorf("asked for %s, %s", ontology, principalID)
	}
	return f.profile, f.err
}

type brokenReadAudit struct{ audit.ReadAuditStore }

func (brokenReadAudit) RecordRead(context.Context, audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	return nil, errors.New("disk full")
}

// systemReadEnv is an engine whose caller, alice, may see no invoice.
type systemReadEnv struct {
	*Engine
	commits  *fakeCommitter
	objects  *fakeObjects
	accounts *fakeAccounts
	log      *audit.MemoryReadAuditStore
	deny     map[string]bool
}

func newSystemReadEnv(t *testing.T) *systemReadEnv {
	t.Helper()
	env := &systemReadEnv{commits: &fakeCommitter{}, objects: &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}},
		accounts: &fakeAccounts{profile: &serviceprincipal.Profile{ID: "usr-1", Username: "svc-check", OrgID: "default", Clearance: "INTERNAL", Attributes: map[string]any{"unit": "U1"}}},
		log:      audit.NewMemoryReadAuditStore(), deny: map[string]bool{}}
	for _, o := range []*objstore.Object{
		obj("Invoice", "I-1", map[string]any{"id": "I-1", "number": "100", "status": "PAID", "buyer": "ACME", "margin": "7", "note": "n"}),
		obj("Invoice", "I-2", map[string]any{"id": "I-2", "number": "200", "status": "OPEN"}),
		obj("Contract", "C-1", map[string]any{"id": "C-1", "unit": "U1"}),
		obj("Contract", "C-2", map[string]any{"id": "C-2", "unit": "U2"}),
	} {
		env.objects.objs[o.Ref] = o
	}
	env.deny["user:alice|viewer|invoice:I-1"], env.deny["user:alice|viewer|invoice:I-2"] = true, true
	env.Engine = &Engine{Ontologies: versionedOnt{active: compileRegisterOntology(t, 2, readsInvoices)}, Objects: env.objects,
		Authz: fakeAuthz{deny: env.deny}, Committer: env.commits, SystemAccounts: env.accounts, ReadAudit: env.log}
	return env
}

func registration(number string) ApplyRequest {
	return ApplyRequest{ActionType: "register", Actor: user, Mode: ModeApply, Parameters: map[string]any{"number": number}}
}

// run applies the action with a function that reads by read and then registers the number, whatever read returned.
func (env *systemReadEnv) run(t *testing.T, ctx context.Context, req ApplyRequest, read func(context.Context, *functionsdk.SystemReader) error) error {
	t.Helper()
	mountActionSDK(t, env.Engine, "finance_fn", "register", func(ctx context.Context, r *functionsdk.Request) ([]functionsdk.Edit, error) {
		_ = read(ctx, r.SystemReader)
		return []functionsdk.Edit{{Op: functionsdk.OpCreate, Type: "Registration", PK: "R-1", Changes: map[string]any{"id": "R-1", "number": r.Params["number"]}}}, nil
	})
	_, err := env.Apply(ctx, req)
	return err
}

func (env *systemReadEnv) reads(t *testing.T) []audit.ReadAuditEvent {
	t.Helper()
	events, err := env.log.ListReads(context.Background(), audit.ReadAuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func findNumber(number string) func(context.Context, *functionsdk.SystemReader) error {
	return func(ctx context.Context, r *functionsdk.SystemReader) error {
		_, err := r.Find(ctx, "Invoice", map[string]any{"number": number})
		return err
	}
}

func getInvoice(ctx context.Context, r *functionsdk.SystemReader) error {
	_, err := r.Get(ctx, "Invoice", "I-1")
	return err
}

func TestFunctionReadsAsServiceAccountWhatItsCallerMayNotSee(t *testing.T) {
	env := newSystemReadEnv(t)
	mountActionSDK(t, env.Engine, "finance_fn", "register", func(ctx context.Context, r *functionsdk.Request) ([]functionsdk.Edit, error) {
		if own, err := r.Reader.Find(ctx, "Invoice", nil, 0); err != nil || len(own) != 0 {
			t.Errorf("as the caller: %d invoices, %v", len(own), err)
		}
		found, err := r.SystemReader.Find(ctx, "Invoice", map[string]any{"number": r.Params["number"]})
		if err != nil {
			return nil, err
		}
		if len(found) == 1 {
			if want := map[string]any{"number": "100", "status": "PAID"}; !maps.Equal(found[0].Props, want) || found[0].PK != "I-1" || found[0].Version != 1 {
				t.Errorf("found %+v, want only %v", found[0], want)
			}
			got, err := r.SystemReader.Get(ctx, "Invoice", "I-1")
			if err != nil || !maps.Equal(got.Props, found[0].Props) {
				t.Errorf("get: %+v, %v", got, err)
			}
			return nil, functionsdk.Reject("DUPLICATE_INVOICE", "the number is taken")
		}
		if none, err := r.SystemReader.Get(ctx, "Invoice", "I-9"); none != nil || err != nil {
			t.Errorf("missing object: %+v, %v", none, err)
		}
		return []functionsdk.Edit{{Op: functionsdk.OpCreate, Type: "Registration", PK: "R-1", Changes: map[string]any{"id": "R-1"}}}, nil
	})

	if _, err := env.Apply(context.Background(), registration("100")); code(t, err) != "DUPLICATE_INVOICE" || len(env.commits.commits) != 0 {
		t.Errorf("taken number: %v, %d commits", err, len(env.commits.commits))
	}
	if _, err := env.Apply(context.Background(), registration("300")); err != nil || len(env.commits.commits) != 1 {
		t.Errorf("free number: %v, %d commits", err, len(env.commits.commits))
	}
	if env.accounts.asked != 2 {
		t.Errorf("the account was looked up %d times, want once for each call of the function", env.accounts.asked)
	}

	events := env.reads(t) // the newest first
	slices.Reverse(events)
	var got []string
	for _, e := range events {
		got = append(got, fmt.Sprint(e.Operation, " ", e.ObjectPK, " ", e.ReturnedCount, " ", e.SamplePKs, " ", e.Outcome))
		if e.Channel != audit.ChannelFunctionSystemRead || e.Actor != "svc-check" || e.Ontology != "register_test" || e.ObjectType != "Invoice" ||
			e.Sensitivity != "INTERNAL" || e.Metadata["requestedBy"] != "alice" || e.Metadata["actionType"] != "register" || e.Metadata["function"] != "register" {
			t.Errorf("event %+v", e)
		}
	}
	if want := []string{"SEARCH  1 [I-1] ALLOWED", "GET I-1 1 [I-1] ALLOWED", "SEARCH  0 [] ALLOWED", "GET I-9 0 [] ALLOWED"}; !slices.Equal(got, want) {
		t.Errorf("recorded %q, want %q", got, want)
	}
}

// The function in these cases ignores that its read failed, and the action has to fail nevertheless.
func TestSystemReadThatIsNotCompleteFailsTheAction(t *testing.T) {
	reading := func(systemReader string) func(*testing.T, *systemReadEnv) {
		return func(t *testing.T, env *systemReadEnv) {
			env.Ontologies = versionedOnt{active: compileRegisterOntology(t, 2, "      systemReader: { principalId: svc-check, objectTypes: { "+systemReader+" } }\n")}
		}
	}
	for name, c := range map[string]struct {
		setup  func(*testing.T, *systemReadEnv)
		read   func(context.Context, *functionsdk.SystemReader) error
		code   string
		denied bool // recorded as a refused read
	}{
		"account disabled": {setup: func(_ *testing.T, env *systemReadEnv) { env.accounts.err = serviceprincipal.ErrNotActive }, code: "SYSTEM_READ_NOT_GRANTED"},
		"grant revoked":    {setup: func(_ *testing.T, env *systemReadEnv) { env.accounts.err = serviceprincipal.ErrNotGranted }, code: "SYSTEM_READ_NOT_GRANTED"},
		"IAM is down":      {setup: func(_ *testing.T, env *systemReadEnv) { env.accounts.err = errors.New("timeout") }, code: "IAM_UNAVAILABLE"},
		"no IAM":           {setup: func(_ *testing.T, env *systemReadEnv) { env.SystemAccounts = nil }, code: "IAM_UNAVAILABLE"},
		"no audit log":     {setup: func(_ *testing.T, env *systemReadEnv) { env.ReadAudit = nil }, code: "IAM_UNAVAILABLE"},
		"audit log fails":  {setup: func(_ *testing.T, env *systemReadEnv) { env.ReadAudit = brokenReadAudit{} }, code: "READ_AUDIT_UNAVAILABLE"},
		"OpenFGA is down":  {setup: func(_ *testing.T, env *systemReadEnv) { env.Authz = fakeAuthz{err: errors.New("timeout")} }, code: "AUTHZ_UNAVAILABLE", denied: true},
		"object the account may not see": {setup: func(_ *testing.T, env *systemReadEnv) { env.deny["user:svc-check|viewer|invoice:I-1"] = true },
			code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"get of such an object": {setup: func(_ *testing.T, env *systemReadEnv) { env.deny["user:svc-check|viewer|invoice:I-1"] = true },
			read: getInvoice, code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"object with a marking": {setup: func(_ *testing.T, env *systemReadEnv) {
			env.objects.objs[objstore.ObjectRef{Type: "Invoice", PK: "I-1"}].Markings = []string{"COMPARTMENT:FINANCE"}
		}, code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"row outside of the restricted view": {read: func(ctx context.Context, r *functionsdk.SystemReader) error {
			_, err := r.Find(ctx, "Contract", nil)
			return err
		}, code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"property above the clearance": {setup: reading("Invoice: [number, margin]"), code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"such a property, no matches":  {setup: reading("Invoice: [number, margin]"), read: findNumber("999"), code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"property with a marking":      {setup: reading("Invoice: [number, note]"), code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"property for auditors of the object": {setup: func(t *testing.T, env *systemReadEnv) {
			reading("Invoice: [number, buyer]")(t, env)
			env.deny["user:svc-check|auditor|invoice:I-1"] = true
		}, code: "SYSTEM_READ_INCOMPLETE", denied: true},
		"object type that is not declared": {read: func(ctx context.Context, r *functionsdk.SystemReader) error {
			_, err := r.Find(ctx, "Registration", nil)
			return err
		}, code: "SYSTEM_READ_NOT_DECLARED"},
		"filter by a property that is not declared": {read: func(ctx context.Context, r *functionsdk.SystemReader) error {
			_, err := r.Find(ctx, "Invoice", map[string]any{"buyer": "ACME"})
			return err
		}, code: "SYSTEM_READ_NOT_DECLARED"},
		"filter by an unknown property": {read: func(ctx context.Context, r *functionsdk.SystemReader) error {
			_, err := r.Find(ctx, "Invoice", map[string]any{"nummber": "100"})
			return err
		}, code: "UNKNOWN_PROPERTY"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newSystemReadEnv(t)
			if c.setup != nil {
				c.setup(t, env)
			}
			read := c.read
			if read == nil {
				read = findNumber("100")
			}
			var told error
			err := env.run(t, context.Background(), registration("100"), func(ctx context.Context, r *functionsdk.SystemReader) error {
				told = read(ctx, r)
				return told
			})
			if code(t, err) != c.code || len(env.commits.commits) != 0 {
				t.Errorf("error %v, want %s; %d commits", err, c.code, len(env.commits.commits))
			}
			if told == nil || !strings.Contains(told.Error(), c.code) {
				t.Errorf("the function was told %v", told)
			}
			if strings.Contains(err.Error(), "I-1") {
				t.Errorf("the caller is told which object it is: %v", err)
			}
			events := env.reads(t)
			if denied := len(events) == 1 && events[0].Outcome == "DENIED" && events[0].Metadata["requestedBy"] == "alice"; denied != c.denied || (!c.denied && len(events) != 0) {
				t.Errorf("recorded %+v, want a refused read: %v", events, c.denied)
			}
		})
	}
}

func TestSystemReadOfPropertiesForAuditorsOfTheObject(t *testing.T) {
	env := newSystemReadEnv(t)
	env.Ontologies = versionedOnt{active: compileRegisterOntology(t, 2, "      systemReader: { principalId: svc-check, objectTypes: { Invoice: [number, buyer] } }\n")}
	err := env.run(t, context.Background(), registration("100"), func(ctx context.Context, r *functionsdk.SystemReader) error {
		o, err := r.Get(ctx, "Invoice", "I-1")
		if err != nil || o.Props["buyer"] != "ACME" {
			t.Errorf("%+v, %v", o, err)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
	if events := env.reads(t); len(events) != 1 || events[0].Sensitivity != "CONFIDENTIAL" {
		t.Errorf("recorded %+v", events)
	}
}

func TestSystemReadNeverReturnsAPart(t *testing.T) {
	for objects, want := range map[int]string{MaxFindResults: "", MaxFindResults + 1: "TOO_MANY_OBJECTS"} {
		env := newSystemReadEnv(t)
		var all []*objstore.Object
		for i := range objects {
			all = append(all, obj("Invoice", fmt.Sprintf("I-%06d", i), map[string]any{"number": "100"}))
		}
		env.Objects = pagesOf{all}
		found := -1
		err := env.run(t, context.Background(), registration("100"), func(ctx context.Context, r *functionsdk.SystemReader) error {
			objs, err := r.Find(ctx, "Invoice", nil)
			found = len(objs)
			return err
		})
		if want == "" && (err != nil || found != objects) || want != "" && (err == nil || code(t, err) != want || found != 0) {
			t.Errorf("%d objects: %d found, %v; want error %q", objects, found, err, want)
		}
	}
}

// pagesOf returns its objects in pages, whatever the filter.
type pagesOf struct{ all []*objstore.Object }

func (p pagesOf) GetMany(context.Context, *spec.CompiledOntology, []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	return nil, nil
}

func (p pagesOf) Find(_ context.Context, _ *spec.CompiledOntology, _ string, _ objstore.Filter, page objstore.Page) ([]*objstore.Object, string, error) {
	start := 0
	if page.Token != "" {
		start = 1 + slices.IndexFunc(p.all, func(o *objstore.Object) bool { return o.Ref.PK == page.Token })
	}
	end := min(start+page.Size, len(p.all))
	if end == len(p.all) {
		return p.all[start:end], "", nil
	}
	return p.all[start:end], p.all[end-1].Ref.PK, nil
}

func TestSystemReadOnlyByTheFunctionInForceOnTheMainBranch(t *testing.T) {
	declare := func(version int64, principal, types string) *spec.CompiledOntology {
		return compileRegisterOntology(t, version, "      systemReader: { principalId: "+principal+", objectTypes: { "+types+" } }\n")
	}
	otherFunction := declare(1, "svc-check", "Invoice: [number]")
	otherFunction.ActionTypes["register"].Function.Ref = "registerOld"
	for name, c := range map[string]struct {
		ctx      func(context.Context) context.Context
		old      *spec.CompiledOntology // version 1, which the request asks for
		removed  bool                   // the active version has no declaration
		scenario bool                   // run in a sandbox, which a branch requires
		code     string
	}{
		"main branch":            {},
		"another branch":         {ctx: func(ctx context.Context) context.Context { return tenant.WithBranch(ctx, "draft") }, scenario: true, code: "SYSTEM_READ_NOT_PUBLISHED"},
		"chosen function":        {ctx: func(ctx context.Context) context.Context { return tenant.WithFunctionVersion(ctx, "0.9.0") }, code: "SYSTEM_READ_NOT_PUBLISHED"},
		"version with less":      {old: declare(1, "svc-check", "Invoice: [number]")},
		"version with a type":    {old: declare(1, "svc-check", "Invoice: [number], Registration: [number]"), code: "SYSTEM_READ_NOT_PUBLISHED"},
		"version with a field":   {old: declare(1, "svc-check", "Invoice: [number, buyer]"), code: "SYSTEM_READ_NOT_PUBLISHED"},
		"version of an account":  {old: declare(1, "svc-old", "Invoice: [number]"), code: "SYSTEM_READ_NOT_PUBLISHED"},
		"version of a function":  {old: otherFunction, code: "SYSTEM_READ_NOT_PUBLISHED"},
		"version before removal": {old: declare(1, "svc-check", "Invoice: [number]"), removed: true, code: "SYSTEM_READ_NOT_PUBLISHED"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newSystemReadEnv(t)
			req, ctx := registration("100"), context.Background()
			if c.old != nil {
				active := env.Ontologies.(versionedOnt).active
				if c.removed {
					active = compileRegisterOntology(t, 2, "")
				}
				env.Ontologies = versionedOnt{active: active, others: []*spec.CompiledOntology{c.old}}
				req.OntologyVersion = &c.old.Version
			}
			if c.ctx != nil {
				ctx = c.ctx(ctx)
			}
			if c.scenario {
				env.Scenarios = objstore.NewMemScenarioStore()
				sc, err := env.CreateScenario(ctx, user, CreateScenarioRequest{Name: "draft"})
				if err != nil {
					t.Fatal(err)
				}
				req.ScenarioID = sc.ScenarioID
			}
			ref := "register"
			if c.old != nil {
				ref = c.old.ActionTypes["register"].Function.Ref
			}
			mountActionSDK(t, env.Engine, "finance_fn", ref, func(ctx context.Context, r *functionsdk.Request) ([]functionsdk.Edit, error) {
				_ = findNumber("100")(ctx, r.SystemReader)
				return []functionsdk.Edit{{Op: functionsdk.OpCreate, Type: "Registration", PK: "R-1", Changes: map[string]any{"id": "R-1"}}}, nil
			})
			_, err := env.Apply(ctx, req)
			if c.code == "" && err != nil || c.code != "" && (err == nil || code(t, err) != c.code) {
				t.Errorf("error %v, want %q", err, c.code)
			}
			if c.code != "" && env.accounts.asked != 0 {
				t.Error("the account was looked up")
			}
		})
	}
}

func TestFunctionWithoutTheDeclarationHasNoSystemReader(t *testing.T) {
	env := newSystemReadEnv(t)
	env.Ontologies = versionedOnt{active: compileRegisterOntology(t, 2, "")}
	err := env.run(t, context.Background(), registration("100"), func(ctx context.Context, r *functionsdk.SystemReader) error {
		if r != nil {
			t.Error("the function has a system reader")
		}
		err := findNumber("100")(ctx, r)
		if err == nil {
			t.Error("a read without a declaration has to fail")
		}
		return err
	})
	if err != nil || env.accounts.asked != 0 {
		t.Errorf("error %v, account looked up %d times", err, env.accounts.asked)
	}
}

// Whoever finds out the address of a callback gets no further than the declaration of its action type.
func TestSystemReadCallbackNeedsTheDeclaration(t *testing.T) {
	env := newSystemReadEnv(t)
	env.Ontologies = versionedOnt{active: compileRegisterOntology(t, 2, "")}
	mountActionSDK(t, env.Engine, "finance_fn", "register", nil)
	var status int
	fn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Reader map[string]string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Reader["systemUrl"] != "" {
			t.Errorf("the function is told of %s", req.Reader["systemUrl"])
		}
		if resp, err := http.Post(req.Reader["url"]+"/system/find", "application/json", strings.NewReader(`{"type":"Invoice"}`)); err == nil {
			status = resp.StatusCode
			resp.Body.Close()
		}
		_, _ = w.Write([]byte(`{"edits":[{"op":"CREATE","type":"Registration","pk":"R-1","changes":{"id":"R-1"}}]}`))
	}))
	t.Cleanup(fn.Close)
	env.Runtimes["finance_fn"].URL = fn.URL
	if _, err := env.Apply(context.Background(), registration("100")); err != nil || status != http.StatusForbidden || env.accounts.asked != 0 {
		t.Errorf("status %d, error %v", status, err)
	}
}

func TestSystemReadSeesTheScenario(t *testing.T) {
	env := newSystemReadEnv(t)
	env.Scenarios = objstore.NewMemScenarioStore()
	ctx := context.Background()
	sc, err := env.CreateScenario(ctx, user, CreateScenarioRequest{Name: "month end"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Scenarios.AppendScenarioAction(ctx, "register_test", sc.ScenarioID, objstore.ScenarioActionEntry{ActionType: "register", ActorID: "alice"},
		[]objstore.ScenarioObjectOverlay{{ObjectType: "Invoice", ObjectPK: "I-3", SimVersion: 1, Op: objstore.OpCreate,
			PropsDelta: map[string]any{"id": "I-3", "number": "300"}, FullProps: map[string]any{"id": "I-3", "number": "300"}}}, nil); err != nil {
		t.Fatal(err)
	}
	req := registration("300")
	req.ScenarioID = sc.ScenarioID
	found := -1
	err = env.run(t, ctx, req, func(ctx context.Context, r *functionsdk.SystemReader) error {
		objs, err := r.Find(ctx, "Invoice", map[string]any{"number": "300"})
		found = len(objs)
		return err
	})
	if err != nil || found != 1 {
		t.Errorf("%d found, %v", found, err)
	}
	if events := env.reads(t); len(events) != 1 || events[0].Metadata["scenarioId"] != sc.ScenarioID {
		t.Errorf("recorded %+v", events)
	}
}

func TestSystemReadSeesWhatTheBatchHasDone(t *testing.T) {
	env := newSystemReadEnv(t)
	env.Ontologies = versionedOnt{active: compileRegisterOntology(t, 2, "      systemReader: { principalId: svc-check, objectTypes: { Registration: [number] } }\n")}
	env.Committer = batchCommitter{env.commits}
	calls := 0
	mountActionSDK(t, env.Engine, "finance_fn", "register", func(ctx context.Context, r *functionsdk.Request) ([]functionsdk.Edit, error) {
		calls++
		number := r.Params["number"]
		if taken, err := r.SystemReader.Find(ctx, "Registration", map[string]any{"number": number}); err != nil {
			return nil, err
		} else if len(taken) > 0 {
			return nil, functionsdk.Reject("DUPLICATE_NUMBER", "the number is taken")
		}
		return []functionsdk.Edit{{Op: functionsdk.OpCreate, Type: "Registration", PK: fmt.Sprintf("R-%d", calls), Changes: map[string]any{"number": number}}}, nil
	})
	if _, err := env.ApplyBatchAtomic(context.Background(), []ApplyRequest{registration("300"), registration("300")}); code(t, err) != "DUPLICATE_NUMBER" {
		t.Errorf("error %v", err)
	}
}

// What the account may read counts when the action is carried out, not when it was requested.
func TestApprovedActionReadsWithTheRightsOfTheMoment(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		env := newSystemReadEnv(t)
		env.Approvals = NewMemApprovalStore()
		env.Ontologies.(versionedOnt).active.ActionTypes["register"].Approval = &spec.ActionApproval{When: "true",
			Stages: []spec.ApprovalStage{{Name: "sign_off", Mode: "ANY", RequiredApprovals: 1, ApproverGroups: []string{"finance"}}}}
		ctx := context.Background()
		mountActionSDK(t, env.Engine, "finance_fn", "register", func(ctx context.Context, r *functionsdk.Request) ([]functionsdk.Edit, error) {
			_ = findNumber("100")(ctx, r.SystemReader)
			return []functionsdk.Edit{{Op: functionsdk.OpCreate, Type: "Registration", PK: "R-1", Changes: map[string]any{"id": "R-1"}}}, nil
		})
		res, err := env.Apply(ctx, registration("100"))
		if err != nil || res.Status != StatusPendingApproval {
			t.Fatalf("%+v, %v", res, err)
		}
		if revoked {
			env.accounts.err = serviceprincipal.ErrNotGranted
		}
		_, err = env.DecideApproval(ctx, "register_test", res.ApprovalID, member("carol", "finance"), "APPROVE", "")
		if revoked && (err == nil || code(t, err) != "SYSTEM_READ_NOT_GRANTED" || len(env.commits.commits) != 0) ||
			!revoked && (err != nil || len(env.commits.commits) != 1) {
			t.Errorf("revoked %v: %v, %d commits", revoked, err, len(env.commits.commits))
		}
	}
}
