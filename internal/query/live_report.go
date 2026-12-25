package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// LiveReportShare grants one user or group VIEWER, EDITOR, or OWNER access to a LiveReport.
type LiveReportShare = SavedObjectSetShare

// LiveReportSection declares one declarative section inside an ontology-bound live report.
// Supported kinds: markdown | kpi | aggregation | table | graph_summary.
type LiveReportSection struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"` // markdown | kpi | aggregation | table | graph_summary
	Title       string          `json:"title"`
	Markdown    string          `json:"markdown,omitempty"`
	ObjectType  string          `json:"objectType,omitempty"`
	Where       *objstore.Where `json:"where,omitempty"`
	Op          string          `json:"op,omitempty"` // count | sum | avg | min | max | countDistinct
	Field       string          `json:"field,omitempty"`
	GroupBy     string          `json:"groupBy,omitempty"`
	Columns     []string        `json:"columns,omitempty"`
	Unit        string          `json:"unit,omitempty"`
	Limit       int             `json:"limit,omitempty"`
	GraphViewID string          `json:"graphViewId,omitempty"`
}

// LiveReport is a persisted, shareable, ontology-bound live briefing document.
// Sections store declarative queries only — rendering or exporting PDF always evaluates live
// under the requesting caller's OpenFGA, Restricted View, clearance, and CBAC Marking rules.
type LiveReport struct {
	ID          string              `json:"reportId"`
	OrgID       string              `json:"orgId,omitempty"`
	Ontology    string              `json:"ontology"`
	Title       string              `json:"title"`
	Description string              `json:"description,omitempty"`
	Tags        []string            `json:"tags"`
	Visibility  string              `json:"visibility"` // PRIVATE | SHARED | ORG
	Sections    []LiveReportSection `json:"sections"`
	CreatedBy   string              `json:"createdBy"`
	UpdatedBy   string              `json:"updatedBy,omitempty"`
	CreatedAt   time.Time           `json:"createdAt"`
	UpdatedAt   time.Time           `json:"updatedAt"`
	MyRole      string              `json:"myRole,omitempty"`
	Shares      []LiveReportShare   `json:"shares,omitempty"`
}

// CreateLiveReportRequest creates a persisted live report.
type CreateLiveReportRequest struct {
	Title       string              `json:"title"`
	Description string              `json:"description,omitempty"`
	Tags        []string            `json:"tags,omitempty"`
	Visibility  string              `json:"visibility,omitempty"`
	Sections    []LiveReportSection `json:"sections"`
	Shares      []LiveReportShare   `json:"shares,omitempty"`
}

