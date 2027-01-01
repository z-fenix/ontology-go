package query

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// LiveReportShare grants one user or group VIEWER, EDITOR, or OWNER access to a LiveReport.
type LiveReportShare = SavedObjectSetShare

// LiveReportParameter declares one strongly-typed runtime input parameter on a LiveReport dossier template.
// Supported kinds: objectRef | objectSet | string | date | timestamp.
type LiveReportParameter struct {
	Name          string `json:"name"`
	Label         string `json:"label,omitempty"`
	Kind          string `json:"kind"` // objectRef | objectSet | string | date | timestamp
	ObjectType    string `json:"objectType,omitempty"`
	InterfaceType string `json:"interfaceType,omitempty"`
	Required      bool   `json:"required,omitempty"`
	DefaultValue  any    `json:"defaultValue,omitempty"`
}

// LiveReportSection declares one declarative section inside an ontology-bound live report.
// Supported kinds: markdown | kpi | aggregation | chart | table | graph_summary | process_summary | timeseries | spatial_map | quiver_card | scenario_summary.
type LiveReportSection struct {
	ID                  string          `json:"id"`
	Kind                string          `json:"kind"` // markdown | kpi | aggregation | chart | table | graph_summary | process_summary | timeseries | spatial_map | quiver_card | scenario_summary
	Title               string          `json:"title"`
	Markdown            string          `json:"markdown,omitempty"`
	ObjectType          string          `json:"objectType,omitempty"`
	ObjectPK            string          `json:"objectPk,omitempty"`
	ObjectRefParam      string          `json:"objectRefParam,omitempty"`
	ObjectSetParam      string          `json:"objectSetParam,omitempty"`
	Where               *objstore.Where `json:"where,omitempty"`
	Op                  string          `json:"op,omitempty"`        // count | sum | avg | min | max | countDistinct | raw | last
	Interval            string          `json:"interval,omitempty"`  // timeseries bucket interval e.g. 5m, 1h, 1d
	ChartType           string          `json:"chartType,omitempty"` // bar | line | pie
	Field               string          `json:"field,omitempty"`
	GeoProperty         string          `json:"geoProperty,omitempty"`
	GroupBy             string          `json:"groupBy,omitempty"`
	Columns             []string        `json:"columns,omitempty"`
	Unit                string          `json:"unit,omitempty"`
	Limit               int             `json:"limit,omitempty"`
	GraphViewID         string          `json:"graphViewId,omitempty"`
	QuiverBoardID       string          `json:"quiverBoardId,omitempty"`
	QuiverCardID        string          `json:"quiverCardId,omitempty"`
	ScenarioID          string          `json:"scenarioId,omitempty"`
	ScenarioParam       string          `json:"scenarioParam,omitempty"`
	StateProperty       string          `json:"stateProperty,omitempty"`
	SLAThresholdSeconds int64           `json:"slaThresholdSeconds,omitempty"`
	WindowDays          int             `json:"windowDays,omitempty"`
}

// LiveReport is a persisted, shareable, ontology-bound live briefing document or dossier template.
// Sections store declarative queries only — rendering or exporting PDF always evaluates live
// under the requesting caller's OpenFGA, Restricted View, clearance, and CBAC Marking rules.
type LiveReport struct {
	ID          string                `json:"reportId"`
	OrgID       string                `json:"orgId,omitempty"`
	Ontology    string                `json:"ontology"`
	Title       string                `json:"title"`
	Description string                `json:"description,omitempty"`
	Tags        []string              `json:"tags"`
	Visibility  string                `json:"visibility"` // PRIVATE | SHARED | ORG
	Parameters  []LiveReportParameter `json:"parameters,omitempty"`
	Sections    []LiveReportSection   `json:"sections"`
	CreatedBy   string                `json:"createdBy"`
	UpdatedBy   string                `json:"updatedBy,omitempty"`
	CreatedAt   time.Time             `json:"createdAt"`
	UpdatedAt   time.Time             `json:"updatedAt"`
	MyRole      string                `json:"myRole,omitempty"`
	Shares      []LiveReportShare     `json:"shares,omitempty"`
}

// CreateLiveReportRequest creates a persisted live report.
type CreateLiveReportRequest struct {
	Title       string                `json:"title"`
	Description string                `json:"description,omitempty"`
	Tags        []string              `json:"tags,omitempty"`
	Visibility  string                `json:"visibility,omitempty"`
	Parameters  []LiveReportParameter `json:"parameters,omitempty"`
	Sections    []LiveReportSection   `json:"sections"`
	Shares      []LiveReportShare     `json:"shares,omitempty"`
}

// UpdateLiveReportRequest updates an existing live report.
type UpdateLiveReportRequest struct {
	Title       *string                `json:"title,omitempty"`
	Description *string                `json:"description,omitempty"`
	Tags        *[]string              `json:"tags,omitempty"`
	Visibility  *string                `json:"visibility,omitempty"`
	Parameters  *[]LiveReportParameter `json:"parameters,omitempty"`
	Sections    *[]LiveReportSection   `json:"sections,omitempty"`
}

// LiveReportFilter filters visible live reports.
type LiveReportFilter struct {
	Search     string
	Visibility string
}

// EvaluatedReportBucket is one aggregation bucket inside an evaluated report section.
type EvaluatedReportBucket struct {
	Key   string  `json:"key"`
	Value float64 `json:"value"`
}

// EvaluatedProcessEdge summarizes one high-impact state-machine transition inside a process_summary section.
type EvaluatedProcessEdge struct {
	From            string  `json:"from"`
	To              string  `json:"to"`
	TransitionCount int     `json:"transitionCount"`
	AvgSeconds      float64 `json:"avgSeconds"`
	P90Seconds      float64 `json:"p90Seconds"`
	SLABreachCount  int     `json:"slaBreachCount"`
}

// EvaluatedProcessSummary carries live process-mining bottleneck metrics for a process_summary section.
type EvaluatedProcessSummary struct {
	ObjectType      string                 `json:"objectType"`
	StateProperty   string                 `json:"stateProperty"`
	TotalCases      int                    `json:"totalCases"`
	SLABreachCases  int                    `json:"slaBreachCases"`
	AvgCycleSeconds float64                `json:"avgCycleSeconds"`
	Bottlenecks     []EvaluatedProcessEdge `json:"bottlenecks,omitempty"`
}

// EvaluatedTimeSeriesStats summarizes telemetry values for a timeseries report section.
type EvaluatedTimeSeriesStats struct {
	Count  int     `json:"count"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Avg    float64 `json:"avg"`
	Latest float64 `json:"latest"`
}

// EvaluatedSpatialFeature represents one caller-visible geospatial point/centroid in a spatial_map section.
type EvaluatedSpatialFeature struct {
	PK      string  `json:"pk"`
	Title   string  `json:"title,omitempty"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	GeoType string  `json:"geoType,omitempty"`
}

// EvaluatedQuiverCardSummary captures the live evaluated output of a Quiver board card embedded in a report.
type EvaluatedQuiverCardSummary struct {
	BoardID     string                  `json:"boardId"`
	BoardName   string                  `json:"boardName,omitempty"`
	CardID      string                  `json:"cardId"`
	CardTitle   string                  `json:"cardTitle,omitempty"`
	CardKind    string                  `json:"cardKind,omitempty"`
	ObjectType  string                  `json:"objectType,omitempty"`
	MetricValue *float64                `json:"metricValue,omitempty"`
	Unit        string                  `json:"unit,omitempty"`
	Buckets     []EvaluatedReportBucket `json:"buckets,omitempty"`
}

// EvaluatedScenarioChange describes one caller-visible CoW overlay delta row inside a scenario_summary section.
type EvaluatedScenarioChange struct {
	ObjectType    string   `json:"objectType"`
	PK            string   `json:"pk"`
	Op            string   `json:"op"` // CREATE | MODIFY | DELETE
	ChangedFields []string `json:"changedFields,omitempty"`
}

// EvaluatedScenarioSummary captures live caller-trimmed CoW Scenario changes inside a report.
type EvaluatedScenarioSummary struct {
	ScenarioID    string                    `json:"scenarioId"`
	Title         string                    `json:"title,omitempty"`
	Status        string                    `json:"status,omitempty"`
	CreatedCount  int                       `json:"createdCount"`
	ModifiedCount int                       `json:"modifiedCount"`
	DeletedCount  int                       `json:"deletedCount"`
	TypeCounts    map[string]int            `json:"typeCounts,omitempty"`
	SampleChanges []EvaluatedScenarioChange `json:"sampleChanges,omitempty"`
}

// EvaluatedReportSection is the live security-trimmed evaluation output of one LiveReportSection.
type EvaluatedReportSection struct {
	ID               string                      `json:"id"`
	Kind             string                      `json:"kind"`
	Title            string                      `json:"title"`
	Markdown         string                      `json:"markdown,omitempty"`
	ObjectType       string                      `json:"objectType,omitempty"`
	ChartType        string                      `json:"chartType,omitempty"`
	MetricValue      *float64                    `json:"metricValue,omitempty"`
	Unit             string                      `json:"unit,omitempty"`
	Buckets          []EvaluatedReportBucket     `json:"buckets,omitempty"`
	Columns          []string                    `json:"columns,omitempty"`
	Rows             []map[string]any            `json:"rows,omitempty"`
	RowCount         int                         `json:"rowCount,omitempty"`
	GraphViewName    string                      `json:"graphViewName,omitempty"`
	GraphNodeCount   int                         `json:"graphNodeCount,omitempty"`
	GraphEdgeCount   int                         `json:"graphEdgeCount,omitempty"`
	ProcessSummary   *EvaluatedProcessSummary    `json:"processSummary,omitempty"`
	TimeSeriesPoints []TimeSeriesPoint           `json:"timeseriesPoints,omitempty"`
	TimeSeriesStats  *EvaluatedTimeSeriesStats   `json:"timeseriesStats,omitempty"`
	SpatialFeatures  []EvaluatedSpatialFeature   `json:"spatialFeatures,omitempty"`
	QuiverCard       *EvaluatedQuiverCardSummary `json:"quiverCard,omitempty"`
	ScenarioSummary  *EvaluatedScenarioSummary   `json:"scenarioSummary,omitempty"`
	RedactedColumns  []string                    `json:"redactedColumns,omitempty"`
	MarkingsSeen     []string                    `json:"markingsSeen,omitempty"`
	Error            string                      `json:"error,omitempty"`
}

