package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type graphMemStore struct {
	objs  map[objstore.ObjectRef]*objstore.Object
	links map[string][]*objstore.Object // "<Type>:<PK>:<nav>" -> targets
}

func (g *graphMemStore) GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := g.objs[r]; ok {
			cp := *o
			cpProps := make(map[string]any, len(o.Props))
			for k, v := range o.Props {
				cpProps[k] = v
			}
			cp.Props = cpProps
			out[r] = &cp
		}
	}
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		out = objstore.OverlayGetMany(out, ov, refs)
	}
	return out, nil
}

func (g *graphMemStore) Links(_ context.Context, _ *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int) ([]*objstore.Object, error) {
	key := from.Type + ":" + from.PK + ":" + nav
	list := g.links[key]
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func (g *graphMemStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return nil, false, nil
}

func (g *graphMemStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func TestObjectsContextDeterministicBFSPermissionsAttachmentsLogsAndTokenBudget(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n  actionLogs: true\n")},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Aircraft
    primaryKey: tailNumber
    titleProperty: tailNumber
    authz:
      fgaType: aircraft
    properties:
      tailNumber: { type: string, required: true }
      model: { type: string }
  - apiName: WorkOrder
    primaryKey: workOrderId
    titleProperty: summary
    authz:
      fgaType: work_order
    properties:
      workOrderId: { type: string, required: true }
      summary: { type: string }
      tailNumber: { type: string }
      estimatedCost: { type: decimal, sensitivity: CONFIDENTIAL }
      reportDoc: { type: attachment }
      secretDoc: { type: attachment, sensitivity: CONFIDENTIAL }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: aircraftWorkOrders
    from: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }
    to: { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }
    foreignKey: { on: WorkOrder, property: tailNumber }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: closeWorkOrder
    displayName: Close Work Order
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    rules:
      - modifyObject:
          object: "{{workOrder}}"
          set:
            summary: '"closed"'
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	ont.Version = 4

	ctx := context.Background()
	attStore := attachment.NewMemStore()
	attBlobs := attachment.NewMemBlobStorage("http://s3.local/onto")
	attMgr := &attachment.Manager{
		Store: attStore,
		Blobs: attBlobs,
	}

	// Stage and bind two attachments: reportDoc (PUBLIC/INTERNAL) and secretDoc (CONFIDENTIAL).
	upPub, _, err := (&Service{Ontologies: fixedOntSource{ont}, Attachments: attMgr}).InitiateAttachmentUpload(
		ctx, Caller{ID: "alice", Kind: "USER"}, nil,
		attachment.UploadRequest{Filename: "inspection.txt", ContentType: "text/plain", SizeBytes: 42},
	)
	if err != nil {
		t.Fatal(err)
	}
	upSec, _, err := (&Service{Ontologies: fixedOntSource{ont}, Attachments: attMgr}).InitiateAttachmentUpload(
		ctx, Caller{ID: "alice", Kind: "USER"}, nil,
		attachment.UploadRequest{Filename: "pricing.txt", ContentType: "text/plain", SizeBytes: 24},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := attMgr.BindEdits(ctx, ont, "alice", []objstore.Edit{{
		Op:  objstore.OpCreate,
		Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
		Changes: map[string]any{
			"workOrderId": "WO-1",
			"reportDoc":   upPub.AttachmentID,
			"secretDoc":   upSec.AttachmentID,
		},
	}}); err != nil {
		t.Fatal(err)
	}
	pubRec, _ := attStore.Get(ctx, "mro", upPub.AttachmentID)
	attBlobs.PutBytes(pubRec.S3Key, []byte("Hydraulic actuator seal replaced and pressure tested at 3000 psi."))
	secRec, _ := attStore.Get(ctx, "mro", upSec.AttachmentID)
	attBlobs.PutBytes(secRec.S3Key, []byte("TOP SECRET PRICING 999999 USD"))

	wo1 := &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
		RID:     "ri.wo.WO-1",
		Version: 2,
		Props: map[string]any{
			"workOrderId":   "WO-1",
			"summary":       "Hydraulic leak on bay 2",
			"tailNumber":    "B-1234",
			"estimatedCost": "18500.00",
			"reportDoc":     upPub.AttachmentID,
			"secretDoc":     upSec.AttachmentID,
		},
	}
	acAllowed := &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "B-1234"},
		RID:     "ri.ac.B-1234",
		Version: 1,
		Props:   map[string]any{"tailNumber": "B-1234", "model": "A320neo"},
	}
	acHidden := &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "B-9999"},
		RID:     "ri.ac.B-9999",
		Version: 1,
		Props:   map[string]any{"tailNumber": "B-9999", "model": "ClassifiedJet"},
	}
	logEntry := &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "CloseWorkOrderLog", PK: "ri.run.1"},
		RID:     "ri.log.1",
		Version: 1,
		Props: map[string]any{
			"actionRid":  "ri.run.1",
			"actionType": "closeWorkOrder",
			"status":     "COMMITTED",
			"actorId":    "alice",
			"startedAt":  "2026-12-16T04:00:00Z",
		},
	}

	gstore := &graphMemStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			wo1.Ref:       wo1,
			acAllowed.Ref: acAllowed,
			acHidden.Ref:  acHidden,
		},
		links: map[string][]*objstore.Object{
			"WorkOrder:WO-1:aircraft":               {acAllowed, acHidden},
			"WorkOrder:WO-1:closeWorkOrderLogs":     {logEntry},
			"Aircraft:B-1234:workOrders":            {wo1},
			"Aircraft:B-9999:workOrders":            {wo1},
			"CloseWorkOrderLog:ri.run.1:workOrders": {wo1},
		},
	}

	// Alice can view WO-1 and B-1234, NOT B-9999, and lacks CONFIDENTIAL clearance.
	fga := mapAuthorizer{
		"user:alice|viewer|work_order:WO-1": true,
		"user:alice|viewer|aircraft:B-1234": true,
	}
	clearances, _ := authz.ParseClearances("grp-finance=CONFIDENTIAL")
	scnStore := objstore.NewMemScenarioStore()
	svc := &Service{
		Ontologies:  fixedOntSource{ont},
		Store:       gstore,
		Authz:       fga,
		Clearances:  clearances,
		Attachments: attMgr,
		Scenarios:   scnStore,
	}
	h := &Handler{Service: svc, Ontology: "mro", Auth: auth.HeaderAuthenticator{}}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Full 1-hop context assembly over HTTP:
	//    - Includes WO-1 (hop 0) and B-1234 (hop 1), excludes hidden B-9999
	//    - Redacts estimatedCost & secretDoc (and never leaks secretDoc's excerpt!)
	//    - Extracts reportDoc text excerpt and attaches virtual CloseWorkOrderLog
	reqBody, _ := json.Marshal(map[string]any{
		"seeds":     []any{map[string]any{"type": "WorkOrder", "pk": "WO-1"}},
		"maxHops":   1,
		"maxTokens": 2000,
	})
	httpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objects/context", bytes.NewReader(reqBody))
	httpReq.Header.Set("X-Actor", "alice")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var res ContextResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatal(err)
	}
	if len(res.Nodes) != 2 || res.Nodes[0].PK != "WO-1" || res.Nodes[1].PK != "B-1234" {
		t.Fatalf("nodes = %+v", res.Nodes)
	}
	if len(res.Edges) != 1 || res.Edges[0].Link != "aircraft" || res.Edges[0].To.PK != "B-1234" {
		t.Fatalf("edges = %+v", res.Edges)
	}
	if len(res.Citations) != 2 || res.Citations[0].RID != "ri.wo.WO-1" || res.Citations[1].RID != "ri.ac.B-1234" {
		t.Fatalf("citations = %+v", res.Citations)
	}
	if strings.Contains(res.Markdown, "18500.00") || strings.Contains(res.Markdown, "TOP SECRET PRICING") || strings.Contains(res.Markdown, "ClassifiedJet") {
		t.Fatalf("leaked confidential or unauthorized data in markdown:\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "Hydraulic actuator seal replaced") || !strings.Contains(res.Markdown, "closeWorkOrder") {
		t.Fatalf("expected attachment excerpt and virtual log in markdown:\n%s", res.Markdown)
	}
	if res.UsedTokens <= 0 || res.UsedTokens > res.MaxTokens || res.Truncated {
		t.Errorf("budget stats = used %d / max %d / truncated %v", res.UsedTokens, res.MaxTokens, res.Truncated)
	}

	// 2. Determinism: identical call produces byte-identical JSON & Markdown.
	res2, err := svc.ObjectsContext(ctx, Caller{ID: "alice", Kind: "USER"}, ContextRequest{
		Seeds:     []objstore.ObjectRef{{Type: "WorkOrder", PK: "WO-1"}},
		MaxTokens: 2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Markdown != res.Markdown {
		t.Errorf("non-deterministic markdown output")
	}

	// 3. Tight token budget strictly caps UsedTokens <= MaxTokens and sets Truncated=true.
	tight, err := svc.ObjectsContext(ctx, Caller{ID: "alice", Kind: "USER"}, ContextRequest{
		Seeds:     []objstore.ObjectRef{{Type: "WorkOrder", PK: "WO-1"}},
		MaxTokens: 55,
	})
	if err != nil {
		t.Fatal(err)
	}
	if tight.UsedTokens > 55 || !tight.Truncated {
		t.Fatalf("tight budget not enforced: used=%d max=%d truncated=%v\n%s", tight.UsedTokens, tight.MaxTokens, tight.Truncated, tight.Markdown)
	}

	// 4. Scenario overlay: X-Onto-Scenario sees sandbox property modifications in assembled context!
	scn, err := scnStore.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "mro",
		BaseOntologyVer: 4,
		Name:            "Re-summary",
		Status:          objstore.ScenarioOpen,
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	simEdits := []objstore.Edit{{
		Op:              objstore.OpModify,
		Ref:             wo1.Ref,
		ExpectedVersion: 2,
		Changes:         map[string]any{"summary": "SANDBOX_UPDATED_SUMMARY"},
	}}
	objOvs, linkOvs, _, ferr := objstore.FoldScenarioEdits(ont, nil, simEdits, map[objstore.ObjectRef]*objstore.Object{wo1.Ref: wo1})
	if ferr != nil {
		t.Fatal(ferr)
	}
	if _, err := scnStore.AppendScenarioAction(ctx, "mro", scn.ScenarioID, objstore.ScenarioActionEntry{
		ScenarioID: scn.ScenarioID,
		ActionRID:  "ri.act.1",
		ActionType: "closeWorkOrder",
		ActorID:    "alice",
		Edits:      simEdits,
	}, objOvs, linkOvs); err != nil {
		t.Fatal(err)
	}

	scnReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objects/context", bytes.NewReader(reqBody))
	scnReq.Header.Set("X-Actor", "alice")
	scnReq.Header.Set("X-Onto-Scenario", scn.ScenarioID)
	scnResp, err := http.DefaultClient.Do(scnReq)
	if err != nil {
		t.Fatal(err)
	}
	defer scnResp.Body.Close()
	var scnCtx ContextResult
	_ = json.NewDecoder(scnResp.Body).Decode(&scnCtx)
	if !strings.Contains(scnCtx.Markdown, "SANDBOX_UPDATED_SUMMARY") || !strings.Contains(scnCtx.Markdown, "scenario="+scn.ScenarioID) {
		t.Fatalf("scenario overlay not reflected in objects_context:\n%s", scnCtx.Markdown)
	}
}
