package action

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type multiOntFakeLoader struct {
	objs map[string]map[objstore.ObjectRef]*objstore.Object
}

func newMultiOntFakeLoader() *multiOntFakeLoader {
	return &multiOntFakeLoader{objs: map[string]map[objstore.ObjectRef]*objstore.Object{}}
}

func (l *multiOntFakeLoader) put(ontName string, o *objstore.Object) {
	if l.objs[ontName] == nil {
		l.objs[ontName] = map[objstore.ObjectRef]*objstore.Object{}
	}
	l.objs[ontName][o.Ref] = o
}

func (l *multiOntFakeLoader) GetMany(_ context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	m := l.objs[ont.APIName]
	for _, r := range refs {
		if o, ok := m[r]; ok && !o.Deleted {
			cp := *o
			cp.Props = clonePropMap(o.Props)
			out[r] = &cp
		}
	}
	return out, nil
}

func (l *multiOntFakeLoader) Find(_ context.Context, ont *spec.CompiledOntology, typ string, _ objstore.Filter, _ objstore.Page) ([]*objstore.Object, string, error) {
	var out []*objstore.Object
	for ref, o := range l.objs[ont.APIName] {
		if ref.Type == typ && !o.Deleted {
			cp := *o
			cp.Props = clonePropMap(o.Props)
			out = append(out, &cp)
		}
	}
	return out, "", nil
}

type multiOntFakeCommitter struct {
	loader *multiOntFakeLoader
	runs   []*CommitInput
}

func (c *multiOntFakeCommitter) FindByIdempotency(_ context.Context, _, _, _ string) (*PriorRun, error) {
	return nil, nil
}
func (c *multiOntFakeCommitter) Reserve(_ context.Context, _ *CommitInput) error { return nil }
func (c *multiOntFakeCommitter) CommitReserved(ctx context.Context, in *CommitInput) (*ApplyResult, error) {
	return c.Commit(ctx, in)
}
func (c *multiOntFakeCommitter) MarkFailed(_ context.Context, _, _, _ string) error { return nil }
func (c *multiOntFakeCommitter) MarkRun(_ context.Context, _, _, _, _ string) error { return nil }
func (c *multiOntFakeCommitter) GetRun(_ context.Context, rid string) (*RunRecord, error) {
	for _, in := range c.runs {
		if in.ActionRID == rid {
			return &RunRecord{
				ActionRID:       in.ActionRID,
				Ontology:        in.Ontology.APIName,
				OntologyVersion: in.Ontology.Version,
				ActionType:      in.ActionType,
				ActorID:         in.Actor.ID,
				Status:          StatusCommitted,
			}, nil
		}
	}
	return nil, nil
}
func (c *multiOntFakeCommitter) applyIn(in *CommitInput) *ApplyResult {
	c.runs = append(c.runs, in)
	for _, ed := range in.Edits {
		switch ed.Op {
		case objstore.OpCreate:
			props := clonePropMap(ed.Changes)
			if ot := in.Ontology.ObjectTypes[ed.Ref.Type]; ot != nil {
				props[ot.PrimaryKey] = ed.Ref.PK
			}
			c.loader.put(in.Ontology.APIName, &objstore.Object{Ref: ed.Ref, Version: 1, Props: props, Markings: ed.Markings})
		case objstore.OpModify:
			if m := c.loader.objs[in.Ontology.APIName]; m != nil {
				if cur := m[ed.Ref]; cur != nil {
					for k, v := range ed.Changes {
						cur.Props[k] = v
					}
					cur.Version++
				}
			}
		case objstore.OpDelete:
			if m := c.loader.objs[in.Ontology.APIName]; m != nil {
				delete(m, ed.Ref)
			}
		}
	}
	res := *in.Result
	res.ActionRID = in.ActionRID
	res.Status = StatusCommitted
	return &res
}
func (c *multiOntFakeCommitter) Commit(_ context.Context, in *CommitInput) (*ApplyResult, error) {
	return c.applyIn(in), nil
}
func (c *multiOntFakeCommitter) CommitBatch(_ context.Context, inputs []*CommitInput) ([]*ApplyResult, error) {
	out := make([]*ApplyResult, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, c.applyIn(in))
	}
	return out, nil
}