// EvaluatedLiveReport is returned by POST /api/v1/ontologies/{ont}/reports/{reportId}/render.
type EvaluatedLiveReport struct {
	ReportID        string         `json:"reportId"`
	Ontology        string         `json:"ontology"`
	OntologyVersion int64          `json:"ontologyVersion"`
	Title           string         `json:"title"`
	Description     string         `json:"description,omitempty"`
	Actor           string         `json:"actor"`
	OrgID           string         `json:"orgId"`
	Branch          string         `json:"branch"`
	ScenarioID      string         `json:"scenarioId,omitempty"`
	EvaluatedAt     time.Time      `json:"evaluatedAt"`
	ParametersUsed  map[string]any `json:"parametersUsed,omitempty"`
	// Preview marks a report rendered without the required parameters listed in MissingParameters. Their placeholders
	// stay in the texts.
	Preview           bool                     `json:"preview,omitempty"`
	MissingParameters []string                 `json:"missingParameters,omitempty"`
	TotalRows         int                      `json:"totalRows"`
	Sensitivity       string                   `json:"sensitivity"`
	RedactedColumns   []string                 `json:"redactedColumns"`
	MarkingsSeen      []string                 `json:"markingsSeen"`
	SamplePKs         []string                 `json:"samplePks,omitempty"`
	Sections          []EvaluatedReportSection `json:"sections"`
}

// LiveReportStore persists live reports and their share ACL entries.
type LiveReportStore interface {
	CreateLiveReport(ctx context.Context, rec LiveReport, shares []LiveReportShare) error
	GetLiveReport(ctx context.Context, ontology, id string) (*LiveReport, []LiveReportShare, error)
	ListLiveReports(ctx context.Context, ontology string) ([]LiveReport, map[string][]LiveReportShare, error)
	UpdateLiveReport(ctx context.Context, rec LiveReport) error
	// DeleteLiveReport returns the object storage keys of the snapshots that were deleted with the report.
	DeleteLiveReport(ctx context.Context, ontology, id string) ([]string, error)
	ReplaceLiveReportShares(ctx context.Context, ontology, id string, shares []LiveReportShare) error
}

func newLiveReportID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "rpt_" + hex.EncodeToString(b[:])
}

