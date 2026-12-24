package query

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type stubTemporalMergeStore struct {
	objs           map[objstore.ObjectRef]*objstore.Object
	mergedTargets  map[string]string
	asOfObjects    map[string][]*objstore.Object
	asOfScanExceed bool
}

func (s *stubTemporalMergeStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o := s.objs[r]; o != nil {
			out[r] = o
		}
	}
	return out, nil
}

func (s *stubTemporalMergeStore) Links(_ context.Context, _ *spec.CompiledOntology, _ objstore.ObjectRef, _ string, _ int) ([]*objstore.Object, error) {
	return nil, nil
}

func (s *stubTemporalMergeStore) Search(_ context.Context, _ *spec.CompiledOntology, typ string, _ objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	var out []*objstore.Object
	for r, o := range s.objs {
		if r.Type == typ {
			out = append(out, o)
		}
	}
	return out, false, nil
}

func (s *stubTemporalMergeStore) Aggregate(_ context.Context, _ *spec.CompiledOntology, _ string, _ objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func (s *stubTemporalMergeStore) ResolveMergedTargetPK(_ context.Context, _, typ, pk string) (string, bool, error) {
	tgt := s.mergedTargets[typ+"/"+pk]
	return tgt, tgt != "", nil
}

func (s *stubTemporalMergeStore) ReconstructObjectsAt(_ context.Context, _ *spec.CompiledOntology, typ string, _ time.Time, _ int) ([]*objstore.Object, error) {
	if s.asOfScanExceed {
		return nil, objstore.ErrAsOfScanLimitExceeded
	}
	return s.asOfObjects[typ], nil
}

func (s *stubTemporalMergeStore) ReconstructM2MLinksAt(_ context.Context, _ *spec.CompiledOntology, _ *spec.LinkType, _ time.Time) ([]objstore.TemporalLinkEdge, error) {
	return nil, nil
}

type stubOntSource struct{ ont *spec.CompiledOntology }

func (s stubOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s stubOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestDuplicateDiscoveryScoringAndRedactionProtection(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mdm",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"Material": {
				APIName:       "Material",
				PrimaryKey:    "id",
				TitleProperty: "name",
				TableName:     "mdm_material",
				EntityResolution: &spec.EntityResolutionPolicy{
					Enabled:   true,
					Threshold: 0.65,
					MatchFields: []spec.EntityMatchField{
						{Property: "sku", Weight: 0.5, Matcher: "exact"},
						{Property: "name", Weight: 0.4, Matcher: "trigram"},
						{Property: "secretCode", Weight: 0.5, Matcher: "exact"},
					},
				},
				Properties: map[string]*spec.Property{
					"id":         {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"sku":        {APIName: "sku", Type: spec.TypeRef{Base: spec.TString}},
					"name":       {APIName: "name", Type: spec.TypeRef{Base: spec.TString}},
					"secretCode": {APIName: "secretCode", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensConfidential},
				},
				PropertyOrder: []string{"id", "sku", "name", "secretCode"},
			},
			"PlainType": {
				APIName:       "PlainType",
				PrimaryKey:    "id",
				TitleProperty: "id",
				TableName:     "mdm_plain",
				Properties:    map[string]*spec.Property{"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}}},
			},
		},
	}

	store := &stubTemporalMergeStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Material", PK: "M-1"}: {
				Ref: objstore.ObjectRef{Type: "Material", PK: "M-1"}, Version: 1,
				Props: map[string]any{"id": "M-1", "sku": "TI-BOLT-01", "name": "钛合金高强螺栓 M12", "secretCode": "TOP-A"},
			},
			{Type: "Material", PK: "M-2"}: {
				Ref: objstore.ObjectRef{Type: "Material", PK: "M-2"}, Version: 1,
				Props: map[string]any{"id": "M-2", "sku": "TI-BOLT-01", "name": "钛合金高强螺栓 M12 备件", "secretCode": "TOP-B"},
			},
			{Type: "Material", PK: "M-3"}: {
				Ref: objstore.ObjectRef{Type: "Material", PK: "M-3"}, Version: 1,
				Props: map[string]any{"id": "M-3", "sku": "RUBBER-99", "name": "普通橡胶密封圈", "secretCode": "TOP-A"},
			},
		},
	}
	svc := &Service{Ontologies: stubOntSource{ont: ont}, Store: store, Authz: authz.AllowAll{}}

	// Disabled type must fail with 400 ENTITY_RESOLUTION_NOT_ENABLED.
	if _, err := svc.FindDuplicates(context.Background(), Caller{ID: "u1"}, "PlainType", DuplicateSearchRequest{}); err == nil {
		t.Fatal("expected error for type without entityResolution")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.Code != "ENTITY_RESOLUTION_NOT_ENABLED" {
		t.Fatalf("expected ENTITY_RESOLUTION_NOT_ENABLED, got %v", err)
	}

	// Standard caller (INTERNAL clearance): secretCode is redacted and MUST NOT be included in similarity scoring.
	res, err := svc.FindDuplicates(context.Background(), Caller{ID: "u1", Clearance: "INTERNAL"}, "Material", DuplicateSearchRequest{})
	if err != nil {
		t.Fatalf("FindDuplicates failed: %v", err)
	}
	if len(res.Candidates) != 1 {
		t.Fatalf("expected exactly 1 duplicate candidate pair (M-1 vs M-2), got %d: %+v", len(res.Candidates), res.Candidates)
	}
	for _, fs := range res.Candidates[0].FieldScores {
		if fs.Property == "secretCode" {
			t.Fatalf("redacted property secretCode must never appear in similarity breakdown")
		}
	}
	if res.Candidates[0].Score < 0.7 {
		t.Fatalf("expected high CJK+exact similarity score >= 0.7, got %v", res.Candidates[0].Score)
	}
}