// UpdateLiveReportRequest updates an existing live report.
type UpdateLiveReportRequest struct {
	Title       *string              `json:"title,omitempty"`
	Description *string              `json:"description,omitempty"`
	Tags        *[]string            `json:"tags,omitempty"`
	Visibility  *string              `json:"visibility,omitempty"`
	Sections    *[]LiveReportSection `json:"sections,omitempty"`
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

// EvaluatedReportSection is the live security-trimmed evaluation output of one LiveReportSection.
type EvaluatedReportSection struct {
	ID              string                  `json:"id"`
	Kind            string                  `json:"kind"`
	Title           string                  `json:"title"`
	Markdown        string                  `json:"markdown,omitempty"`
	ObjectType      string                  `json:"objectType,omitempty"`
	MetricValue     *float64                `json:"metricValue,omitempty"`
	Unit            string                  `json:"unit,omitempty"`
	Buckets         []EvaluatedReportBucket `json:"buckets,omitempty"`
	Columns         []string                `json:"columns,omitempty"`
	Rows            []map[string]any        `json:"rows,omitempty"`
	RowCount        int                     `json:"rowCount,omitempty"`
	GraphViewName   string                  `json:"graphViewName,omitempty"`
	GraphNodeCount  int                     `json:"graphNodeCount,omitempty"`
	GraphEdgeCount  int                     `json:"graphEdgeCount,omitempty"`
	RedactedColumns []string                `json:"redactedColumns,omitempty"`
	MarkingsSeen    []string                `json:"markingsSeen,omitempty"`
	Error           string                  `json:"error,omitempty"`
}

// EvaluatedLiveReport is returned by POST /api/v1/ontologies/{ont}/reports/{reportId}/render.
type EvaluatedLiveReport struct {
	ReportID        string                   `json:"reportId"`
	Ontology        string                   `json:"ontology"`
	OntologyVersion int64                    `json:"ontologyVersion"`
	Title           string                   `json:"title"`
	Description     string                   `json:"description,omitempty"`
	Actor           string                   `json:"actor"`
	OrgID           string                   `json:"orgId"`
	Branch          string                   `json:"branch"`
	ScenarioID      string                   `json:"scenarioId,omitempty"`
	EvaluatedAt     time.Time                `json:"evaluatedAt"`
	TotalRows       int                      `json:"totalRows"`
	Sensitivity     string                   `json:"sensitivity"`
	RedactedColumns []string                 `json:"redactedColumns"`
	MarkingsSeen    []string                 `json:"markingsSeen"`
	SamplePKs       []string                 `json:"samplePks,omitempty"`
	Sections        []EvaluatedReportSection `json:"sections"`
}

// LiveReportStore persists live reports and their share ACL entries.
type LiveReportStore interface {
	CreateLiveReport(ctx context.Context, rec LiveReport, shares []LiveReportShare) error
	GetLiveReport(ctx context.Context, ontology, id string) (*LiveReport, []LiveReportShare, error)
	ListLiveReports(ctx context.Context, ontology string) ([]LiveReport, map[string][]LiveReportShare, error)
	UpdateLiveReport(ctx context.Context, rec LiveReport) error
	DeleteLiveReport(ctx context.Context, ontology, id string) error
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
	best := ""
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
		case "markdown", "kpi", "aggregation", "table", "graph_summary":
		default:
			return nil, apperr.BadRequest("INVALID_REPORT", "section %q has invalid kind %q", id, sec.Kind)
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

func (m *MemObjectSetStore) DeleteLiveReport(ctx context.Context, ontology, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.reports[k]; !ok {
		return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
	}
	delete(m.reports, k)
	delete(m.reportShares, k)
	return nil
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
	orgID := tenant.OrgFrom(ctx)
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `
INSERT INTO query.live_report
  (id, org_id, ontology, title, description, tags, visibility, sections_json, created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12)`,
			rec.ID, orgID, rec.Ontology, rec.Title, rec.Description, tags,
			rec.Visibility, string(secRaw), rec.CreatedBy, rec.UpdatedBy, rec.CreatedAt, rec.UpdatedAt)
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
		var secRaw []byte
		err := db.QueryRow(ctx, `
SELECT id, org_id, ontology, title, description, tags, visibility, sections_json, created_by, updated_by, created_at, updated_at
FROM query.live_report
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id).Scan(
			&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Title, &rec.Description, &rec.Tags,
			&rec.Visibility, &secRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
		}
		if err != nil {
			return err
		}
		if rec.Tags == nil {
			rec.Tags = []string{}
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
SELECT id, org_id, ontology, title, description, tags, visibility, sections_json, created_by, updated_by, created_at, updated_at
FROM query.live_report
WHERE org_id = $1 AND ontology = $2
ORDER BY updated_at DESC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rec LiveReport
			var secRaw []byte
			if err := rows.Scan(&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Title, &rec.Description, &rec.Tags,
				&rec.Visibility, &secRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
				return err
			}
			if rec.Tags == nil {
				rec.Tags = []string{}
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
	orgID := tenant.OrgFrom(ctx)
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
UPDATE query.live_report
SET title = $4, description = $5, tags = $6, visibility = $7, sections_json = $8::jsonb, updated_by = $9, updated_at = $10
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, rec.Ontology, rec.ID, rec.Title, rec.Description, tags,
			rec.Visibility, string(secRaw), rec.UpdatedBy, rec.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", rec.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteLiveReport(ctx context.Context, ontology, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
DELETE FROM query.live_report
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", id)
		}
		return nil
	})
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
		if role == ShareRoleOwner {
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
	if role == ShareRoleOwner {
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
	if role == ShareRoleOwner {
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
	return s.liveReportStore().DeleteLiveReport(ctx, ont.APIName, id)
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
	if roleRank(role) < roleRank(ShareRoleOwner) {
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

// EvaluateLiveReport refreshes every section of a LiveReport live under the caller's permissions,
// Restricted Views, sensitivity clearance, CBAC Markings, active branch, and active scenario.
func (s *Service) EvaluateLiveReport(ctx context.Context, c Caller, id string) (*EvaluatedLiveReport, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, err := s.GetLiveReport(ctx, c, id)
	if err != nil {
		return nil, err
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
	out := &EvaluatedLiveReport{
		ReportID:        rec.ID,
		Ontology:        ont.APIName,
		OntologyVersion: ont.Version,
		Title:           rec.Title,
		Description:     rec.Description,
		Actor:           c.ID,
		OrgID:           orgID,
		Branch:          branch,
		ScenarioID:      scenarioID,
		EvaluatedAt:     time.Now().UTC(),
		Sensitivity:     "PUBLIC",
		RedactedColumns: []string{},
		MarkingsSeen:    []string{},
		Sections:        make([]EvaluatedReportSection, 0, len(rec.Sections)),
	}

	redAll := map[string]struct{}{}
	markAll := map[string]struct{}{}
	var samplePKs []string

	for _, sec := range rec.Sections {
		ev := EvaluatedReportSection{
			ID:         sec.ID,
			Kind:       sec.Kind,
			Title:      sec.Title,
			ObjectType: sec.ObjectType,
			Unit:       sec.Unit,
		}
		if ot := ont.ObjectTypes[sec.ObjectType]; ot != nil {
			out.Sensitivity = maxSensitivity(out.Sensitivity, objectTypeSensitivity(ot))
			for _, m := range ot.Markings {
				if m != "" {
					markAll[m] = struct{}{}
				}
			}
		}

		switch sec.Kind {
		case "markdown":
			ev.Markdown = sec.Markdown

		case "kpi":
			op := strings.TrimSpace(sec.Op)
			if op == "" {
				op = "count"
			}
			aggRes, aerr := s.Aggregate(ctx, c, sec.ObjectType, AggregateRequest{
				Where: sec.Where,
				Metrics: []objstore.Metric{{
					Op:    op,
					Field: sec.Field,
					Name:  "val",
				}},
			})
			if aerr != nil {
				ev.Error = aerr.Error()
			} else {
				var v float64
				if len(aggRes.Groups) > 0 {
					v = metricFloat(aggRes.Groups[0].Metrics["val"])
				}
				ev.MetricValue = &v
			}

		case "aggregation":
			op := strings.TrimSpace(sec.Op)
			if op == "" {
				op = "count"
			}
			lim := sec.Limit
			if lim <= 0 {
				lim = 12
			}
			req := AggregateRequest{
				Where: sec.Where,
				Metrics: []objstore.Metric{{
					Op:    op,
					Field: sec.Field,
					Name:  "val",
				}},
				Limit: lim,
			}
			if sec.GroupBy != "" {
				req.GroupBy = []string{sec.GroupBy}
			}
			aggRes, aerr := s.Aggregate(ctx, c, sec.ObjectType, req)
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
			}

		case "table":
			lim := sec.Limit
			if lim <= 0 {
				lim = 50
			}
			page, serr := s.Search(ctx, c, sec.ObjectType, SearchRequest{
				Where:    sec.Where,
				PageSize: lim,
			})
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
		}
		out.Sections = append(out.Sections, ev)
	}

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