func (s *Service) liveReportStore() LiveReportStore {
	if st, ok := s.objectSetStore().(LiveReportStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

func (s *Service) effectiveReportRole(rec *LiveReport, shares []LiveReportShare, c Caller) string {
	if rec == nil {
		return ""
	}
	if c.ID != "" && (rec.CreatedBy == c.ID || s.isSavedSetAdmin(c)) {
		return ShareRoleOwner
	}
	best := s.auditorRole(c)
	for _, sh := range shares {
		matched := false
		switch sh.PrincipalKind {
		case SharePrincipalUser:
			matched = c.ID != "" && sh.PrincipalID == c.ID
		case SharePrincipalGroup:
			matched = slices.Contains(c.Groups, sh.PrincipalID)
		}
		if matched && roleRank(sh.Role) > roleRank(best) {
			best = sh.Role
		}
	}
	if best != "" {
		return best
	}
	if rec.Visibility == SavedVisibilityOrg {
		return ShareRoleViewer
	}
	return ""
}

var (
	reReportParamName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)
	reReportParamExpr = regexp.MustCompile(`\{\{\s*params\.([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*))?\s*\}\}`)
)

func normalizeReportParameters(params []LiveReportParameter) ([]LiveReportParameter, error) {
	if len(params) == 0 {
		return []LiveReportParameter{}, nil
	}
	out := make([]LiveReportParameter, 0, len(params))
	seen := map[string]bool{}
	for _, p := range params {
		name := strings.TrimSpace(p.Name)
		if !reReportParamName.MatchString(name) {
			return nil, apperr.BadRequest("INVALID_REPORT", "invalid parameter name %q", p.Name)
		}
		if seen[name] {
			return nil, apperr.BadRequest("INVALID_REPORT", "duplicate parameter name %q", name)
		}
		seen[name] = true
		kind := strings.TrimSpace(p.Kind)
		switch kind {
		case "objectRef", "objectSet":
			if strings.TrimSpace(p.ObjectType) == "" && strings.TrimSpace(p.InterfaceType) == "" {
				return nil, apperr.BadRequest("INVALID_REPORT", "parameter %q of kind %s requires objectType or interfaceType", name, kind)
			}
		case "string", "date", "timestamp":
		default:
			return nil, apperr.BadRequest("INVALID_REPORT", "parameter %q has invalid kind %q", name, p.Kind)
		}
		p.Name = name
		p.Label = strings.TrimSpace(p.Label)
		p.Kind = kind
		p.ObjectType = strings.TrimSpace(p.ObjectType)
		p.InterfaceType = strings.TrimSpace(p.InterfaceType)
		out = append(out, p)
	}
	return out, nil
}

func normalizeReportSections(sections []LiveReportSection) ([]LiveReportSection, error) {
	if len(sections) == 0 {
		return []LiveReportSection{}, nil
	}
	out := make([]LiveReportSection, 0, len(sections))
	seen := map[string]bool{}
	for i, sec := range sections {
		id := strings.TrimSpace(sec.ID)
		if id == "" {
			id = fmt.Sprintf("sec_%d", i+1)
		}
		if seen[id] {
			return nil, apperr.BadRequest("INVALID_REPORT", "duplicate section id %q", id)
		}
		seen[id] = true
		kind := strings.TrimSpace(sec.Kind)
		switch kind {
		case "markdown", "kpi", "aggregation", "chart", "table", "graph_summary", "process_summary",
			"timeseries", "spatial_map", "quiver_card", "scenario_summary":
		default:
			return nil, apperr.BadRequest("INVALID_REPORT", "section %q has invalid kind %q", id, sec.Kind)
		}
		if kind == "chart" {
			ct := strings.ToLower(strings.TrimSpace(sec.ChartType))
			if ct == "" {
				ct = "bar"
			}
			if ct != "bar" && ct != "line" && ct != "pie" {
				return nil, apperr.BadRequest("INVALID_REPORT", "chart section %q has invalid chartType %q (expected bar, line, or pie)", id, sec.ChartType)
			}
			sec.ChartType = ct
		}
		sec.ID = id
		sec.Kind = kind
		sec.Title = strings.TrimSpace(sec.Title)
		if sec.Limit < 0 {
			sec.Limit = 0
		}
		if sec.Limit > 200 {
			sec.Limit = 200
		}
		out = append(out, sec)
	}
	return out, nil
}

// ---------- In-memory LiveReportStore on MemObjectSetStore ----------

func (m *MemObjectSetStore) ensureReportMaps() {
	if m.reports == nil {
		m.reports = map[string]LiveReport{}
	}
	if m.reportShares == nil {
		m.reportShares = map[string][]LiveReportShare{}
	}
}

func (m *MemObjectSetStore) CreateLiveReport(ctx context.Context, rec LiveReport, shares []LiveReportShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	m.reports[k] = rec
	m.reportShares[k] = append([]LiveReportShare(nil), shares...)
	return nil
}

func (m *MemObjectSetStore) GetLiveReport(ctx context.Context, ontology, id string) (*LiveReport, []LiveReportShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	rec, ok := m.reports[k]
	if !ok {
		return nil, nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	cp := rec
	return &cp, append([]LiveReportShare(nil), m.reportShares[k]...), nil
}

func (m *MemObjectSetStore) ListLiveReports(ctx context.Context, ontology string) ([]LiveReport, map[string][]LiveReportShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var out []LiveReport
	sharesMap := map[string][]LiveReportShare{}
	for k, rec := range m.reports {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		out = append(out, rec)
		sharesMap[rec.ID] = append([]LiveReportShare(nil), m.reportShares[k]...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, sharesMap, nil
}

func (m *MemObjectSetStore) UpdateLiveReport(ctx context.Context, rec LiveReport) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	if _, ok := m.reports[k]; !ok {
		return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", rec.ID)
	}
	m.reports[k] = rec
	return nil
}

func (m *MemObjectSetStore) DeleteLiveReport(ctx context.Context, ontology, id string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.reports[k]; !ok {
		return nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	delete(m.reports, k)
	delete(m.reportShares, k)
	return m.snapshotKeys(ctx, ontology, id, "", true), nil
}

func (m *MemObjectSetStore) ReplaceLiveReportShares(ctx context.Context, ontology, id string, shares []LiveReportShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.reports[k]; !ok {
		return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	m.reportShares[k] = append([]LiveReportShare(nil), shares...)
	return nil
}

// ---------- PostgreSQL 19 strict-RLS LiveReportStore on PGObjectSetStore ----------

func (p *PGObjectSetStore) CreateLiveReport(ctx context.Context, rec LiveReport, shares []LiveReportShare) error {
	secRaw, err := json.Marshal(rec.Sections)
	if err != nil {
		return err
	}
	paramRaw, err := json.Marshal(rec.Parameters)
	if err != nil {
		return err
	}
	if len(paramRaw) == 0 || string(paramRaw) == "null" {
		paramRaw = []byte("[]")
	}
	orgID := tenant.OrgFrom(ctx)
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `
INSERT INTO query.live_report
  (id, org_id, ontology, title, description, tags, visibility, parameters_json, sections_json, created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10, $11, $12, $13)`,
			rec.ID, orgID, rec.Ontology, rec.Title, rec.Description, tags,
			rec.Visibility, string(paramRaw), string(secRaw), rec.CreatedBy, rec.UpdatedBy, rec.CreatedAt, rec.UpdatedAt)
		if err != nil {
			return err
		}
		for _, sh := range shares {
			_, err := db.Exec(ctx, `
INSERT INTO query.live_report_share (report_id, org_id, principal_kind, principal_id, role, granted_by)
VALUES ($1, $2, $3, $4, $5, $6)`,
				rec.ID, orgID, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *PGObjectSetStore) GetLiveReport(ctx context.Context, ontology, id string) (*LiveReport, []LiveReportShare, error) {
	var rec LiveReport
	var shares []LiveReportShare
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		var paramRaw, secRaw []byte
		err := db.QueryRow(ctx, `
SELECT id, org_id, ontology, title, description, tags, visibility, parameters_json, sections_json, created_by, updated_by, created_at, updated_at
FROM query.live_report
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id).Scan(
			&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Title, &rec.Description, &rec.Tags,
			&rec.Visibility, &paramRaw, &secRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
		}
		if err != nil {
			return err
		}
		if rec.Tags == nil {
			rec.Tags = []string{}
		}
		rec.Parameters = []LiveReportParameter{}
		if len(paramRaw) > 0 {
			_ = json.Unmarshal(paramRaw, &rec.Parameters)
		}
		rec.Sections = []LiveReportSection{}
		if len(secRaw) > 0 {
			_ = json.Unmarshal(secRaw, &rec.Sections)
		}
		rows, err := db.Query(ctx, `
SELECT principal_kind, principal_id, role, granted_by, created_at
FROM query.live_report_share
WHERE org_id = $1 AND report_id = $2
ORDER BY principal_kind, principal_id`, orgID, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sh LiveReportShare
			if err := rows.Scan(&sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			shares = append(shares, sh)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	return &rec, shares, nil
}

func (p *PGObjectSetStore) ListLiveReports(ctx context.Context, ontology string) ([]LiveReport, map[string][]LiveReportShare, error) {
	var out []LiveReport
	sharesMap := map[string][]LiveReportShare{}
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, title, description, tags, visibility, parameters_json, sections_json, created_by, updated_by, created_at, updated_at
FROM query.live_report
WHERE org_id = $1 AND ontology = $2
ORDER BY updated_at DESC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rec LiveReport
			var paramRaw, secRaw []byte
			if err := rows.Scan(&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Title, &rec.Description, &rec.Tags,
				&rec.Visibility, &paramRaw, &secRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
				return err
			}
			if rec.Tags == nil {
				rec.Tags = []string{}
			}
			rec.Parameters = []LiveReportParameter{}
			if len(paramRaw) > 0 {
				_ = json.Unmarshal(paramRaw, &rec.Parameters)
			}
			rec.Sections = []LiveReportSection{}
			if len(secRaw) > 0 {
				_ = json.Unmarshal(secRaw, &rec.Sections)
			}
			out = append(out, rec)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		srows, err := db.Query(ctx, `
SELECT s.report_id, s.principal_kind, s.principal_id, s.role, s.granted_by, s.created_at
FROM query.live_report_share s
JOIN query.live_report r ON r.id = s.report_id AND r.org_id = s.org_id
WHERE s.org_id = $1 AND r.ontology = $2
ORDER BY s.report_id, s.principal_kind, s.principal_id`, orgID, ontology)
		if err != nil {
			return err
		}
		defer srows.Close()
		for srows.Next() {
			var rid string
			var sh LiveReportShare
			if err := srows.Scan(&rid, &sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			sharesMap[rid] = append(sharesMap[rid], sh)
		}
		return srows.Err()
	})
	return out, sharesMap, err
}

func (p *PGObjectSetStore) UpdateLiveReport(ctx context.Context, rec LiveReport) error {
	secRaw, err := json.Marshal(rec.Sections)
	if err != nil {
		return err
	}
	paramRaw, err := json.Marshal(rec.Parameters)
	if err != nil {
		return err
	}
	if len(paramRaw) == 0 || string(paramRaw) == "null" {
		paramRaw = []byte("[]")
	}
	orgID := tenant.OrgFrom(ctx)
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
UPDATE query.live_report
SET title = $4, description = $5, tags = $6, visibility = $7, parameters_json = $8::jsonb, sections_json = $9::jsonb, updated_by = $10, updated_at = $11
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, rec.Ontology, rec.ID, rec.Title, rec.Description, tags,
			rec.Visibility, string(paramRaw), string(secRaw), rec.UpdatedBy, rec.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", rec.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteLiveReport(ctx context.Context, ontology, id string) ([]string, error) {
	orgID := tenant.OrgFrom(ctx)
	var keys []string
	err := p.withTx(ctx, false, func(db objstore.DB) error {
		// The lock keeps others from adding a snapshot between the two deletions.
		tag, err := db.Exec(ctx, `
SELECT 1 FROM query.live_report
WHERE org_id = $1 AND ontology = $2 AND id = $3 FOR UPDATE`, orgID, ontology, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
		}
		if keys, err = snapshotKeys(ctx, db, `
DELETE FROM query.live_report_snapshot
WHERE org_id = $1 AND ontology = $2 AND report_id = $3
RETURNING s3_key`, orgID, ontology, id); err != nil {
			return err
		}
		_, err = db.Exec(ctx, `
DELETE FROM query.live_report
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		return err
	})
	return keys, err
}

func (p *PGObjectSetStore) ReplaceLiveReportShares(ctx context.Context, ontology, id string, shares []LiveReportShare) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		var exists bool
		if err := db.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM query.live_report WHERE org_id = $1 AND ontology = $2 AND id = $3)`,
			orgID, ontology, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
		}
		if _, err := db.Exec(ctx, `DELETE FROM query.live_report_share WHERE org_id = $1 AND report_id = $2`, orgID, id); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.live_report_share (report_id, org_id, principal_kind, principal_id, role, granted_by)
VALUES ($1, $2, $3, $4, $5, $6)`,
				id, orgID, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---------- Service Methods for LiveReport CRUD & Live Evaluation ----------

func (s *Service) CreateLiveReport(ctx context.Context, c Caller, req CreateLiveReportRequest) (*LiveReport, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, apperr.BadRequest("INVALID_REPORT", "report title is required")
	}
	params, err := normalizeReportParameters(req.Parameters)
	if err != nil {
		return nil, err
	}
	if err := s.checkReportDefaults(ctx, c, ont, params); err != nil {
		return nil, err
	}
	sections, err := normalizeReportSections(req.Sections)
	if err != nil {
		return nil, err
	}
	shares, err := normalizeShares(req.Shares, c.ID)
	if err != nil {
		return nil, err
	}
	vis, err := normalizeVisibility(req.Visibility, len(shares) > 0)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	rec := LiveReport{
		ID:          newLiveReportID(),
		OrgID:       tenant.OrgFrom(ctx),
		Ontology:    ont.APIName,
		Title:       title,
		Description: strings.TrimSpace(req.Description),
		Tags:        dedupeStrings(req.Tags),
		Visibility:  vis,
		Parameters:  params,
		Sections:    sections,
		CreatedBy:   c.ID,
		UpdatedBy:   c.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
		MyRole:      ShareRoleOwner,
		Shares:      shares,
	}
	if err := s.liveReportStore().CreateLiveReport(ctx, rec, shares); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Service) evalReportCompass(ctx context.Context, c Caller, ont string, rec *LiveReport) (compassguard.Decision, error) {
	if s.Compass == nil || rec == nil || strings.EqualFold(c.Kind, "SERVICE") {
		return compassguard.Decision{Allowed: true}, nil
	}
	return s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindLiveReport, ont, rec.ID, rec.Title)
}

func (s *Service) ListLiveReports(ctx context.Context, c Caller, f LiveReportFilter) ([]LiveReport, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	all, sharesByID, err := s.liveReportStore().ListLiveReports(ctx, ont.APIName)
	if err != nil {
		return nil, err
	}
	var snap *compassguard.Snapshot
	if s.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") {
		snap, _ = s.Compass.LoadSnapshot(ctx, compassguard.KindLiveReport)
	}
	subj := s.compassSubject(c)
	q := strings.ToLower(strings.TrimSpace(f.Search))
	visFilter := strings.ToUpper(strings.TrimSpace(f.Visibility))
	out := make([]LiveReport, 0, len(all))
	for _, rec := range all {
		shares := sharesByID[rec.ID]
		role := s.effectiveReportRole(&rec, shares, c)
		if snap != nil {
			dec := snap.Evaluate(subj, compassguard.KindLiveReport, ont.APIName, rec.ID, rec.Title)
			if !dec.Allowed {
				continue
			}
			role = compassguard.MaxRole(role, dec.GrantedRole)
		}
		if role == "" {
			continue
		}
		if visFilter != "" && rec.Visibility != visFilter {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(rec.Title), q) && !strings.Contains(strings.ToLower(rec.Description), q) {
			continue
		}
		rec.MyRole = role
		if s.seesShares(role, c) {
			rec.Shares = shares
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *Service) GetLiveReport(ctx context.Context, c Caller, id string) (*LiveReport, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.liveReportStore().GetLiveReport(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalReportCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveReportRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	rec.MyRole = role
	if s.seesShares(role, c) {
		rec.Shares = shares
	}
	return rec, nil
}

func (s *Service) UpdateLiveReport(ctx context.Context, c Caller, id string, req UpdateLiveReportRequest) (*LiveReport, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.liveReportStore().GetLiveReport(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalReportCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveReportRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleEditor) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "editing live report %q requires EDITOR or OWNER role", id)
	}
	if req.Title != nil {
		n := strings.TrimSpace(*req.Title)
		if n == "" {
			return nil, apperr.BadRequest("INVALID_REPORT", "report title cannot be empty")
		}
		rec.Title = n
	}
	if req.Description != nil {
		rec.Description = strings.TrimSpace(*req.Description)
	}
	if req.Tags != nil {
		rec.Tags = dedupeStrings(*req.Tags)
	}
	if req.Visibility != nil {
		if roleRank(role) < roleRank(ShareRoleOwner) {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "changing visibility of live report %q requires OWNER role", id)
		}
		vis, err := normalizeVisibility(*req.Visibility, len(shares) > 0)
		if err != nil {
			return nil, err
		}
		rec.Visibility = vis
	}
	if req.Parameters != nil {
		params, err := normalizeReportParameters(*req.Parameters)
		if err != nil {
			return nil, err
		}
		if err := s.checkReportDefaults(ctx, c, ont, params); err != nil {
			return nil, err
		}
		rec.Parameters = params
	}
	if req.Sections != nil {
		secs, err := normalizeReportSections(*req.Sections)
		if err != nil {
			return nil, err
		}
		rec.Sections = secs
	}
	rec.UpdatedBy = c.ID
	rec.UpdatedAt = time.Now().UTC()
	if err := s.liveReportStore().UpdateLiveReport(ctx, *rec); err != nil {
		return nil, err
	}
	rec.MyRole = role
	if s.seesShares(role, c) {
		rec.Shares = shares
	}
	return rec, nil
}

func (s *Service) DeleteLiveReport(ctx context.Context, c Caller, id string) error {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return err
	}
	rec, shares, err := s.liveReportStore().GetLiveReport(ctx, ont.APIName, id)
	if err != nil {
		return err
	}
	dec, err := s.evalReportCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveReportRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "deleting live report %q requires OWNER role", id)
	}
	return s.deleteWithSnapshotFiles(ctx, ont.APIName, id, "", func() ([]string, error) {
		return s.liveReportStore().DeleteLiveReport(ctx, ont.APIName, id)
	})
}

