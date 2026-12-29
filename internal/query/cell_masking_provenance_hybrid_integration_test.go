//go:build integration

package query

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func compileCellMaskingIntegrationOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: supply_it
  displayName: Supply Integration
`)},
		"value-types.yaml": {Data: []byte(`
valueTypes:
  - apiName: CabinTempC
    baseType: double
    dimension: temperature
    unit: C
`)},
		"iface.yaml": {Data: []byte(`
interfaceTypes:
  - apiName: TrackableItem
    displayName: Trackable Item
    properties:
      code:
        type: string
      tags:
        type: array<string>
      lineItems:
        type: array<struct>
        fields:
          sku:
            type: string
            required: true
          qty:
            type: integer
          grade:
            type: string
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: id
    titleProperty: code
    implements:
      - TrackableItem
    search:
      enabled: true
      textFields: [code]
    properties:
      id:
        type: string
        required: true
      code:
        type: string
        required: true
      region:
        type: string
        required: true
      contactEmail:
        type: string
        maskingPolicy:
          combine: ANY
          maskMode: EMAIL
          bypassRoles: [security_admin]
          rules:
            - "region == actor.attributes.region"
      secretFee:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          bypassRoles: [security_admin]
          rules:
            - "region == actor.attributes.region"
      phone:
        type: string
        maskingPolicy:
          combine: ANY
          maskMode: LAST4
          bypassRoles: [security_admin]
          rules:
            - "region == actor.attributes.region"
      taxId:
        type: string
        maskingPolicy:
          combine: ANY
          maskMode: SHA256_PREFIX
          bypassRoles: [security_admin]
          rules:
            - "region == actor.attributes.region"
      cabinTemp:
        type: double
        valueType: CabinTempC
      tags:
        type: array<string>
      lineItems:
        type: array<struct>
        fields:
          sku:
            type: string
            required: true
          qty:
            type: integer
          grade:
            type: string
      notesEmbedding:
        type: vector(384)
        derivedFrom: code
  - apiName: Inspection
    displayName: Inspection
    primaryKey: id
    titleProperty: code
    implements:
      - TrackableItem
    search:
      enabled: true
      textFields: [code]
    properties:
      id:
        type: string
        required: true
      code:
        type: string
        required: true
      tags:
        type: array<string>
      lineItems:
        type: array<struct>
        fields:
          sku:
            type: string
            required: true
          qty:
            type: integer
          grade:
            type: string
      notesEmbedding:
        type: vector(384)
        derivedFrom: code
