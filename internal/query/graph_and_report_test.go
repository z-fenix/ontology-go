package query

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type graphTestStore struct {
	objs  map[objstore.ObjectRef]*objstore.Object
	links map[string][]objstore.ObjectRef // "Type:PK:nav" -> targets
	hist  map[string][]objstore.ObjectSnapshot
}

func (g *graphTestStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := g.objs[r]; ok {
			out[r] = o
		}
	}
	return out, nil
}

func (g *graphTestStore) Search(_ context.Context, _ *spec.CompiledOntology, typ string, _ objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	var out []*objstore.Object
	for ref, o := range g.objs {
		if ref.Type == typ {
			out = append(out, o)
		}
	}
	return out, false, nil
}

func (g *graphTestStore) Links(_ context.Context, _ *spec.CompiledOntology, from objstore.ObjectRef, nav string, _ int) ([]*objstore.Object, error) {
	var out []*objstore.Object
	for _, ref := range g.links[from.Type+":"+from.PK+":"+nav] {
		if o, ok := g.objs[ref]; ok {
			out = append(out, o)
		}
	}
	return out, nil
}

func (g *graphTestStore) Aggregate(_ context.Context, _ *spec.CompiledOntology, typ string, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	groups := map[string]int{}
	for ref, o := range g.objs {
		if ref.Type != typ {
			continue
		}
		key := ""
		if len(q.GroupBy) > 0 {
			if v, ok := o.Props[q.GroupBy[0]]; ok && v != nil {
				key = strings.TrimSpace(v.(string))
			}
		}
		groups[key]++
	}
	var rows []objstore.AggRow
	for k, cnt := range groups {
		row := objstore.AggRow{Metrics: map[string]any{}}
		if len(q.GroupBy) > 0 {
			row.Group = map[string]any{q.GroupBy[0]: k}
		}
		for _, mt := range q.Metrics {
			row.Metrics[objstore.MetricName(mt)] = float64(cnt)
		}
		rows = append(rows, row)
	}
	return rows, false, nil
}

func (g *graphTestStore) ListObjectHistory(_ context.Context, _, typ, pk string, _ int) ([]objstore.ObjectSnapshot, error) {
	return g.hist[typ+":"+pk], nil
}

func (g *graphTestStore) GetObjectAtTimestamp(_ context.Context, _ *spec.CompiledOntology, typ, pk string, asOf time.Time) (*objstore.Object, *objstore.ObjectSnapshot, error) {
	snaps := g.hist[typ+":"+pk]
	var chosen *objstore.ObjectSnapshot
	for i := range snaps {
		if !snaps[i].RecordedAt.After(asOf) {
			s := snaps[i]
			chosen = &s
		}
	}
	if chosen == nil {
		return nil, nil, nil
	}
	return &objstore.Object{
		Ref:     objstore.ObjectRef{Type: typ, PK: pk},
		Version: chosen.Version,
		Props:   chosen.AfterProps,
	}, chosen, nil
}

func buildGraphAndReportTestOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "mro",
		Version: 3,
		ObjectTypes: map[string]*spec.ObjectType{
			"Aircraft": {
				APIName:       "Aircraft",
				PrimaryKey:    "tailNumber",
				TitleProperty: "tailNumber",
				Properties: map[string]*spec.Property{
					"tailNumber": {APIName: "tailNumber", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"status":     {APIName: "status", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"secretNote": {APIName: "secretNote", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensRestricted},
				},
				PropertyOrder: []string{"tailNumber", "status", "secretNote"},
			},
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "workOrderId",
				TitleProperty: "summary",
				Properties: map[string]*spec.Property{
					"workOrderId": {APIName: "workOrderId", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"summary":     {APIName: "summary", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"status":      {APIName: "status", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"cost":        {APIName: "cost", Type: spec.TypeRef{Base: spec.TDouble}, Sensitivity: spec.SensInternal},
				},
				PropertyOrder: []string{"workOrderId", "summary", "status", "cost"},
			},
			"Technician": {
				APIName:       "Technician",
				PrimaryKey:    "techId",
				TitleProperty: "name",
				Properties: map[string]*spec.Property{
					"techId": {APIName: "techId", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"name":   {APIName: "name", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
				},
				PropertyOrder: []string{"techId", "name"},
			},
		},
		LinkTypes: map[string]*spec.LinkType{
			"AircraftWorkOrders": {
				APIName: "AircraftWorkOrders",
				From:    spec.LinkSide{ObjectType: "Aircraft", APIName: "workOrders", Cardinality: spec.CardMany},
				To:      spec.LinkSide{ObjectType: "WorkOrder", APIName: "aircraft", Cardinality: spec.CardOne},
			},
			"WorkOrderTechnician": {
				APIName: "WorkOrderTechnician",
				From:    spec.LinkSide{ObjectType: "WorkOrder", APIName: "assignee", Cardinality: spec.CardOne},
				To:      spec.LinkSide{ObjectType: "Technician", APIName: "workOrders", Cardinality: spec.CardMany},
			},
		},
	}
}

func TestGraphShortestPathPermissionsLimitAndTimeline(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	ont := buildGraphAndReportTestOntology()
	t1 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

	st := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Aircraft", PK: "B-1001"}: {
				Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-1001"}, Version: 2,
				Props: map[string]any{"tailNumber": "B-1001", "status": "ACTIVE", "secretNote": "TOP-SECRET-VALUE"},
			},
			{Type: "WorkOrder", PK: "WO-1"}: {
				Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, Version: 1,
				Props:    map[string]any{"workOrderId": "WO-1", "summary": "Engine Check", "status": "OPEN", "cost": 1200.0},
				Markings: []string{"CLASSIFICATION:SECRET"},
			},
			{Type: "Technician", PK: "TECH-9"}: {
				Ref: objstore.ObjectRef{Type: "Technician", PK: "TECH-9"}, Version: 1,
				Props: map[string]any{"techId": "TECH-9", "name": "Zhang Wei"},
			},
		},
		links: map[string][]objstore.ObjectRef{
			"Aircraft:B-1001:workOrders":   {{Type: "WorkOrder", PK: "WO-1"}},
			"WorkOrder:WO-1:aircraft":      {{Type: "Aircraft", PK: "B-1001"}},
			"WorkOrder:WO-1:assignee":      {{Type: "Technician", PK: "TECH-9"}},
			"Technician:TECH-9:workOrders": {{Type: "WorkOrder", PK: "WO-1"}},
		},
		hist: map[string][]objstore.ObjectSnapshot{
			"Aircraft:B-1001": {
				{ID: 1, Version: 1, Op: "CREATE", Source: "DATASOURCE", Actor: "indexer", AfterProps: map[string]any{"tailNumber": "B-1001", "status": "GROUNDED"}, RecordedAt: t1},
				{ID: 2, Version: 2, Op: "MODIFY", Source: "ACTION", Actor: "alice", ChangedFields: []string{"status"}, AfterProps: map[string]any{"tailNumber": "B-1001", "status": "ACTIVE"}, RecordedAt: t2},
			},
			"Technician:TECH-9": {
				{ID: 3, Version: 1, Op: "CREATE", Source: "DATASOURCE", Actor: "indexer", AfterProps: map[string]any{"techId": "TECH-9", "name": "Zhang Wei"}, RecordedAt: t1.Add(30 * time.Minute)},
			},
		},
	}

	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"ops": spec.SensInternal},
		ObjectSets: NewMemObjectSetStore(),
	}

	// 1. Caller WITH SECRET marking finds the 2-hop path B-1001 -> WO-1 -> TECH-9 (and secretNote is redacted).
	privileged := Caller{ID: "alice", OrgID: "default", Markings: []string{"CLASSIFICATION:SECRET"}}
	res, err := svc.ShortestPath(ctx, privileged, ShortestPathRequest{
		From:    GraphNodeRef{ObjectType: "Aircraft", PK: "B-1001"},
		To:      GraphNodeRef{ObjectType: "Technician", PK: "TECH-9"},
		MaxHops: 4,
	})
	if err != nil {
		t.Fatalf("ShortestPath(privileged): %v", err)
	}
	if !res.Found || res.Hops != 2 || len(res.Path) != 3 || len(res.Edges) != 2 {
		t.Fatalf("expected 2-hop path, got %+v", res)
	}
	if val := res.Path[0].Properties["secretNote"]; val != nil {
		t.Fatalf("restricted property secretNote leaked in shortestPath node: %v", val)
	}
	if !strings.Contains(strings.Join(res.Path[0].Redacted, ","), "secretNote") {
		t.Fatalf("expected secretNote in redacted list, got %v", res.Path[0].Redacted)
	}

	// 2. Caller WITHOUT SECRET marking cannot traverse the protected bridge WorkOrder WO-1.
	basic := Caller{ID: "bob", OrgID: "default"}
	resBasic, err := svc.ShortestPath(ctx, basic, ShortestPathRequest{
		From:    GraphNodeRef{ObjectType: "Aircraft", PK: "B-1001"},
		To:      GraphNodeRef{ObjectType: "Technician", PK: "TECH-9"},
		MaxHops: 4,
	})
	if err != nil {
		t.Fatalf("ShortestPath(basic): %v", err)
	}
	if resBasic.Found {
		t.Fatalf("expected path blocked when bridge object marking is missing, got %+v", resBasic)
	}

	// 3. Hard bounds: maxHops > 5 rejected (400), maxVisited exceeded returns 422.
	if _, err := svc.ShortestPath(ctx, privileged, ShortestPathRequest{
		From:    GraphNodeRef{ObjectType: "Aircraft", PK: "B-1001"},
		To:      GraphNodeRef{ObjectType: "Technician", PK: "TECH-9"},
		MaxHops: 9,
	}); apperr.As(err).HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 for maxHops=9, got %v", err)
	}
	if _, err := svc.ShortestPath(ctx, privileged, ShortestPathRequest{
		From:       GraphNodeRef{ObjectType: "Aircraft", PK: "B-1001"},
		To:         GraphNodeRef{ObjectType: "Technician", PK: "TECH-9"},
		MaxHops:    4,
		MaxVisited: 1,
	}); apperr.As(err).HTTPStatus != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 GRAPH_TRAVERSAL_LIMIT_EXCEEDED, got %v", err)
	}

	// 4. Timeline merges chronologically across visible nodes and skips hidden nodes.
	tl, err := svc.GraphTimeline(ctx, basic, GraphTimelineRequest{
		Nodes: []GraphNodeRef{
			{ObjectType: "Aircraft", PK: "B-1001"},
			{ObjectType: "WorkOrder", PK: "WO-1"}, // hidden from basic
			{ObjectType: "Technician", PK: "TECH-9"},
		},
	})
	if err != nil {
		t.Fatalf("GraphTimeline: %v", err)
	}
	if tl.NodeCount != 2 || len(tl.Events) != 3 {
		t.Fatalf("expected 2 visible nodes and 3 events, got nodeCount=%d events=%d", tl.NodeCount, len(tl.Events))
	}
	if !tl.Events[0].Timestamp.Before(tl.Events[1].Timestamp) || !tl.Events[1].Timestamp.Before(tl.Events[2].Timestamp) {
		t.Fatalf("expected chronological ascending timeline events: %+v", tl.Events)
	}
}