func (s *Service) ListLiveReportShares(ctx context.Context, c Caller, id string) ([]LiveReportShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.liveReportStore().GetLiveReport(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalReportCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveReportRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	if !s.seesShares(role, c) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "viewing shares of live report %q requires OWNER role", id)
	}
	if shares == nil {
		shares = []LiveReportShare{}
	}
	return shares, nil
}

func (s *Service) ReplaceLiveReportShares(ctx context.Context, c Caller, id string, in []LiveReportShare, visibility string) ([]LiveReportShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, existing, err := s.liveReportStore().GetLiveReport(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalReportCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveReportRole(rec, existing, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "managing shares of live report %q requires OWNER role", id)
	}
	shares, err := normalizeShares(in, c.ID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(visibility) != "" {
		vis, err := normalizeVisibility(visibility, len(shares) > 0)
		if err != nil {
			return nil, err
		}
		rec.Visibility = vis
		rec.UpdatedBy = c.ID
		rec.UpdatedAt = time.Now().UTC()
		if err := s.liveReportStore().UpdateLiveReport(ctx, *rec); err != nil {
			return nil, err
		}
	}
	if err := s.liveReportStore().ReplaceLiveReportShares(ctx, ont.APIName, id, shares); err != nil {
		return nil, err
	}
	return shares, nil
}

func metricFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

// reportParamValues picks the value of each declared parameter: the given one or the default. missing names the required
// parameters that have none.
func reportParamValues(defs []LiveReportParameter, given map[string]any) (values map[string]any, missing []string) {
	usable := func(def LiveReportParameter, val any) bool {
		if emptyReportParam(val) {
			return false
		}
		if def.Kind == "objectRef" {
			_, pk := parseObjectRefParamValue(val, def.ObjectType)
			return pk != ""
		}
		return true
	}
	values = map[string]any{}
	for _, def := range defs {
		val := given[def.Name]
		if emptyReportParam(val) {
			val = def.DefaultValue
		}
		if usable(def, val) {
			values[def.Name] = val
		} else if def.Required {
			missing = append(missing, def.Name)
		}
	}
	return values, missing
}

func emptyReportParam(val any) bool { return val == nil || fmt.Sprint(val) == "" }

// checkReportParams fails if parameters that are to be stored do not fit the report: c could not render it with them, or
// only a preview of it, or not for long.
func (s *Service) checkReportParams(ctx context.Context, c Caller, defs []LiveReportParameter, given map[string]any) error {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return err
	}
	values, missing := reportParamValues(defs, given)
	for _, def := range defs {
		if val, ok := values[def.Name]; ok && def.Kind == "objectSet" {
			if err := s.checkLastingObjectSet(ctx, c, ont, def, val); err != nil {
				return err
			}
		}
	}
	return missingReportParams(missing)
}

// checkLastingObjectSet checks the value of an objectSet parameter that is to be stored.
func (s *Service) checkLastingObjectSet(ctx context.Context, c Caller, ont *spec.CompiledOntology, param LiveReportParameter, val any) error {
	if _, err := s.reportObjectSet(ctx, c, ont, param, val); err != nil {
		return err
	}
	def, _, err := parseObjectSetParamValue(val)
	if err != nil || def == nil {
		return err
	}
	ids, err := def.Refs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !strings.HasPrefix(id, "sos_") {
			return apperr.BadRequest("INVALID_REPORT_PARAMS", "objectSet parameter %q refers to the temporary object set %q; save the set and refer to the saved one", param.Name, id)
		}
	}
	return nil
}

// checkReportDefaults fails if the default of an objectSet parameter is not valid: nobody could open the report.
func (s *Service) checkReportDefaults(ctx context.Context, c Caller, ont *spec.CompiledOntology, defs []LiveReportParameter) error {
	for _, def := range defs {
		if def.Kind != "objectSet" || emptyReportParam(def.DefaultValue) {
			continue
		}
		if err := s.checkLastingObjectSet(ctx, c, ont, def, def.DefaultValue); err != nil {
			if ae := apperr.As(err); ae.HTTPStatus < http.StatusInternalServerError {
				return apperr.BadRequest("INVALID_REPORT", "default value: %s", ae.Message)
			}
			return err
		}
	}
	return nil
}

func missingReportParams(names []string) error {
	if len(names) == 0 {
		return nil
	}
	return apperr.BadRequest("INVALID_REPORT_PARAMS", "required report parameters are missing: %s", strings.Join(names, ", "))
}

// EvaluateLiveReport refreshes every section of a LiveReport live under the caller's permissions,
// Restricted Views, sensitivity clearance, CBAC Markings, active branch, and active scenario.
func (s *Service) EvaluateLiveReport(ctx context.Context, c Caller, id string) (*EvaluatedLiveReport, error) {
	return s.EvaluateLiveReportWithParams(ctx, c, id, nil)
}

type resolvedReportParam struct {
	Def      LiveReportParameter
	NotGiven bool // an optional parameter without a value; texts show nothing in its place
	Raw      any
	Object   *ObjectView
	Set      reportObjectSet
	Denied   error // in a preview, why the caller cannot use the object set
	Redacted map[string]bool
}

// reportObjectSet is the value of an objectSet parameter: either Def or PKs is not nil.
type reportObjectSet struct {
	Def   *objstore.ObjectSetDef // without references to stored sets
	Types []string               // the object types that the elements of Def can have
	PKs   []any                  // primary keys if the value is a list; not nil for an empty one
}