func TestFollowMergeZeroPermissionLeakAndAsOfConflicts(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mdm",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"Material": {
				APIName:       "Material",
				PrimaryKey:    "id",
				TitleProperty: "name",
				TableName:     "mdm_material",
				Properties: map[string]*spec.Property{
					"id":   {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"name": {APIName: "name", Type: spec.TypeRef{Base: spec.TString}},
				},
				PropertyOrder: []string{"id", "name"},
			},
		},
	}

	store := &stubTemporalMergeStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Material", PK: "M-MASTER"}: {
				Ref:      objstore.ObjectRef{Type: "Material", PK: "M-MASTER"},
				Version:  2,
				Markings: []string{"COMPARTMENT:FINANCE"},
				Props:    map[string]any{"id": "M-MASTER", "name": "Master Bolt"},
			},
		},
		mergedTargets: map[string]string{"Material/M-DUP": "M-MASTER"},
	}
	svc := &Service{Ontologies: stubOntSource{ont: ont}, Store: store, Authz: authz.AllowAll{}}

	// Without followMerge, merged-away source returns 404.
	if _, _, err := svc.GetWithOptions(context.Background(), Caller{ID: "u1", Markings: []string{"COMPARTMENT:FINANCE"}}, nil, "Material", "M-DUP", false); err == nil {
		t.Fatal("expected 404 without followMerge")
	}

	// With followMerge=true and sufficient markings, redirects cleanly with mergedFromPk set.
	view, _, err := svc.GetWithOptions(context.Background(), Caller{ID: "u1", Markings: []string{"COMPARTMENT:FINANCE"}}, nil, "Material", "M-DUP", true)
	if err != nil {
		t.Fatalf("expected followMerge redirect to succeed, got %v", err)
	}
	if view.PK != "M-MASTER" || view.MergedFromPK != "M-DUP" {
		t.Fatalf("unexpected redirected view: pk=%q mergedFromPk=%q", view.PK, view.MergedFromPK)
	}

	// With followMerge=true but missing target markings -> MUST return 404 (zero cross-permission leak).
	if _, _, err := svc.GetWithOptions(context.Background(), Caller{ID: "u2"}, nil, "Material", "M-DUP", true); err == nil {
		t.Fatal("expected 404 when caller lacks markings on merge target")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 OBJECT_NOT_FOUND, got %v", err)
	}

	// asOf + Scenario overlay -> 400 ASOF_SCENARIO_CONFLICT.
	scCtx := objstore.WithScenarioOverlay(context.Background(), &objstore.ScenarioOverlay{ScenarioID: "sc_1"})
	if _, err := svc.Search(scCtx, Caller{ID: "u1"}, "Material", SearchRequest{AsOf: time.Now().UTC().Format(time.RFC3339)}); err == nil {
		t.Fatal("expected ASOF_SCENARIO_CONFLICT")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.Code != "ASOF_SCENARIO_CONFLICT" {
		t.Fatalf("expected ASOF_SCENARIO_CONFLICT, got %v", err)
	}

	// asOf scan ceiling exceeded -> 422 ASOF_SCAN_LIMIT_EXCEEDED.
	store.asOfScanExceed = true
	if _, err := svc.Search(context.Background(), Caller{ID: "u1"}, "Material", SearchRequest{AsOf: time.Now().UTC().Format(time.RFC3339)}); err == nil {
		t.Fatal("expected ASOF_SCAN_LIMIT_EXCEEDED")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.Code != "ASOF_SCAN_LIMIT_EXCEEDED" || ae.HTTPStatus != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 ASOF_SCAN_LIMIT_EXCEEDED, got %v", err)
	}
}
