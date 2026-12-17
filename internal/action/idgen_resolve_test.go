package action

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func compileIDGenTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: logistics_idgen
  displayName: Logistics IDGen Test
`)},
		"code-rules.yaml": {Data: []byte(`
codeRules:
  - apiName: shipmentCode
    displayName: Shipment Code
    resetPolicy: MONTHLY
    timezone: UTC
    scopeFields: [warehouseId]
    segments:
      - kind: const
        value: "SHP-"
      - kind: field
        field: warehouseId
        upper: true
        default: "HQ"
      - kind: const
        value: "-"
      - kind: date
        format: YYYYMM
      - kind: const
        value: "-"
      - kind: seq
        width: 4
  - apiName: ticketCode
    displayName: Ticket Code
    resetPolicy: NEVER
    segments:
      - kind: const
        value: "TK-"
      - kind: seq
        width: 5
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: shipmentId
    primaryKeyStrategy:
      strategy: codeRule
      codeRule: shipmentCode
    titleProperty: shipmentId
    properties:
      shipmentId: { type: string, required: true, codeRule: shipmentCode }
      warehouseId: { type: string, required: true }
      status: { type: string, required: true }
  - apiName: DispatchNote
    displayName: Dispatch Note
    primaryKey: noteId
    primaryKeyStrategy:
      strategy: uuidv7
    titleProperty: ticketNo
    properties:
      noteId: { type: uuid, required: true }
      ticketNo: { type: string, required: true, unique: true, codeRule: ticketCode }
      shipmentId: { type: string, required: true }
      summary: { type: string, required: true }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: shipmentNotes
    from: { objectType: DispatchNote, apiName: shipment, cardinality: ONE }
    to: { objectType: Shipment, apiName: notes, cardinality: MANY }
    foreignKey:
      on: DispatchNote
      property: shipmentId
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: createShipment
    displayName: Create Shipment
    parameters:
      warehouseId: { type: string, required: true }
    rules:
      - createObject:
          objectType: Shipment
          set:
            warehouseId: "{{warehouseId}}"
            status: PLANNED
  - apiName: createDispatchNote
    displayName: Create Dispatch Note
    parameters:
      shipmentId: { type: string, required: true }
      summary: { type: string, required: true }
    rules:
      - createObject:
          objectType: DispatchNote
          set:
            shipmentId: "{{shipmentId}}"
            summary: "{{summary}}"