// reportObjectSet reads the value of an objectSet parameter with the rights of c. It fails if the value does not hold
// objects of the type that the parameter declares.
func (s *Service) reportObjectSet(ctx context.Context, c Caller, ont *spec.CompiledOntology, param LiveReportParameter, val any) (reportObjectSet, error) {
	invalid := func(reason any) (reportObjectSet, error) {
		return reportObjectSet{}, apperr.BadRequest("INVALID_REPORT_PARAMS", "objectSet parameter %q is not valid: %v", param.Name, reason)
	}
	def, pks, err := parseObjectSetParamValue(val)
	if err != nil {
		return invalid(err)
	}
	if def == nil {
		return reportObjectSet{PKs: pks}, nil
	}
	if def, err = s.expandObjectSet(ctx, ont.APIName, c, def, 0, nil); err != nil {
		if ae := apperr.As(err); ae.HTTPStatus == http.StatusBadRequest {
			return invalid(ae.Message)
		}
		return reportObjectSet{}, err
	}
	if _, foreign, err := s.detectCrossOntologySearchAround(ctx, c, ont, def); err != nil {
		return reportObjectSet{}, err
	} else if foreign {
		return invalid("its objects belong to another ontology")
	}
	target := objstore.SetTarget{Kind: objstore.SetTargetObject}
	if typ, where, virtual := extractSimpleVirtualObjectSet(ont, def); virtual {
		target.Name = typ
		_, err = objstore.QueryFields(ont, typ, where, nil)
	} else if plan, perr := objstore.InspectObjectSet(ont, def, nil); perr != nil {
		err = perr
	} else {
		target = plan.Target
	}
	if err != nil {
		return invalid(err)
	}
	out := reportObjectSet{Def: def, Types: []string{target.Name}}
	if target.Kind == objstore.SetTargetInterface {
		out.Types = nil
		for name, ot := range ont.ObjectTypes {
			if ot.ImplementsInterface(target.Name) {
				out.Types = append(out.Types, name)
			}
		}
		slices.Sort(out.Types)
	}
	want := param.ObjectType
	matches := target == objstore.SetTarget{Kind: objstore.SetTargetObject, Name: param.ObjectType}
	if param.ObjectType == "" {
		want = "@" + param.InterfaceType
		matches = !slices.ContainsFunc(out.Types, func(name string) bool {
			ot := ont.ObjectTypes[name]
			return ot == nil || !ot.ImplementsInterface(param.InterfaceType)
		})
	}
	if !matches {
		return invalid(fmt.Sprintf("it holds objects of %s instead of %s", target.Name, want))
	}
	return out, nil
}

// parseObjectSetParamValue reads the value of an objectSet parameter: a list of primary keys, which may be empty, or
// an object set. Exactly one result is not nil unless there is an error.
func parseObjectSetParamValue(val any) (*objstore.ObjectSetDef, []any, error) {
	raw, err := json.Marshal(val)
	if err != nil {
		return nil, nil, err
	}
	if raw[0] == '[' {
		pks := []any{}
		if err := json.Unmarshal(raw, &pks); err != nil {
			return nil, nil, err
		}
		for _, pk := range pks {
			if _, ok := pk.(string); !ok {
				return nil, nil, fmt.Errorf("primary keys must be strings, got %v", pk)
			}
		}
		return nil, pks, nil
	}
	if raw[0] != '{' {
		return nil, nil, errors.New("neither a list of primary keys nor an object set")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	set := &objstore.ObjectSetDef{}
	if err := dec.Decode(set); err != nil {
		return nil, nil, err
	}
	if err := set.CheckOperators(); err != nil {
		return nil, nil, err
	}
	return set, nil, nil
}

// restrictSection returns the object set and the filter that limit a section to its object set parameter. It fails
// if they cannot: a section must never cover more than the set it was made for.
func restrictSection(ont *spec.CompiledOntology, sec LiveReportSection, where *objstore.Where, resolved map[string]resolvedReportParam) (*objstore.ObjectSetDef, *objstore.Where, error) {
	if sec.ObjectSetParam == "" {
		return nil, where, nil
	}
	rp, ok := resolved[sec.ObjectSetParam]
	if !ok || rp.NotGiven {
		return nil, nil, apperr.BadRequest("INVALID_REPORT_PARAMS", "the section needs the object set parameter %q, which was not given", sec.ObjectSetParam)
	}
	if rp.Denied != nil {
		return nil, nil, rp.Denied
	}
	if rp.Set.Def != nil {
		return rp.Set.Def, where, nil
	}
	if rp.Set.PKs == nil {
		return nil, nil, apperr.BadRequest("INVALID_REPORT_PARAMS", "the section needs an object set, but parameter %q is of kind %s", sec.ObjectSetParam, rp.Def.Kind)
	}
	ot := ont.ObjectTypes[sec.ObjectType]
	if ot == nil || ot.PrimaryKey == "" {
		return nil, nil, apperr.BadRequest("INVALID_REPORT_PARAMS", "parameter %q lists primary keys, but %q is no object type with a primary key", sec.ObjectSetParam, sec.ObjectType)
	}
	return nil, mergeWhereAnd(where, &objstore.Where{In: &objstore.InCmp{Field: ot.PrimaryKey, Values: rp.Set.PKs}}), nil
}

func resolveParamLookup(name, prop string, resolved map[string]resolvedReportParam, redAll map[string]struct{}) (any, bool) {
	rp, ok := resolved[name]
	if !ok {
		return nil, false
	}
	if prop == "" {
		if rp.Object != nil {
			return rp.Object.PK, true
		}
		return rp.Raw, true
	}
	if rp.Object != nil {
		if prop == "pk" || prop == "_pk" {
			return rp.Object.PK, true
		}
		if rp.Redacted[prop] {
			redAll[rp.Object.Type+"."+prop] = struct{}{}
			return "[REDACTED]", true
		}
		if v, exists := rp.Object.Properties[prop]; exists {
			return v, true
		}
		return "", true
	}
	if m, ok := rp.Raw.(map[string]any); ok {
		if v, exists := m[prop]; exists {
			return v, true
		}
	}
	return "", true
}

func interpolateReportString(in string, resolved map[string]resolvedReportParam, redAll map[string]struct{}) string {
	if !strings.Contains(in, "{{") || len(resolved) == 0 {
		return in
	}
	return reReportParamExpr.ReplaceAllStringFunc(in, func(match string) string {
		sub := reReportParamExpr.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		v, ok := resolveParamLookup(sub[1], sub[2], resolved, redAll)
		if !ok {
			return match // not declared, or missing in a preview
		}
		if v == nil {
			return ""
		}
		return fmt.Sprint(v)
	})
}

func interpolateReportValue(v any, resolved map[string]resolvedReportParam, redAll map[string]struct{}) any {
	switch x := v.(type) {
	case string:
		trimmed := strings.TrimSpace(x)
		if sub := reReportParamExpr.FindStringSubmatch(trimmed); len(sub) >= 2 && sub[0] == trimmed {
			if val, ok := resolveParamLookup(sub[1], sub[2], resolved, redAll); ok {
				return val
			}
		}
		return interpolateReportString(x, resolved, redAll)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = interpolateReportValue(item, resolved, redAll)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = interpolateReportValue(item, resolved, redAll)
		}
		return out
	default:
		return v
	}
}

func interpolateReportWhere(w *objstore.Where, resolved map[string]resolvedReportParam, redAll map[string]struct{}) *objstore.Where {
	if w == nil || len(resolved) == 0 {
		return w
	}
	raw, err := json.Marshal(w)
	if err != nil || !strings.Contains(string(raw), "{{") {
		return w
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return w
	}
	replaced := interpolateReportValue(tree, resolved, redAll)
	outRaw, err := json.Marshal(replaced)
	if err != nil {
		return w
	}
	var out objstore.Where
	if err := json.Unmarshal(outRaw, &out); err != nil {
		return w
	}
	return &out
}

func parseObjectRefParamValue(raw any, defaultType string) (objType, pk string) {
	objType = defaultType
	switch x := raw.(type) {
	case string:
		pk = strings.TrimSpace(x)
	case map[string]any:
		if t, ok := x["objectType"].(string); ok && strings.TrimSpace(t) != "" {
			objType = strings.TrimSpace(t)
		}
		if p, ok := x["pk"].(string); ok && strings.TrimSpace(p) != "" {
			pk = strings.TrimSpace(p)
		} else if p, ok := x["objectPk"].(string); ok && strings.TrimSpace(p) != "" {
			pk = strings.TrimSpace(p)
		}
	}
	return objType, pk
}

func mergeWhereAnd(a, b *objstore.Where) *objstore.Where {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &objstore.Where{And: []objstore.Where{*a, *b}}
}

// EvaluateLiveReportWithParams evaluates a LiveReport (or parameterized dossier template) live
// under the caller's OpenFGA, Restricted View, cell masking, clearance, CBAC Markings, branch, and CoW Scenario.
// It fails if a required parameter is missing.
func (s *Service) EvaluateLiveReportWithParams(ctx context.Context, c Caller, id string, paramValues map[string]any) (*EvaluatedLiveReport, error) {
	return s.evaluateLiveReport(ctx, c, id, paramValues, false)
}

// PreviewLiveReport is EvaluateLiveReportWithParams for the screen: if required parameters are missing, it renders the
// report without them and marks it as a preview.
func (s *Service) PreviewLiveReport(ctx context.Context, c Caller, id string, paramValues map[string]any) (*EvaluatedLiveReport, error) {
	return s.evaluateLiveReport(ctx, c, id, paramValues, true)
}