type multiStaticOntSource struct{ ont *spec.CompiledOntology }

func (s multiStaticOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}
func (s multiStaticOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func compileTestOnt(t *testing.T, files map[string]string, up map[string]*spec.CompiledOntology) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{}
	for k, v := range files {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	loaded, ld := spec.LoadFS(fsys, ".")
	ont, cd := spec.CompileWithOptions(loaded, spec.CompileOptions{Upstream: up})
	all := append(ld, cd...)
	if all.HasErrors(false) {
		t.Fatalf("compile failed: %s", all)
	}
	ont.Version = 1
	return ont
}

func TestComplexSpatialActionParamsApplyAndValidation(t *testing.T) {
	ont := compileTestOnt(t, map[string]string{
		"ontology.yaml": `ontology: { apiName: field_ops }`,
		"objects.yaml": `objectTypes:
  - apiName: Site
    primaryKey: siteId
    titleProperty: name
    properties:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: geopoint
      boundary: geoshape
      tags: array<string>
      address:
        type: struct
        fields:
          city: { type: string, required: true }
          zip: string
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
      cityName: string
      latitude: double
`,
		"actions.yaml": `actionTypes:
  - apiName: registerSite
    parameters:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: { type: geopoint, required: true }
      boundary: { type: geoshape }
      tags: { type: array<string> }
      address:
        type: struct
        required: true
        fields:
          city: { type: string, required: true }
          zip: string
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
    submissionCriteria:
      - expr: "coords.lat >= -90.0 && size(tags) <= 5"
        message: "coords or tags invalid"
    rules:
      - createObject:
          objectType: Site
          set:
            siteId: "{{siteId}}"
            name: "{{name}}"
            coords: "{{coords}}"
            boundary: "{{boundary}}"
            tags: "{{tags}}"
            address: "{{address}}"
            checkpoints: "{{checkpoints}}"
            cityName: "{{address.city}}"
            latitude: "{{coords.lat}}"
`,
	}, nil)

	loader := newMultiOntFakeLoader()
	committer := &multiOntFakeCommitter{loader: loader}
	eng := &Engine{Ontologies: multiStaticOntSource{ont}, Objects: loader, Authz: authz.AllowAll{}, Committer: committer}
	actor := Actor{ID: "alice", Kind: ActorUser}

	// Valid complex + spatial apply.
	res, err := eng.Apply(context.Background(), ApplyRequest{
		ActionType: "registerSite",
		Actor:      actor,
		Mode:       ModeApply,
		Parameters: map[string]any{
			"siteId": "S-1",
			"name":   "Pudong Terminal",
			"coords": map[string]any{"lat": 31.14, "lon": 121.80},
			"boundary": map[string]any{
				"type":        "Polygon",
				"coordinates": []any{[]any{[]any{121.7, 31.1}, []any{121.9, 31.1}, []any{121.9, 31.2}, []any{121.7, 31.1}}},
			},
			"tags":    []any{"hub", "cargo"},
			"address": map[string]any{"city": "Shanghai", "zip": "201207"},
			"checkpoints": []any{
				map[string]any{"label": "Gate A", "point": map[string]any{"lat": 31.141, "lon": 121.801}},
			},
		},
	})
	if err != nil {
		t.Fatalf("Apply registerSite failed: %v", err)
	}
	if res.Status != StatusCommitted {
		t.Fatalf("expected COMMITTED, got %s", res.Status)
	}
	saved := loader.objs["field_ops"][objstore.ObjectRef{Type: "Site", PK: "S-1"}]
	if saved == nil || saved.Props["cityName"] != "Shanghai" || saved.Props["latitude"] != 31.14 {
		t.Fatalf("unexpected persisted site props: %+v", saved)
	}

	// Invalid missing required struct field -> 400 INVALID_PARAMETER.
	_, err = eng.Apply(context.Background(), ApplyRequest{
		ActionType: "registerSite",
		Actor:      actor,
		Mode:       ModeApply,
		Parameters: map[string]any{
			"siteId":  "S-2",
			"name":    "Bad",
			"coords":  map[string]any{"lat": 31.14, "lon": 121.80},
			"address": map[string]any{"zip": "201207"},
		},
	})
	if err == nil || apperr.As(err).HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 INVALID_PARAMETER for missing required struct field, got: %v", err)
	}
}