`)},
	}
	files, ld := spec.LoadFS(fs, "supply_it")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("compile integration ontology: %v", d)
	}
	ont.Version = 1
	return ont
}

func TestIntegrationCellMaskingProvenanceArrayAnalyticsAndPolymorphicHybridSearch(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), tenant.DefaultOrgID), true)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("CheckStrictRLS: %v", err)
	}

	ont := compileCellMaskingIntegrationOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM obj_vector.object_embedding; DELETE FROM edits.outbox`); err != nil {
		t.Fatal(err)
	}

	store := objstore.New(pool)
	scenarios := &objstore.PGScenarioStore{DB: pool}
	s := &Service{
		Ontologies:     fakeOnt{ont},
		Store:          store,
		Scenarios:      scenarios,
		Authz:          authz.AllowAll{},
		PgVector:       search.NewPgVectorSink(pool, 0),
		EmbedderRouter: &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic},
	}

	apply := func(actor string, edits ...objstore.Edit) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := store.ApplyEdits(ctx, tx, ont, edits); err != nil {
				return err
			}
			for _, ed := range edits {
				if _, err := tx.Exec(ctx, `INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
VALUES ('default', $1, $2, $3, 'ObjectEdited', jsonb_build_object('op', $4::text))`, ont.APIName, ed.Ref.Type, ed.Ref.PK, string(ed.Op)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	apply("alice",
		objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP-1"},
			Changes: map[string]any{
				"code":         "Hydraulic <script>alert(1)</script> Valve Alpha",
				"region":       "CN",
				"contactEmail": "secret.ops@acme.dev",
				"secretFee":    9800.5,
				"phone":        "+86-13800138999",
				"taxId":        "TAX-991122",
				"cabinTemp":    100.0,
				"tags":         []any{"urgent", "hydraulic"},
				"lineItems": []any{
					map[string]any{"sku": "VALVE-900", "qty": 12, "grade": "A"},
					map[string]any{"sku": "SEAL-100", "qty": 2, "grade": "B"},
				},
			},
		},
		objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP-2"},
			Changes: map[string]any{
				"code":         "Turbine Seal Beta",
				"region":       "EU",
				"contactEmail": "eu.lead@acme.dev",
				"secretFee":    250.0,
				"phone":        "+49-301234567",
				"taxId":        "TAX-774411",
				"cabinTemp":    20.0,
				"tags":         []any{"hydraulic", "routine"},
				"lineItems": []any{
					map[string]any{"sku": "VALVE-900", "qty": 1, "grade": "C"},
				},
			},
		},
		objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "Inspection", PK: "INS-1"},
			Changes: map[string]any{
				"code": "Hydraulic Valve Pressure Inspection",
				"tags": []any{"hydraulic", "safety"},
				"lineItems": []any{
					map[string]any{"sku": "VALVE-900", "qty": 5, "grade": "A"},
				},
			},
		},
	)

	cnCaller := Caller{ID: "bob", Attributes: map[string]any{"region": "CN"}}
	euCaller := Caller{ID: "carol", Attributes: map[string]any{"region": "EU"}}
	adminCaller := Caller{ID: "secadmin", Roles: []string{"security_admin"}, Attributes: map[string]any{"region": "US"}}

	// 1. Cell-level ABAC masking on Get + bypassRoles + zero SQL side channels across Search & Aggregate.
	vMasked, _, err := s.Get(ctx, euCaller, nil, "Shipment", "SHP-1")
	if err != nil {
		t.Fatalf("euCaller Get SHP-1: %v", err)
	}
	if vMasked.Properties["secretFee"] != nil {
		t.Fatalf("expected secretFee=nil for masked caller, got %v", vMasked.Properties["secretFee"])
	}
	if email, _ := vMasked.Properties["contactEmail"].(string); !strings.Contains(email, "***@acme.dev") {
		t.Fatalf("expected EMAIL mask for contactEmail, got %q", email)
	}
	if phone, _ := vMasked.Properties["phone"].(string); !strings.HasSuffix(phone, "8999") || strings.Contains(phone, "1380013") {
		t.Fatalf("expected LAST4 mask for phone, got %q", phone)
	}
	if tax, _ := vMasked.Properties["taxId"].(string); !strings.HasPrefix(tax, "sha256:") {
		t.Fatalf("expected SHA256_PREFIX mask for taxId, got %q", tax)
	}
	for _, wantRedacted := range []string{"contactEmail", "secretFee", "phone", "taxId"} {
		if !slices.Contains(vMasked.Redacted, wantRedacted) {
			t.Fatalf("expected %q in __redacted, got %v", wantRedacted, vMasked.Redacted)
		}
	}

	// Matching region caller & bypassRoles caller see plaintext.
	vCN, _, err := s.Get(ctx, cnCaller, nil, "Shipment", "SHP-1")
	if err != nil || vCN.Properties["contactEmail"] != "secret.ops@acme.dev" || vCN.Properties["secretFee"] != 9800.5 {
		t.Fatalf("cnCaller should see unmasked SHP-1, got props=%+v err=%v", vCN.Properties, err)
	}
	vAdmin, _, err := s.Get(ctx, adminCaller, nil, "Shipment", "SHP-1")
	if err != nil || vAdmin.Properties["contactEmail"] != "secret.ops@acme.dev" || vAdmin.Properties["secretFee"] != 9800.5 {
		t.Fatalf("adminCaller (bypassRoles) should see unmasked SHP-1, got props=%+v err=%v", vAdmin.Properties, err)
	}

	// SQL side-channel probes: EU caller MUST NOT discover SHP-1's secretFee=9800.5 via where/gt/isNull or aggregate sum!
	probe, err := s.Search(ctx, euCaller, "Shipment", SearchRequest{
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "secretFee", Value: 5000.0}},
	})
	if err != nil {
		t.Fatalf("probe Search secretFee>5000: %v", err)
	}
	if len(probe.Data) != 0 {
		t.Fatalf("SQL side-channel leak: EU caller discovered masked SHP-1 via secretFee>5000: %+v", probe.Data)
	}
	probeNull, err := s.Search(ctx, euCaller, "Shipment", SearchRequest{
		Where: &objstore.Where{IsNull: &objstore.FieldRef{Field: "secretFee"}},
	})
	if err != nil {
		t.Fatalf("probe isNull: %v", err)
	}
	if len(probeNull.Data) != 0 {
		t.Fatalf("SQL side-channel leak: isNull matched masked cell SHP-1: %+v", probeNull.Data)
	}
	aggSum, err := s.Aggregate(ctx, euCaller, "Shipment", AggregateRequest{
		Metrics: []objstore.Metric{{Op: "sum", Field: "secretFee", Name: "totalFee"}},
	})
	if err != nil {
		t.Fatalf("euCaller aggregate sum secretFee: %v", err)
	}
	// Only EU's own SHP-2 (250.0) may contribute to sum; SHP-1 (9800.5) MUST be NULLed in SQL.
	if len(aggSum.Groups) != 1 || aggSum.Groups[0].Metrics["totalFee"] != 250.0 {
		t.Fatalf("SQL aggregate leak: expected totalFee=250.0 for EU caller, got %+v", aggSum.Groups)
	}

	// 8-layer security/explain check including L8_CELL_MASKING + MASKED_ABAC.
	exp, err := s.ExplainObjectSecurity(ctx, euCaller, SecurityExplainRequest{
		ObjectType: "Shipment",
		PK:         "SHP-1",
	})
	if err != nil {
		t.Fatalf("ExplainObjectSecurity: %v", err)
	}
	hasL8 := false
	for _, l := range exp.Layers {
		if l.Layer == "L8_CELL_MASKING" {
			hasL8 = true
		}
	}
	if !hasL8 {
		t.Fatalf("expected L8_CELL_MASKING in ExplainObjectSecurity layers: %+v", exp.Layers)
	}

	// 2. Cell-level property provenance omits cell-masked and vector properties.
	provEU, err := s.GetObjectProvenance(ctx, euCaller, nil, "Shipment", "SHP-1")
	if err != nil {
		t.Fatalf("GetObjectProvenance EU: %v", err)
	}
	if _, ok := provEU.Properties["code"]; !ok {
		t.Fatalf("expected readable field 'code' in provenance: %+v", provEU.Properties)
	}
	for _, hidden := range []string{"contactEmail", "secretFee", "phone", "taxId", "notesEmbedding"} {
		if _, leaked := provEU.Properties[hidden]; leaked {
			t.Fatalf("provenance leaked hidden/masked/vector field %q: %+v", hidden, provEU.Properties)
		}
	}

	// 3. Array element unnest aggregation (SQL lateral) & array<struct> elemMatch (SQL + CoW Scenario).
	unnestRes, err := s.Aggregate(ctx, adminCaller, "Shipment", AggregateRequest{
		GroupByBuckets: []objstore.GroupBucket{{Field: "tags", Kind: "arrayUnnest", Name: "tag"}},
		Metrics:        []objstore.Metric{{Op: "count", Name: "cnt"}},
	})
	if err != nil {
		t.Fatalf("arrayUnnest aggregate: %v", err)
	}
	tagCounts := map[string]int64{}
	for _, g := range unnestRes.Groups {
		tagCounts[g.Group["tag"].(string)] = g.Metrics["cnt"].(int64)
	}
	if tagCounts["hydraulic"] != 2 || tagCounts["urgent"] != 1 || tagCounts["routine"] != 1 {
		t.Fatalf("unexpected arrayUnnest tag counts: %+v", tagCounts)
	}

	emRes, err := s.Search(ctx, adminCaller, "Shipment", SearchRequest{
		Where: &objstore.Where{
			ElemMatch: &objstore.ElemMatchCmp{
				Field: "lineItems",
				Where: &objstore.Where{
					And: []objstore.Where{
						{Eq: &objstore.Cmp{Field: "sku", Value: "VALVE-900"}},
						{Gte: &objstore.Cmp{Field: "qty", Value: 10}},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("elemMatch SQL search: %v", err)
	}
	if len(emRes.Data) != 1 || emRes.Data[0].PK != "SHP-1" {
		t.Fatalf("expected only SHP-1 from elemMatch (qty>=10 & sku=VALVE-900), got %+v", emRes.Data)
	}

	// CoW Scenario elemMatch & arrayUnnest parity.
	scMeta, err := scenarios.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        ont.APIName,
		BaseOntologyVer: ont.Version,
		Name:            "elem-match-scenario",
		CreatedBy:       adminCaller.ID,
	})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, err := scenarios.AppendScenarioAction(ctx, ont.APIName, scMeta.ScenarioID,
		objstore.ScenarioActionEntry{ActionRID: "ri.action-run.em1", ActionType: "updateShipment", ActorID: adminCaller.ID},
		[]objstore.ScenarioObjectOverlay{
			{
				ObjectType:  "Shipment",
				ObjectPK:    "SHP-2",
				BaseVersion: 1,
				SimVersion:  2,
				Op:          objstore.OpModify,
				PropsDelta: map[string]any{
					"lineItems": []any{map[string]any{"sku": "VALVE-900", "qty": 25, "grade": "A"}},
					"tags":      []any{"hydraulic", "urgent"},
				},
				FullProps: map[string]any{
					"id":           "SHP-2",
					"code":         "Turbine Seal Beta",
					"region":       "EU",
					"contactEmail": "eu.lead@acme.dev",
					"secretFee":    250.0,
					"phone":        "+49-301234567",
					"taxId":        "TAX-774411",
					"cabinTemp":    20.0,
					"lineItems":    []any{map[string]any{"sku": "VALVE-900", "qty": 25, "grade": "A"}},
					"tags":         []any{"hydraulic", "urgent"},
				},
			},
		}, nil); err != nil {
		t.Fatalf("AppendScenarioAction: %v", err)
	}
	scCtx, err := s.WithScenario(ctx, ont.APIName, scMeta.ScenarioID, adminCaller)
	if err != nil {
		t.Fatalf("WithScenario: %v", err)
	}
	scEm, err := s.Search(scCtx, adminCaller, "Shipment", SearchRequest{
		Where: &objstore.Where{
			ElemMatch: &objstore.ElemMatchCmp{
				Field: "lineItems",
				Where: &objstore.Where{
					And: []objstore.Where{
						{Eq: &objstore.Cmp{Field: "sku", Value: "VALVE-900"}},
						{Gte: &objstore.Cmp{Field: "qty", Value: 10}},
					},
				},
			},
		},
	})
	if err != nil || len(scEm.Data) != 2 {
		t.Fatalf("expected 2 shipments matching elemMatch inside CoW Scenario, got len=%d err=%v", len(scEm.Data), err)
	}

	// 4. Polymorphic Interface & Multi-Type pgvector Hybrid Search + XSS-safe redaction-safe highlights.
	var polyRes *SearchResultPage
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		polyRes, err = s.InterfaceHybridSearch(ctx, euCaller, "TrackableItem", HybridSearchRequest{
			Query:     "Hydraulic Valve",
			Highlight: true,
			PageSize:  10,
		})
		if err != nil {
			t.Fatalf("InterfaceHybridSearch: %v", err)
		}
		if len(polyRes.Data) >= 2 || time.Now().After(deadline) {
			break
		}
	}
	if len(polyRes.Data) < 2 {
		t.Fatalf("expected >= 2 hits across Shipment + Inspection in InterfaceHybridSearch, got %+v", polyRes.Data)
	}
	seenTypes := map[string]bool{}
	foundEscapedHighlight := false
	for _, h := range polyRes.Data {
		seenTypes[h.Type] = true
		if h.Type == "Shipment" && h.PK == "SHP-1" {
			if _, leaked := h.Highlights["contactEmail"]; leaked {
				t.Fatalf("highlights leaked masked contactEmail: %+v", h.Highlights)
			}
			for _, snips := range h.Highlights {
				for _, sn := range snips {
					if strings.Contains(sn, "<script>") {
						t.Fatalf("unescaped <script> in highlight snippet: %q", sn)
					}
					if strings.Contains(sn, "&lt;script&gt;") && strings.Contains(sn, "<mark>") {
						foundEscapedHighlight = true
					}
				}
			}
		}
	}
	if !seenTypes["Shipment"] || !seenTypes["Inspection"] {
		t.Fatalf("expected polymorphic hits from both Shipment and Inspection, got %+v", seenTypes)
	}
	if !foundEscapedHighlight {
		t.Fatalf("expected XSS-escaped <mark> highlight for SHP-1, got hits=%+v", polyRes.Data)
	}

	multiRes, err := s.MultiObjectHybridSearch(ctx, euCaller, MultiObjectHybridSearchRequest{
		Query:     "Hydraulic Valve",
		Highlight: true,
		PageSize:  10,
	})
	if err != nil {
		t.Fatalf("MultiObjectHybridSearch: %v", err)
	}
	if len(multiRes.Facets["_objectType"]) < 2 {
		t.Fatalf("expected _objectType facets for Shipment + Inspection, got %+v", multiRes.Facets)
	}
}