`)},
	}
	files, ldiags := spec.LoadFS(fsys, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("load: %v", ldiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile: %v", diags)
	}
	ont.Version = 1
	return ont
}

func TestAutoUUIDv7AndCodeRuleOnBaseline(t *testing.T) {
	ctx := context.Background()
	ont := compileIDGenTestOntology(t)
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	committer := &fakeCommitter{}
	codeStore := idgen.NewMemStore()
	codeEng := idgen.NewEngine(codeStore)

	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    objs,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		CodeGen:    codeEng,
	}
	alice := Actor{ID: "alice", Kind: ActorUser}

	// 1. Create Shipment with codeRule PK (scoped by warehouseId=wh01).
	r1, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createShipment",
		Parameters: map[string]any{"warehouseId": "wh01"},
		Actor:      alice,
	})
	if err != nil {
		t.Fatalf("createShipment: %v", err)
	}
	if len(r1.Edits.Created) != 1 {
		t.Fatalf("expected 1 created shipment, got %+v", r1.Edits.Created)
	}
	shipPK := r1.Edits.Created[0].PK
	if !strings.HasPrefix(shipPK, "SHP-WH01-") || !strings.HasSuffix(shipPK, "-0001") {
		t.Fatalf("unexpected generated shipment PK: %q", shipPK)
	}

	// 2. Create DispatchNote with dual-track UUIDv7 PK + codeRule ticketNo.
	r2, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createDispatchNote",
		Parameters: map[string]any{"shipmentId": shipPK, "summary": "Urgent turbine seal"},
		Actor:      alice,
	})
	if err != nil {
		t.Fatalf("createDispatchNote: %v", err)
	}
	notePK := r2.Edits.Created[0].PK
	u, err := uuid.Parse(notePK)
	if err != nil || u.Version() != 7 {
		t.Fatalf("expected UUIDv7 PK, got %q (err=%v)", notePK, err)
	}
	lastCommit := committer.commits[len(committer.commits)-1]
	if lastCommit.Edits[0].Changes["ticketNo"] != "TK-00001" {
		t.Fatalf("expected generated ticketNo TK-00001, got %+v", lastCommit.Edits[0].Changes)
	}
}

func TestScenarioDraftPlaceholderZeroWatermarkAndCommitPromotionCascade(t *testing.T) {
	ctx := context.Background()
	ont := compileIDGenTestOntology(t)
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	committer := &fakeCommitter{}
	memScen := objstore.NewMemScenarioStore()
	codeStore := idgen.NewMemStore()
	codeEng := idgen.NewEngine(codeStore)

	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    objs,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		Scenarios:  memScen,
		CodeGen:    codeEng,
	}
	alice := Actor{ID: "alice", Kind: ActorUser}

	// 1. Open CoW Scenario.
	sc, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Draft Reallocation"})
	if err != nil {
		t.Fatalf("create scenario: %v", err)
	}

	// 2. Create Shipment inside Scenario -> must get SIM- placeholder & consume ZERO watermark!
	r1, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createShipment",
		Parameters: map[string]any{"warehouseId": "WH02"},
		ScenarioID: sc.ScenarioID,
		Actor:      alice,
	})
	if err != nil {
		t.Fatalf("scenario createShipment: %v", err)
	}
	draftShipPK := r1.Edits.Created[0].PK
	if !idgen.IsDraftPlaceholder(draftShipPK) {
		t.Fatalf("expected SIM- draft placeholder in scenario, got %q", draftShipPK)
	}

	// 3. Create DispatchNote inside Scenario referencing draftShipPK -> ticketNo gets SIM- placeholder too!
	r2, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createDispatchNote",
		Parameters: map[string]any{"shipmentId": draftShipPK, "summary": "Sandbox dispatch"},
		ScenarioID: sc.ScenarioID,
		Actor:      alice,
	})
	if err != nil {
		t.Fatalf("scenario createDispatchNote: %v", err)
	}
	notePK := r2.Edits.Created[0].PK

	// Verify ZERO formal sequence watermarks were consumed during simulation!
	wms, err := codeStore.ListWatermarks(ctx, ont.APIName, "")
	if err != nil {
		t.Fatalf("ListWatermarks: %v", err)
	}
	if len(wms) != 0 {
		t.Fatalf("expected 0 formal sequence watermarks during CoW simulation, got %+v", wms)
	}

	// 4. Commit Scenario -> SIM- codes atomically promoted & FK on DispatchNote cascade-rewritten!
	commitRes, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, alice)
	if err != nil {
		t.Fatalf("CommitScenario: %v", err)
	}
	formalShipPK := commitRes.Commit.PromotedCodes[draftShipPK]
	if !strings.HasPrefix(formalShipPK, "SHP-WH02-") || !strings.HasSuffix(formalShipPK, "-0001") {
		t.Fatalf("expected formal promoted shipment PK, got %q (map=%+v)", formalShipPK, commitRes.Commit.PromotedCodes)
	}

	if len(committer.commits) != 1 {
		t.Fatalf("expected 1 committed batch, got %d", len(committer.commits))
	}
	var shipEdit, noteEdit *objstore.Edit
	for i := range committer.commits[0].Edits {
		ed := &committer.commits[0].Edits[i]
		if ed.Ref.Type == "Shipment" {
			shipEdit = ed
		} else if ed.Ref.Type == "DispatchNote" && ed.Ref.PK == notePK {
			noteEdit = ed
		}
	}
	if shipEdit == nil || shipEdit.Ref.PK != formalShipPK {
		t.Fatalf("expected promoted Shipment %q in committed edits, got %+v", formalShipPK, shipEdit)
	}
	if noteEdit == nil {
		t.Fatalf("committed DispatchNote %q missing from committed edits", notePK)
	}
	if noteEdit.Changes["ticketNo"] != "TK-00001" {
		t.Fatalf("expected promoted ticketNo TK-00001, got %v", noteEdit.Changes["ticketNo"])
	}
	if noteEdit.Changes["shipmentId"] != formalShipPK {
		t.Fatalf("expected FK shipmentId cascade-rewritten to %q, got %v", formalShipPK, noteEdit.Changes["shipmentId"])
	}
}