func TestFederatedActionsAtomicBatchAndLinkedScenarios(t *testing.T) {
	provider := compileTestOnt(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    actionTypes: [escalateOrder]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      priority: string
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
`,
	}, nil)

	consumer := compileTestOnt(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_ops
  imports:
    - alias: core
      ontology: core_erp
      minVersion: 1
`,
		"objects.yaml": `objectTypes:
  - apiName: Dispatch
    primaryKey: dispatchId
    titleProperty: summary
    properties:
      dispatchId: { type: string, required: true }
      summary: { type: string, required: true }
      orderId: string
`,
		"actions.yaml": `actionTypes:
  - apiName: createDispatch
    parameters:
      dispatchId: { type: string, required: true }
      summary: { type: string, required: true }
      orderId: { type: string, required: true }
    rules:
      - createObject:
          objectType: Dispatch
          set:
            dispatchId: "{{dispatchId}}"
            summary: "{{summary}}"
            orderId: "{{orderId}}"
`,
	}, map[string]*spec.CompiledOntology{"core_erp": provider})

	loader := newMultiOntFakeLoader()
	loader.put("core_erp", &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "Order", PK: "ORD-1"},
		Version: 1,
		Props:   map[string]any{"orderId": "ORD-1", "title": "Engine Order", "priority": "NORMAL"},
	})
	committer := &multiOntFakeCommitter{loader: loader}
	scenarios := objstore.NewMemScenarioStore()
	liveProvider := provider

	eng := &Engine{
		Ontologies: multiStaticOntSource{consumer},
		OntologyResolver: func(_ context.Context, name string) (*spec.CompiledOntology, error) {
			if name == "core_erp" {
				return liveProvider, nil
			}
			return consumer, nil
		},
		Objects:   loader,
		Authz:     authz.AllowAll{},
		Committer: committer,
		Scenarios: scenarios,
	}
	actor := Actor{ID: "alice", Kind: ActorUser}
	ctx := context.Background()

	// 1. Cross-ontology ApplyBatchAtomic mutates both field_ops and core_erp in one batch.
	batchRes, err := eng.ApplyBatchAtomic(ctx, []ApplyRequest{
		{
			ActionType: "createDispatch",
			StepID:     "d1",
			Actor:      actor,
			Parameters: map[string]any{"dispatchId": "DSP-1", "summary": "Urgent dispatch", "orderId": "ORD-1"},
		},
		{
			ActionType: "core.escalateOrder",
			StepID:     "e1",
			Actor:      actor,
			Parameters: map[string]any{"order": "ORD-1", "priority": "CRITICAL"},
		},
	})
	if err != nil {
		t.Fatalf("cross-ontology ApplyBatchAtomic failed: %v", err)
	}
	if len(batchRes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(batchRes))
	}
	if got := loader.objs["core_erp"][objstore.ObjectRef{Type: "Order", PK: "ORD-1"}].Props["priority"]; got != "CRITICAL" {
		t.Fatalf("expected provider Order.priority=CRITICAL, got %v", got)
	}

	// 2. Linked Cross-Ontology CoW Scenario: staging a federated action auto-provisions child scenario.
	parentMeta, err := eng.CreateScenario(ctx, actor, CreateScenarioRequest{Name: "Cross-Ontology Plan"})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createDispatch",
		ScenarioID: parentMeta.ScenarioID,
		Actor:      actor,
		Mode:       ModeApply,
		Parameters: map[string]any{"dispatchId": "DSP-2", "summary": "Simulated", "orderId": "ORD-1"},
	}); err != nil {
		t.Fatalf("stage local action: %v", err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "core.escalateOrder",
		ScenarioID: parentMeta.ScenarioID,
		Actor:      actor,
		Mode:       ModeApply,
		Parameters: map[string]any{"order": "ORD-1", "priority": "P0_SIM"},
	}); err != nil {
		t.Fatalf("stage federated action: %v", err)
	}
	// Baseline must remain untouched before commit.
	if got := loader.objs["core_erp"][objstore.ObjectRef{Type: "Order", PK: "ORD-1"}].Props["priority"]; got != "CRITICAL" {
		t.Fatalf("baseline mutated before scenario commit: %v", got)
	}
	det, err := eng.GetScenarioDetail(ctx, "field_ops", parentMeta.ScenarioID, actor)
	if err != nil || len(det.LinkedScenarios) != 1 || det.LinkedScenarios[0].Ontology != "core_erp" {
		t.Fatalf("expected 1 linked core_erp child scenario, got detail=%+v err=%v", det, err)
	}
	childID := det.LinkedScenarios[0].ScenarioID

	// Direct standalone commit on child scenario MUST be blocked with 409 LINKED_CHILD_SCENARIO.
	if _, err := eng.CommitScenario(ctx, "core_erp", childID, actor); err == nil || apperr.As(err).Code != "LINKED_CHILD_SCENARIO" {
		t.Fatalf("expected 409 LINKED_CHILD_SCENARIO on standalone child commit, got: %v", err)
	}

	// Unified parent commit atomically materializes both field_ops and core_erp!
	commitRes, err := eng.CommitScenario(ctx, "field_ops", parentMeta.ScenarioID, actor)
	if err != nil {
		t.Fatalf("CommitScenario failed: %v", err)
	}
	if commitRes.LinkedCommits["core_erp"] == nil {
		t.Fatalf("expected core_erp entry in LinkedCommits, got %+v", commitRes)
	}
	if got := loader.objs["core_erp"][objstore.ObjectRef{Type: "Order", PK: "ORD-1"}].Props["priority"]; got != "P0_SIM" {
		t.Fatalf("expected provider Order.priority=P0_SIM after unified commit, got %v", got)
	}
	if loader.objs["field_ops"][objstore.ObjectRef{Type: "Dispatch", PK: "DSP-2"}] == nil {
		t.Fatal("expected DSP-2 created in field_ops after unified commit")
	}

	// 3. Live export revocation returns 403 FEDERATED_EXPORT_REVOKED.
	revoked := *provider
	revoked.Exports = &spec.OntologyExports{ObjectTypes: []string{"Order"}}
	liveProvider = &revoked
	_, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "core.escalateOrder",
		Actor:      actor,
		Mode:       ModeApply,
		Parameters: map[string]any{"order": "ORD-1", "priority": "BLOCKED"},
	})
	if err == nil || apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "FEDERATED_EXPORT_REVOKED" {
		t.Fatalf("expected 403 FEDERATED_EXPORT_REVOKED after export removal, got: %v", err)
	}

	// 4. Verify MaxBatchRequests supports 1,000 steps in one ApplyBatchAtomic.
	bigBatch := make([]ApplyRequest, 1000)
	for i := range bigBatch {
		bigBatch[i] = ApplyRequest{
			ActionType: "createDispatch",
			Actor:      actor,
			Parameters: map[string]any{
				"dispatchId": fmt.Sprintf("BULK-%04d", i),
				"summary":    "Bulk step",
				"orderId":    "ORD-1",
			},
		}
	}
	bigRes, err := eng.ApplyBatchAtomic(ctx, bigBatch)
	if err != nil || len(bigRes) != 1000 {
		t.Fatalf("1000-step ApplyBatchAtomic failed: len=%d err=%v", len(bigRes), err)
	}
	if !strings.EqualFold(MaxBatchRequestsStr(), "1000") {
		t.Fatalf("MaxBatchRequests = %d, want 1000", MaxBatchRequests)
	}
}

func MaxBatchRequestsStr() string { return fmt.Sprintf("%d", MaxBatchRequests) }