func (s *Service) evaluateLiveReport(ctx context.Context, c Caller, id string, paramValues map[string]any, preview bool) (*EvaluatedLiveReport, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, err := s.GetLiveReport(ctx, c, id)
	if err != nil {
		return nil, err
	}
	values, missing := reportParamValues(rec.Parameters, paramValues)
	if !preview && len(missing) > 0 {
		return nil, missingReportParams(missing)
	}

	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	if branch == "" {
		branch = "main"
	}
	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}

	redAll := map[string]struct{}{}
	markAll := map[string]struct{}{}
	var samplePKs []string
	maxSens := "PUBLIC"
	holdsType := func(name string) {
		ot := ont.ObjectTypes[name]
		if ot == nil {
			return
		}
		maxSens = maxSensitivity(maxSens, objectTypeSensitivity(ot))
		for _, m := range ot.Markings {
			if m != "" {
				markAll[m] = struct{}{}
			}
		}
	}

	resolved := map[string]resolvedReportParam{}
	paramsUsed := map[string]any{}

	for _, pdef := range rec.Parameters {
		val, given := values[pdef.Name]
		if !given {
			if !slices.Contains(missing, pdef.Name) {
				resolved[pdef.Name] = resolvedReportParam{Def: pdef, NotGiven: true, Raw: ""}
			}
			continue
		}
		rp := resolvedReportParam{Def: pdef, Raw: val, Redacted: map[string]bool{}}
		switch pdef.Kind {
		case "objectRef":
			objType, pk := parseObjectRefParamValue(val, pdef.ObjectType)
			var loaded *ObjectView
			if objType != "" {
				ov, _, gerr := s.Get(ctx, c, nil, objType, pk)
				if gerr != nil {
					return nil, gerr
				}
				loaded = ov
			} else if pdef.InterfaceType != "" {
				// Polymorphic @InterfaceType lookup by PK under caller permissions.
				if it := ont.InterfaceTypes[pdef.InterfaceType]; it != nil {
					for otName, ot := range ont.ObjectTypes {
						if slices.Contains(ot.Implements, pdef.InterfaceType) {
							if ov, _, gerr := s.Get(ctx, c, nil, otName, pk); gerr == nil && ov != nil {
								loaded = ov
								break
							}
						}
					}
				}
				if loaded == nil {
					return nil, apperr.NotFound("object %q implementing @%s not found or not visible", pk, pdef.InterfaceType)
				}
			}
			if loaded != nil {
				rp.Object = loaded
				holdsType(loaded.Type)
				for _, m := range loaded.Markings {
					if m != "" {
						markAll[m] = struct{}{}
					}
				}
				for _, rf := range loaded.Redacted {
					if rf != "" {
						rp.Redacted[rf] = true
						redAll[loaded.Type+"."+rf] = struct{}{}
					}
				}
				if len(samplePKs) < audit.MaxSamplePKs {
					samplePKs = append(samplePKs, loaded.Type+":"+loaded.PK)
				}
				paramsUsed[pdef.Name] = map[string]any{"objectType": loaded.Type, "pk": loaded.PK}
			}
		case "objectSet":
			rp.Set, err = s.reportObjectSet(ctx, c, ont, pdef, val)
			if preview && err != nil && apperr.As(err).Code == "OBJECT_SET_NOT_FOUND" {
				rp.Denied, err = err, nil // only the sections that need the set show nothing
			}
			if err != nil {
				return nil, err
			}
			for _, name := range rp.Set.Types {
				holdsType(name)
			}
			paramsUsed[pdef.Name] = val
		default:
			paramsUsed[pdef.Name] = val
		}
		resolved[pdef.Name] = rp
	}

	out := &EvaluatedLiveReport{
		ReportID:          rec.ID,
		Ontology:          ont.APIName,
		OntologyVersion:   ont.Version,
		Title:             interpolateReportString(rec.Title, resolved, redAll),
		Description:       interpolateReportString(rec.Description, resolved, redAll),
		Actor:             c.ID,
		OrgID:             orgID,
		Branch:            branch,
		ScenarioID:        scenarioID,
		EvaluatedAt:       time.Now().UTC(),
		ParametersUsed:    paramsUsed,
		Preview:           len(missing) > 0,
		MissingParameters: missing,
		RedactedColumns:   []string{},
		MarkingsSeen:      []string{},
		Sections:          make([]EvaluatedReportSection, 0, len(rec.Sections)),
	}

	for _, sec := range rec.Sections {
		secTitle := interpolateReportString(sec.Title, resolved, redAll)
		secWhere := interpolateReportWhere(sec.Where, resolved, redAll)
		ev := EvaluatedReportSection{
			ID:         sec.ID,
			Kind:       sec.Kind,
			Title:      secTitle,
			ObjectType: sec.ObjectType,
			ChartType:  sec.ChartType,
			Unit:       sec.Unit,
		}
		holdsType(sec.ObjectType)

		var secObjSet *objstore.ObjectSetDef
		if sec.Kind != "markdown" && sec.Kind != "graph_summary" && sec.Kind != "timeseries" && sec.Kind != "quiver_card" && sec.Kind != "scenario_summary" {
			var rerr error
			if secObjSet, secWhere, rerr = restrictSection(ont, sec, secWhere, resolved); rerr != nil {
				ev.Error = rerr.Error()
				out.Sections = append(out.Sections, ev)
				continue
			}
		}

		switch sec.Kind {
		case "markdown":
			ev.Markdown = interpolateReportString(sec.Markdown, resolved, redAll)

		case "kpi":
			op := strings.TrimSpace(sec.Op)
			if op == "" {
				op = "count"
			}
			var aggRes *AggregateResult
			var aerr error
			if secObjSet != nil {
				osAst := *secObjSet
				if secWhere != nil {
					osAst = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: osAst, Where: secWhere}}
				}
				aggRes, aerr = s.ObjectSetAggregate(ctx, c, ObjectSetAggregateRequest{
					ObjectSet: osAst,
					Metrics:   []objstore.Metric{{Op: op, Field: sec.Field, Name: "val"}},
				})
			} else {
				aggRes, aerr = s.Aggregate(ctx, c, sec.ObjectType, AggregateRequest{
					Where:   secWhere,
					Metrics: []objstore.Metric{{Op: op, Field: sec.Field, Name: "val"}},
				})
			}
			if aerr != nil {
				ev.Error = aerr.Error()
			} else {
				var v float64
				if len(aggRes.Groups) > 0 {
					v = metricFloat(aggRes.Groups[0].Metrics["val"])
				}
				ev.MetricValue = &v
			}

		case "aggregation", "chart":
			op := strings.TrimSpace(sec.Op)
			if op == "" {
				op = "count"
			}
			lim := sec.Limit
			if lim <= 0 {
				lim = 12
			}
			var aggRes *AggregateResult
			var aerr error
			if secObjSet != nil {
				osAst := *secObjSet
				if secWhere != nil {
					osAst = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: osAst, Where: secWhere}}
				}
				req := ObjectSetAggregateRequest{
					ObjectSet: osAst,
					Metrics:   []objstore.Metric{{Op: op, Field: sec.Field, Name: "val"}},
					Limit:     lim,
				}
				if sec.GroupBy != "" {
					req.GroupBy = []string{sec.GroupBy}
				}
				aggRes, aerr = s.ObjectSetAggregate(ctx, c, req)
			} else {
				req := AggregateRequest{
					Where:   secWhere,
					Metrics: []objstore.Metric{{Op: op, Field: sec.Field, Name: "val"}},
					Limit:   lim,
				}
				if sec.GroupBy != "" {
					req.GroupBy = []string{sec.GroupBy}
				}
				aggRes, aerr = s.Aggregate(ctx, c, sec.ObjectType, req)
			}
			if aerr != nil {
				ev.Error = aerr.Error()
			} else {
				buckets := make([]EvaluatedReportBucket, 0, len(aggRes.Groups))
				for _, g := range aggRes.Groups {
					key := "Total"
					if sec.GroupBy != "" {
						if kv, ok := g.Group[sec.GroupBy]; ok && kv != nil {
							key = fmt.Sprint(kv)
						} else {
							key = "(empty)"
						}
					}
					buckets = append(buckets, EvaluatedReportBucket{
						Key:   key,
						Value: metricFloat(g.Metrics["val"]),
					})
				}
				sort.Slice(buckets, func(i, j int) bool { return buckets[i].Value > buckets[j].Value })
				ev.Buckets = buckets
				if sec.Kind == "chart" && ev.ChartType == "" {
					ev.ChartType = "bar"
				}
			}

		case "table":
			lim := sec.Limit
			if lim <= 0 {
				lim = 50
			}
			var page *Page
			var serr error
			if secObjSet != nil {
				osAst := *secObjSet
				if secWhere != nil {
					osAst = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: osAst, Where: secWhere}}
				}
				page, serr = s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
					ObjectSet: osAst,
					PageSize:  lim,
				})
			} else {
				page, serr = s.Search(ctx, c, sec.ObjectType, SearchRequest{
					Where:    secWhere,
					PageSize: lim,
				})
			}
			if serr != nil {
				ev.Error = serr.Error()
			} else {
				ot := ont.ObjectTypes[sec.ObjectType]
				secRed := map[string]struct{}{}
				secMark := map[string]struct{}{}
				for _, row := range page.Data {
					if len(samplePKs) < audit.MaxSamplePKs && row.PK != "" {
						samplePKs = append(samplePKs, sec.ObjectType+":"+row.PK)
					}
					for _, rf := range row.Redacted {
						if rf != "" {
							secRed[rf] = struct{}{}
							redAll[sec.ObjectType+"."+rf] = struct{}{}
						}
					}
					for _, mk := range row.Markings {
						if mk != "" {
							secMark[mk] = struct{}{}
							markAll[mk] = struct{}{}
						}
					}
				}
				cols := resolveExportColumns(ot, page.Data, sec.Columns, secRed)
				cleanRows := make([]map[string]any, 0, len(page.Data))
				for _, r := range page.Data {
					m := make(map[string]any, len(cols)+1)
					m["_pk"] = r.PK
					for _, col := range cols {
						if _, blocked := secRed[col]; blocked {
							continue
						}
						if v, ok := r.Properties[col]; ok {
							m[col] = v
						}
					}
					cleanRows = append(cleanRows, m)
				}
				ev.Columns = cols
				ev.Rows = cleanRows
				ev.RowCount = len(cleanRows)
				ev.RedactedColumns = sortedKeys(secRed)
				ev.MarkingsSeen = sortedKeys(secMark)
				out.TotalRows += len(cleanRows)
			}

		case "graph_summary":
			if strings.TrimSpace(sec.GraphViewID) == "" {
				ev.Error = "graphViewId is empty"
			} else {
				gv, gerr := s.GetVertexGraphView(ctx, c, sec.GraphViewID)
				if gerr != nil {
					ev.Error = gerr.Error()
				} else {
					ev.GraphViewName = gv.Name
					if nodes, ok := gv.State["nodes"].([]any); ok {
						ev.GraphNodeCount = len(nodes)
					}
					if edges, ok := gv.State["edges"].([]any); ok {
						ev.GraphEdgeCount = len(edges)
					}
				}
			}

		case "process_summary":
			winDays := sec.WindowDays
			if winDays <= 0 {
				winDays = DefaultProcessWindowDays
			}
			nowUTC := time.Now().UTC()
			pReq := ProcessAnalyzeRequest{
				ObjectType:          sec.ObjectType,
				ObjectSet:           secObjSet,
				Where:               secWhere,
				StateProperty:       sec.StateProperty,
				From:                nowUTC.Add(-time.Duration(winDays) * 24 * time.Hour).Format(time.RFC3339),
				To:                  nowUTC.Format(time.RFC3339),
				SLAThresholdSeconds: float64(sec.SLAThresholdSeconds),
				TopVariants:         5,
			}
			pRes, perr := s.AnalyzeProcessFlow(ctx, c, pReq)
			if perr != nil {
				ev.Error = perr.Error()
			} else {
				ps := &EvaluatedProcessSummary{
					ObjectType:      pRes.ObjectType,
					StateProperty:   pRes.StateProperty,
					TotalCases:      int(pRes.Summary.TotalCases),
					SLABreachCases:  int(pRes.Summary.ViolatedCases),
					AvgCycleSeconds: pRes.Summary.AvgCycleSeconds,
					Bottlenecks:     make([]EvaluatedProcessEdge, 0, len(pRes.Edges)),
				}
				edges := append([]objstore.ProcessFlowEdge(nil), pRes.Edges...)
				sort.Slice(edges, func(i, j int) bool {
					if edges[i].AvgTransitionSeconds != edges[j].AvgTransitionSeconds {
						return edges[i].AvgTransitionSeconds > edges[j].AvgTransitionSeconds
					}
					return edges[i].Count > edges[j].Count
				})
				for i, e := range edges {
					if i >= 6 {
						break
					}
					ps.Bottlenecks = append(ps.Bottlenecks, EvaluatedProcessEdge{
						From:            e.FromState,
						To:              e.ToState,
						TransitionCount: int(e.Count),
						AvgSeconds:      e.AvgTransitionSeconds,
						P90Seconds:      e.P90TransitionSeconds,
						SLABreachCount:  int(e.SLABreachCount),
					})
				}
				ev.ProcessSummary = ps
			}

		case "timeseries":
			objType := strings.TrimSpace(sec.ObjectType)
			objPK := strings.TrimSpace(interpolateReportString(sec.ObjectPK, resolved, redAll))
			if refParam := strings.TrimSpace(sec.ObjectRefParam); refParam != "" {
				if rp, ok := resolved[refParam]; ok && rp.Object != nil {
					if objType == "" {
						objType = rp.Object.Type
					}
					objPK = rp.Object.PK
				}
			}
			ev.ObjectType = objType
			holdsType(objType)
			propName := strings.TrimSpace(sec.Field)
			if objType == "" || objPK == "" || propName == "" {
				ev.Error = "timeseries section requires objectType, objectPk (or objectRefParam), and field"
			} else {
				objView, _, gerr := s.Get(ctx, c, nil, objType, objPK)
				if gerr != nil {
					ev.Error = gerr.Error()
				} else {
					secMark := map[string]struct{}{}
					for _, mk := range objView.Markings {
						if mk != "" {
							secMark[mk] = struct{}{}
							markAll[mk] = struct{}{}
						}
					}
					for _, rf := range objView.Redacted {
						if rf != "" {
							redAll[objType+"."+rf] = struct{}{}
						}
					}
					if len(samplePKs) < audit.MaxSamplePKs {
						samplePKs = append(samplePKs, objType+":"+objPK)
					}
					lim := sec.Limit
					if lim <= 0 {
						lim = 120
					}
					tsRes, tserr := s.GetTimeSeriesPoints(ctx, c, objType, objPK, propName, TimeSeriesPointsRequest{
						Interval: strings.TrimSpace(sec.Interval),
						Agg:      strings.TrimSpace(sec.Op),
						Limit:    lim,
					})
					if tserr != nil {
						ev.Error = tserr.Error()
					} else {
						ev.TimeSeriesPoints = tsRes.Points
						if ev.Unit == "" && tsRes.Unit != "" {
							ev.Unit = tsRes.Unit
						}
						if len(tsRes.Points) > 0 {
							minV, maxV, sumV := tsRes.Points[0].Value, tsRes.Points[0].Value, 0.0
							for _, pt := range tsRes.Points {
								if pt.Value < minV {
									minV = pt.Value
								}
								if pt.Value > maxV {
									maxV = pt.Value
								}
								sumV += pt.Value
							}
							ev.TimeSeriesStats = &EvaluatedTimeSeriesStats{
								Count:  len(tsRes.Points),
								Min:    minV,
								Max:    maxV,
								Avg:    sumV / float64(len(tsRes.Points)),
								Latest: tsRes.Points[len(tsRes.Points)-1].Value,
							}
						}
						ev.MarkingsSeen = sortedKeys(secMark)
					}
				}
			}

		case "spatial_map":
			lim := sec.Limit
			if lim <= 0 {
				lim = 100
			}
			var page *Page
			var serr error
			if secObjSet != nil {
				osAst := *secObjSet
				if secWhere != nil {
					osAst = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: osAst, Where: secWhere}}
				}
				page, serr = s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
					ObjectSet: osAst,
					PageSize:  lim,
				})
			} else {
				page, serr = s.Search(ctx, c, sec.ObjectType, SearchRequest{
					Where:    secWhere,
					PageSize: lim,
				})
			}
			if serr != nil {
				ev.Error = serr.Error()
			} else {
				ot := ont.ObjectTypes[sec.ObjectType]
				geoProp := strings.TrimSpace(sec.GeoProperty)
				if geoProp == "" && ot != nil {
					for _, pn := range ot.PropertyOrder {
						if pr := ot.Properties[pn]; pr != nil && (pr.Type.Base == spec.TGeoPoint || pr.Type.Base == spec.TGeoShape) {
							geoProp = pn
							break
						}
					}
				}
				titleProp := ""
				if ot != nil {
					titleProp = ot.TitleProperty
				}
				secRed := map[string]struct{}{}
				secMark := map[string]struct{}{}
				features := make([]EvaluatedSpatialFeature, 0, len(page.Data))
				for _, row := range page.Data {
					if len(samplePKs) < audit.MaxSamplePKs && row.PK != "" {
						samplePKs = append(samplePKs, sec.ObjectType+":"+row.PK)
					}
					for _, rf := range row.Redacted {
						if rf != "" {
							secRed[rf] = struct{}{}
							redAll[sec.ObjectType+"."+rf] = struct{}{}
						}
					}
					for _, mk := range row.Markings {
						if mk != "" {
							secMark[mk] = struct{}{}
							markAll[mk] = struct{}{}
						}
					}
					if geoProp == "" {
						continue
					}
					if _, blocked := secRed[geoProp]; blocked {
						continue
					}
					if lat, lon, gtype, ok := extractSpatialCoords(row.Properties[geoProp]); ok {
						ttl := row.PK
						if titleProp != "" {
							if tv, ok := row.Properties[titleProp]; ok && tv != nil && fmt.Sprint(tv) != "" {
								ttl = fmt.Sprint(tv)
							}
						}
						features = append(features, EvaluatedSpatialFeature{
							PK:      row.PK,
							Title:   ttl,
							Lat:     lat,
							Lon:     lon,
							GeoType: gtype,
						})
					}
				}
				ev.SpatialFeatures = features
				ev.RowCount = len(features)
				ev.RedactedColumns = sortedKeys(secRed)
				ev.MarkingsSeen = sortedKeys(secMark)
				out.TotalRows += len(features)
			}

		case "quiver_card":
			boardID := strings.TrimSpace(sec.QuiverBoardID)
			if boardID == "" {
				ev.Error = "quiver_card section requires quiverBoardId"
			} else {
				board, berr := s.GetQuiverBoard(ctx, c, boardID)
				if berr != nil {
					ev.Error = berr.Error()
				} else if len(board.Cards) == 0 {
					ev.Error = fmt.Sprintf("quiver board %q contains no cards", boardID)
				} else {
					var targetCard map[string]any
					wantCardID := strings.TrimSpace(sec.QuiverCardID)
					if wantCardID == "" {
						targetCard = board.Cards[0]
					} else {
						for _, cd := range board.Cards {
							if idStr, _ := cd["id"].(string); idStr == wantCardID {
								targetCard = cd
								break
							}
						}
					}
					if targetCard == nil {
						ev.Error = fmt.Sprintf("card %q not found on quiver board %q", wantCardID, boardID)
					} else {
						cardID, _ := targetCard["id"].(string)
						cardTitle, _ := targetCard["title"].(string)
						cardKind, _ := targetCard["kind"].(string)
						if cardKind == "" {
							cardKind, _ = targetCard["cardKind"].(string)
						}
						cardOT, _ := targetCard["objectType"].(string)
						if cardOT == "" {
							cardOT = sec.ObjectType
						}
						ev.ObjectType = cardOT
						holdsType(cardOT)
						op, _ := targetCard["metricOp"].(string)
						if op == "" {
							op, _ = targetCard["op"].(string)
						}
						if op == "" {
							op = "count"
						}
						field, _ := targetCard["metricField"].(string)
						if field == "" {
							field, _ = targetCard["field"].(string)
						}
						groupBy, _ := targetCard["groupBy"].(string)
						unit, _ := targetCard["unit"].(string)
						if unit == "" {
							unit = sec.Unit
						}
						qcs := &EvaluatedQuiverCardSummary{
							BoardID:    board.ID,
							BoardName:  board.Name,
							CardID:     cardID,
							CardTitle:  cardTitle,
							CardKind:   cardKind,
							ObjectType: cardOT,
							Unit:       unit,
						}
						if cardOT != "" {
							var cardWhere *objstore.Where
							if rawW, ok := targetCard["where"]; ok && rawW != nil {
								if wb, merr := json.Marshal(rawW); merr == nil {
									var parsedW objstore.Where
									if json.Unmarshal(wb, &parsedW) == nil {
										cardWhere = interpolateReportWhere(&parsedW, resolved, redAll)
									}
								}
							}
							aggReq := AggregateRequest{
								Where:   mergeWhereAnd(cardWhere, secWhere),
								Metrics: []objstore.Metric{{Op: op, Field: field, Name: "val"}},
								Limit:   12,
							}
							if groupBy != "" {
								aggReq.GroupBy = []string{groupBy}
							}
							aggRes, aerr := s.Aggregate(ctx, c, cardOT, aggReq)
							if aerr != nil {
								ev.Error = aerr.Error()
							} else if groupBy == "" {
								var v float64
								if len(aggRes.Groups) > 0 {
									v = metricFloat(aggRes.Groups[0].Metrics["val"])
								}
								qcs.MetricValue = &v
								ev.MetricValue = &v
							} else {
								buckets := make([]EvaluatedReportBucket, 0, len(aggRes.Groups))
								for _, g := range aggRes.Groups {
									key := "(empty)"
									if kv, ok := g.Group[groupBy]; ok && kv != nil {
										key = fmt.Sprint(kv)
									}
									buckets = append(buckets, EvaluatedReportBucket{
										Key:   key,
										Value: metricFloat(g.Metrics["val"]),
									})
								}
								sort.Slice(buckets, func(i, j int) bool { return buckets[i].Value > buckets[j].Value })
								qcs.Buckets = buckets
								ev.Buckets = buckets
							}
						}
						ev.QuiverCard = qcs
						if ev.Unit == "" {
							ev.Unit = unit
						}
					}
				}
			}

		case "scenario_summary":
			scID := strings.TrimSpace(interpolateReportString(sec.ScenarioID, resolved, redAll))
			if pName := strings.TrimSpace(sec.ScenarioParam); pName != "" {
				if rp, ok := resolved[pName]; ok && !rp.NotGiven && rp.Raw != nil {
					scID = strings.TrimSpace(fmt.Sprint(rp.Raw))
				}
			}
			if scID == "" {
				scID = scenarioID
			}
			if scID == "" {
				ev.Error = "scenario_summary section requires scenarioId, scenarioParam, or active X-Onto-Scenario"
			} else if s.Scenarios == nil {
				ev.Error = "scenarios are not configured on this service"
			} else if _, werr := s.WithScenario(ctx, ont.APIName, scID, c); werr != nil {
				ev.Error = werr.Error()
			} else if scRec, serr := s.Scenarios.GetScenario(ctx, ont.APIName, scID); serr != nil {
				ev.Error = serr.Error()
			} else {
				summary := &EvaluatedScenarioSummary{
					ScenarioID: scRec.Meta.ScenarioID,
					Title:      scRec.Meta.Name,
					Status:     scRec.Meta.Status,
					TypeCounts: map[string]int{},
				}
				secMark := map[string]struct{}{}
				if scRec.Overlay != nil {
					types := make([]string, 0, len(scRec.Overlay.Objects))
					for typ := range scRec.Overlay.Objects {
						types = append(types, typ)
					}
					sort.Strings(types)
					for _, typ := range types {
						ot := ont.ObjectTypes[typ]
						if ot == nil {
							continue
						}
						vis := s.visibilityFor(ctx, c, ot)
						items := scRec.Overlay.Objects[typ]
						pks := make([]string, 0, len(items))
						for pk := range items {
							pks = append(pks, pk)
						}
						sort.Strings(pks)
						for _, pk := range pks {
							item := items[pk]
							okVis, verr := s.scenarioItemVisible(ctx, c, ot, pk, item, vis)
							if verr != nil || !okVis {
								continue
							}
							holdsType(typ)
							for _, mk := range item.Markings {
								if mk != "" {
									secMark[mk] = struct{}{}
									markAll[mk] = struct{}{}
								}
							}
							if len(samplePKs) < audit.MaxSamplePKs {
								samplePKs = append(samplePKs, typ+":"+pk)
							}
							summary.TypeCounts[typ]++
							opLabel := "MODIFY"
							switch item.Op {
							case objstore.OpCreate:
								summary.CreatedCount++
								opLabel = "CREATE"
							case objstore.OpDelete:
								summary.DeletedCount++
								opLabel = "DELETE"
							default:
								summary.ModifiedCount++
							}
							if len(summary.SampleChanges) < 20 {
								changed := make([]string, 0, len(item.PropsDelta))
								for k := range item.PropsDelta {
									changed = append(changed, k)
								}
								if len(changed) == 0 && item.Op == objstore.OpCreate {
									for k := range item.FullProps {
										changed = append(changed, k)
									}
								}
								sort.Strings(changed)
								summary.SampleChanges = append(summary.SampleChanges, EvaluatedScenarioChange{
									ObjectType:    typ,
									PK:            pk,
									Op:            opLabel,
									ChangedFields: changed,
								})
							}
						}
					}
				}
				ev.ScenarioSummary = summary
				ev.RowCount = summary.CreatedCount + summary.ModifiedCount + summary.DeletedCount
				ev.MarkingsSeen = sortedKeys(secMark)
				out.TotalRows += ev.RowCount
			}
		}
		out.Sections = append(out.Sections, ev)
	}

	out.Sensitivity = maxSens
	out.RedactedColumns = sortedKeys(redAll)
	if out.RedactedColumns == nil {
		out.RedactedColumns = []string{}
	}
	out.MarkingsSeen = sortedKeys(markAll)
	if out.MarkingsSeen == nil {
		out.MarkingsSeen = []string{}
	}
	out.SamplePKs = samplePKs
	return out, nil
}