func TestVertexGraphViewAndLiveReportWatermarkedPDFAndAudit(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	ont := buildGraphAndReportTestOntology()
	st := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Aircraft", PK: "B-2001"}: {
				Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-2001"}, Version: 1,
				Props: map[string]any{"tailNumber": "B-2001", "status": "ACTIVE", "secretNote": "DO-NOT-PRINT-THIS-SECRET"},
			},
			{Type: "WorkOrder", PK: "WO-10"}: {
				Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"}, Version: 1,
				Props: map[string]any{"workOrderId": "WO-10", "summary": "航电例行检查", "status": "OPEN", "cost": 3500.5},
			},
		},
	}
	readAudit := &audit.MemoryReadAuditStore{}
	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"ops": spec.SensInternal},
		ObjectSets: NewMemObjectSetStore(),
		Exports:    NewMemExportStore(),
		ReadAudit:  readAudit,
	}

	alice := Caller{ID: "alice", OrgID: "default", Groups: []string{"ops"}}
	bob := Caller{ID: "bob", OrgID: "default", Groups: []string{"ops"}}

	// 1. Vertex Graph View CRUD + ACL sharing.
	gv, err := svc.CreateVertexGraphView(ctx, alice, CreateVertexGraphViewRequest{
		Name:       "机队根因图谱",
		Visibility: SavedVisibilityShared,
		State: map[string]any{
			"nodes": []any{map[string]any{"objectType": "Aircraft", "pk": "B-2001"}},
			"edges": []any{},
		},
		Shares: []VertexGraphViewShare{
			{PrincipalKind: SharePrincipalGroup, PrincipalID: "ops", Role: ShareRoleViewer},
		},
	})
	if err != nil {
		t.Fatalf("CreateVertexGraphView: %v", err)
	}
	gotGV, err := svc.GetVertexGraphView(ctx, bob, gv.ID)
	if err != nil || gotGV.MyRole != ShareRoleViewer {
		t.Fatalf("expected bob VIEWER on graph view, got err=%v gv=%+v", err, gotGV)
	}
	newName := "Unauthorized Rename"
	if _, err := svc.UpdateVertexGraphView(ctx, bob, gv.ID, UpdateVertexGraphViewRequest{Name: &newName}); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for VIEWER editing graph view, got %v", err)
	}

	// 2. Live Report creation with Markdown, KPI, Aggregation, Table (with RESTRICTED field), and Graph Summary.
	rpt, err := svc.CreateLiveReport(ctx, alice, CreateLiveReportRequest{
		Title:       "航空维修运营周报 (MRO Briefing)",
		Description: "实时本体权限裁剪简报",
		Visibility:  SavedVisibilityOrg,
		Sections: []LiveReportSection{
			{ID: "intro", Kind: "markdown", Title: "执行摘要", Markdown: "本报告实时拉取最新在翼机队与工单状态，支持中英文混排输出。"},
			{ID: "kpi1", Kind: "kpi", Title: "在翼飞机数", ObjectType: "Aircraft", Op: "count", Unit: "架"},
			{ID: "agg1", Kind: "aggregation", Title: "工单状态分布", ObjectType: "WorkOrder", GroupBy: "status", Op: "count"},
			{ID: "tbl1", Kind: "table", Title: "飞机与机密字段脱敏核验", ObjectType: "Aircraft", Columns: []string{"tailNumber", "status", "secretNote"}},
			{ID: "gv1", Kind: "graph_summary", Title: "关联图谱快照", GraphViewID: gv.ID},
		},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}

	// 3. Without justification on a report touching RESTRICTED schema -> HTTP 428 EXPORT_JUSTIFICATION_REQUIRED.
	if _, err := svc.ExportLiveReportPDF(ctx, alice, rpt.ID, ""); apperr.As(err).HTTPStatus != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 EXPORT_JUSTIFICATION_REQUIRED without justification, got %v", err)
	}

	// 4. Via HTTP handler with valid justification -> 200 application/pdf, valid %PDF bytes, watermark header, zero secret leak, and audit.read_log entry!
	h := &Handler{
		Service:          svc,
		Ontology:         "mro",
		AllowAnyOntology: true,
		Auth: staticTestAuth{p: auth.Principal{
			ID: "alice", OrgID: "default", Groups: []string{"ops"},
		}},
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/reports/"+rpt.ID+"/export-pdf",
		strings.NewReader(`{"justification":"季度安全审计与管理层周报归档"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 PDF export, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("expected application/pdf, got %q", ct)
	}
	if wm := rec.Header().Get(HeaderExportWatermark); !strings.Contains(wm, "actor=alice") || !strings.Contains(wm, "report="+rpt.ID) {
		t.Fatalf("unexpected watermark header: %q", wm)
	}
	if red := rec.Header().Get(HeaderExportRedacted); !strings.Contains(red, "Aircraft.secretNote") {
		t.Fatalf("expected Aircraft.secretNote in redacted header, got %q", red)
	}
	pdfBytes := rec.Body.Bytes()
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) || len(pdfBytes) < 1000 {
		t.Fatalf("invalid PDF output: len=%d prefix=%q", len(pdfBytes), string(pdfBytes[:min(16, len(pdfBytes))]))
	}
	if bytes.Contains(pdfBytes, []byte("DO-NOT-PRINT-THIS-SECRET")) {
		t.Fatalf("RESTRICTED secretNote value leaked into PDF output")
	}

	// Verify audit.read_log recorded EXPORT_REPORT_PDF under channel=report_pdf.
	evts, err := readAudit.ListReads(ctx, audit.ReadAuditFilter{Operation: "EXPORT_REPORT_PDF", Limit: 10})
	if err != nil || len(evts) != 1 || evts[0].Channel != ReportPDFAuditChannel {
		t.Fatalf("expected 1 report_pdf read audit event, got err=%v evts=%+v", err, evts)
	}
}

type staticTestAuth struct{ p auth.Principal }

func (a staticTestAuth) Authenticate(*http.Request) (auth.Principal, error) { return a.p, nil }

func TestPGGraphViewAndLiveReportTenantRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	svc := &Service{
		Ontologies: quiverTestOntSource{ont: buildGraphAndReportTestOntology()},
		ObjectSets: &PGObjectSetStore{DB: pool},
	}

	alice := Caller{ID: "alice", OrgID: "default", Groups: []string{"ops"}}
	otherOrg := Caller{ID: "dave", OrgID: "org_isolated", Groups: []string{"ops"}}

	gv, err := svc.CreateVertexGraphView(tenant.WithOrg(ctx, "default"), alice, CreateVertexGraphViewRequest{
		Name:       "PG Graph View",
		Visibility: SavedVisibilityOrg,
		State:      map[string]any{"nodes": []any{}},
	})
	if err != nil {
		t.Fatalf("PG CreateVertexGraphView: %v", err)
	}
	t.Cleanup(func() {
		_ = svc.DeleteVertexGraphView(tenant.WithOrg(ctx, "default"), alice, gv.ID)
	})

	rpt, err := svc.CreateLiveReport(tenant.WithOrg(ctx, "default"), alice, CreateLiveReportRequest{
		Title:      "PG Live Report",
		Visibility: SavedVisibilityOrg,
		Sections:   []LiveReportSection{{ID: "s1", Kind: "markdown", Title: "Summary", Markdown: "Hello"}},
	})
	if err != nil {
		t.Fatalf("PG CreateLiveReport: %v", err)
	}
	t.Cleanup(func() {
		_ = svc.DeleteLiveReport(tenant.WithOrg(ctx, "default"), alice, rpt.ID)
	})

	// Same org viewer can read both.
	if _, err := svc.GetVertexGraphView(tenant.WithOrg(ctx, "default"), Caller{ID: "viewer", OrgID: "default"}, gv.ID); err != nil {
		t.Fatalf("same-org graph view read failed: %v", err)
	}
	if _, err := svc.GetLiveReport(tenant.WithOrg(ctx, "default"), Caller{ID: "viewer", OrgID: "default"}, rpt.ID); err != nil {
		t.Fatalf("same-org live report read failed: %v", err)
	}

	// Cross-tenant isolation strictly enforced by PG 19 RLS.
	if _, err := svc.GetVertexGraphView(tenant.WithOrg(ctx, "org_isolated"), otherOrg, gv.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected RLS 404 across orgs for graph view, got %v", err)
	}
	if _, err := svc.GetLiveReport(tenant.WithOrg(ctx, "org_isolated"), otherOrg, rpt.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected RLS 404 across orgs for live report, got %v", err)
	}
}