func extractSpatialCoords(v any) (lat, lon float64, geoType string, ok bool) {
	if v == nil {
		return 0, 0, "", false
	}
	toFloat := func(x any) (float64, bool) {
		switch n := x.(type) {
		case float64:
			return n, true
		case float32:
			return float64(n), true
		case int:
			return float64(n), true
		case int64:
			return float64(n), true
		case json.Number:
			f, err := n.Float64()
			return f, err == nil
		}
		return 0, false
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		return 0, 0, "", false
	}
	if lv, ok1 := toFloat(m["lat"]); ok1 {
		if lnv, ok2 := toFloat(m["lon"]); ok2 {
			return lv, lnv, "Point", true
		}
		if lnv, ok2 := toFloat(m["lng"]); ok2 {
			return lv, lnv, "Point", true
		}
	}
	if lv, ok1 := toFloat(m["latitude"]); ok1 {
		if lnv, ok2 := toFloat(m["longitude"]); ok2 {
			return lv, lnv, "Point", true
		}
	}
	gtype, _ := m["type"].(string)
	coords := m["coordinates"]
	switch strings.ToLower(strings.TrimSpace(gtype)) {
	case "point":
		if arr, ok := coords.([]any); ok && len(arr) >= 2 {
			if lnv, ok1 := toFloat(arr[0]); ok1 {
				if lv, ok2 := toFloat(arr[1]); ok2 {
					return lv, lnv, "Point", true
				}
			}
		}
	case "linestring", "multipoint":
		if arr, ok := coords.([]any); ok && len(arr) > 0 {
			var sumLat, sumLon float64
			cnt := 0
			for _, pt := range arr {
				if pair, ok := pt.([]any); ok && len(pair) >= 2 {
					if lnv, ok1 := toFloat(pair[0]); ok1 {
						if lv, ok2 := toFloat(pair[1]); ok2 {
							sumLon += lnv
							sumLat += lv
							cnt++
						}
					}
				}
			}
			if cnt > 0 {
				return sumLat / float64(cnt), sumLon / float64(cnt), gtype, true
			}
		}
	case "polygon":
		if rings, ok := coords.([]any); ok && len(rings) > 0 {
			if ring, ok := rings[0].([]any); ok && len(ring) > 0 {
				var sumLat, sumLon float64
				cnt := 0
				for _, pt := range ring {
					if pair, ok := pt.([]any); ok && len(pair) >= 2 {
						if lnv, ok1 := toFloat(pair[0]); ok1 {
							if lv, ok2 := toFloat(pair[1]); ok2 {
								sumLon += lnv
								sumLat += lv
								cnt++
							}
						}
					}
				}
				if cnt > 0 {
					return sumLat / float64(cnt), sumLon / float64(cnt), "Polygon", true
				}
			}
		}
	}
	return 0, 0, "", false
}
