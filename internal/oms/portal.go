package oms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var validPortalSlugRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,63}$`)

// PortalDefaultItem identifies the landing item opened automatically when entering a portal workspace.
type PortalDefaultItem struct {
	Kind       string `json:"kind"` // home | app | report | board | agent
	Ontology   string `json:"ontology,omitempty"`
	ResourceID string `json:"resourceId,omitempty"`
	PageID     string `json:"pageId,omitempty"`
}

// PortalPinnedApp pins one WorkshopApp (or a specific page) into an operational portal workspace.
type PortalPinnedApp struct {
	Ontology    string       `json:"ontology"`
	AppName     string       `json:"appName"`
	PageID      string       `json:"pageId,omitempty"`
	Label       string       `json:"label,omitempty"`
	Description string       `json:"description,omitempty"`
	Icon        string       `json:"icon,omitempty"`
	I18n        spec.I18nMap `json:"i18n,omitempty"`
}

// PortalPinnedReport pins one ontology-bound LiveReport into an operational portal workspace.
type PortalPinnedReport struct {
	Ontology    string `json:"ontology"`
	ReportID    string `json:"reportId"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

// PortalPinnedBoard pins one ontology-bound Quiver analytics board into an operational portal workspace.
type PortalPinnedBoard struct {
	Ontology    string `json:"ontology"`
	BoardID     string `json:"boardId"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

// PortalPinnedAgent pins one AIP AgentType into the operational portal Copilot drawer.
type PortalPinnedAgent struct {
	Ontology    string `json:"ontology"`
	AgentName   string `json:"agentName"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

// PortalWorkspace defines one Carbon-style operational workspace scoped to target groups/roles.
type PortalWorkspace struct {
	ID                 string               `json:"id"`
	OrgID              string               `json:"orgId"`
	Slug               string               `json:"slug"`
	DisplayName        string               `json:"displayName"`
	Description        string               `json:"description,omitempty"`
	Icon               string               `json:"icon"`
	TargetRoles        []string             `json:"targetRoles"`
	TargetGroups       []string             `json:"targetGroups"`
	DefaultItem        *PortalDefaultItem   `json:"defaultItem,omitempty"`
	PinnedApps         []PortalPinnedApp    `json:"pinnedApps"`
	PinnedReports      []PortalPinnedReport `json:"pinnedReports"`
	PinnedBoards       []PortalPinnedBoard  `json:"pinnedBoards"`
	PinnedAgents       []PortalPinnedAgent  `json:"pinnedAgents"`
	ShowInbox          bool                 `json:"showInbox"`
	AllowConsoleSwitch bool                 `json:"allowConsoleSwitch"`
	SortOrder          int                  `json:"sortOrder"`
	UpdatedBy          string               `json:"updatedBy,omitempty"`
	CreatedAt          time.Time            `json:"createdAt"`
	UpdatedAt          time.Time            `json:"updatedAt"`
}

// PortalAccessibleApp summarizes one WorkshopApp accessible to the current caller.
type PortalAccessibleApp struct {
	Ontology            string       `json:"ontology"`
	OntologyDisplayName string       `json:"ontologyDisplayName"`
	AppName             string       `json:"appName"`
	DisplayName         string       `json:"displayName"`
	Description         string       `json:"description,omitempty"`
	I18n                spec.I18nMap `json:"i18n,omitempty"`
	Icon                string       `json:"icon,omitempty"`
	PageCount           int          `json:"pageCount"`
}

// PortalAccessibleAgent summarizes one AIP AgentType available to the current caller.
type PortalAccessibleAgent struct {
	Ontology    string `json:"ontology"`
	AgentName   string `json:"agentName"`
	DisplayName string `json:"displayName"`
	Description string `json:"description,omitempty"`
}

// PortalReportSummary holds title/description metadata of a caller-visible LiveReport.
type PortalReportSummary struct {
	ID          string
	Ontology    string
	Title       string
	Description string
}

// PortalBoardSummary holds name/description metadata of a caller-visible Quiver Board.
type PortalBoardSummary struct {
	ID          string
	Ontology    string
	Name        string
	Description string
}

// PortalSearchHit represents one operational asset returned by GET /api/v1/portal/search (never admin console routes).
type PortalSearchHit struct {
	Kind          string `json:"kind"` // app | report | board | agent
	WorkspaceSlug string `json:"workspaceSlug,omitempty"`
	Ontology      string `json:"ontology"`
	ResourceID    string `json:"resourceId"`
	PageID        string `json:"pageId,omitempty"`
	Title         string `json:"title"`
	Description   string `json:"description,omitempty"`
	Icon          string `json:"icon,omitempty"`
}

// PortalMeResponse is returned by GET /api/v1/portal/me after server-side permission trimming.
type PortalMeResponse struct {
	OrgID            string                  `json:"orgId"`
	Actor            string                  `json:"actor"`
	IsAdmin          bool                    `json:"isAdmin"`
	DefaultMode      string                  `json:"defaultMode"` // portal | console
	CanSwitchConsole bool                    `json:"canSwitchConsole"`
	Workspaces       []PortalWorkspace       `json:"workspaces"`
	AccessibleApps   []PortalAccessibleApp   `json:"accessibleApps"`
	AccessibleAgents []PortalAccessibleAgent `json:"accessibleAgents"`
}

// PortalStore persists operational portal workspaces and checks LiveReport and Quiver Board visibility.
type PortalStore interface {
	ListWorkspaces(ctx context.Context) ([]PortalWorkspace, error)
	GetWorkspace(ctx context.Context, idOrSlug string) (*PortalWorkspace, error)
	CreateWorkspace(ctx context.Context, ws PortalWorkspace) (*PortalWorkspace, error)
	UpdateWorkspace(ctx context.Context, idOrSlug string, ws PortalWorkspace) (*PortalWorkspace, error)
	DeleteWorkspace(ctx context.Context, idOrSlug string) error
	FilterVisibleReports(ctx context.Context, p auth.Principal, isAdmin bool, refs []PortalPinnedReport) (map[string]PortalReportSummary, error)
	FilterVisibleBoards(ctx context.Context, p auth.Principal, isAdmin bool, refs []PortalPinnedBoard) (map[string]PortalBoardSummary, error)
}

// PGPortalStore implements PortalStore over PostgreSQL 19 with strict tenant RLS.
type PGPortalStore struct {
	Pool *pgxpool.Pool
}

// NewPortalStore constructs a PostgreSQL-backed PortalStore.
func NewPortalStore(pool *pgxpool.Pool) *PGPortalStore {
	return &PGPortalStore{Pool: pool}
}

// SetPortalStore attaches the operational portal workspace store to the OMS Handler.
func (h *Handler) SetPortalStore(ps PortalStore) {
	h.portal = ps
}

func (h *Handler) requirePortal(w http.ResponseWriter, r *http.Request) bool {
	if h.portal == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "PORTAL_UNAVAILABLE", "operational portal store is not configured"))
		return false
	}
	return true
}

func normalizeStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func sanitizePortalWorkspaceInput(ws PortalWorkspace) (PortalWorkspace, error) {
	ws.Slug = strings.TrimSpace(ws.Slug)
	if !validPortalSlugRe.MatchString(ws.Slug) {
		return ws, apperr.BadRequest("INVALID_WORKSPACE_SLUG", "slug %q must match %s", ws.Slug, validPortalSlugRe.String())
	}
	ws.DisplayName = strings.TrimSpace(ws.DisplayName)
	if ws.DisplayName == "" {
		ws.DisplayName = ws.Slug
	}
	ws.Description = strings.TrimSpace(ws.Description)
	ws.Icon = strings.TrimSpace(ws.Icon)
	if ws.Icon == "" {
		ws.Icon = "layout-grid"
	}
	ws.TargetRoles = normalizeStringSlice(ws.TargetRoles)
	ws.TargetGroups = normalizeStringSlice(ws.TargetGroups)

	if ws.DefaultItem != nil {
		ws.DefaultItem.Kind = strings.TrimSpace(ws.DefaultItem.Kind)
		ws.DefaultItem.Ontology = strings.TrimSpace(ws.DefaultItem.Ontology)
		ws.DefaultItem.ResourceID = strings.TrimSpace(ws.DefaultItem.ResourceID)
		ws.DefaultItem.PageID = strings.TrimSpace(ws.DefaultItem.PageID)
		switch ws.DefaultItem.Kind {
		case "":
			ws.DefaultItem = nil
		case "home", "app", "report", "board", "agent":
		default:
			return ws, apperr.BadRequest("INVALID_DEFAULT_ITEM", "defaultItem.kind %q must be home, app, report, board, or agent", ws.DefaultItem.Kind)
		}
	}

	apps := make([]PortalPinnedApp, 0, len(ws.PinnedApps))
	seenApps := map[string]bool{}
	for _, a := range ws.PinnedApps {
		a.Ontology = strings.TrimSpace(a.Ontology)
		a.AppName = strings.TrimSpace(a.AppName)
		a.PageID = strings.TrimSpace(a.PageID)
		a.Label = strings.TrimSpace(a.Label)
		a.Description = strings.TrimSpace(a.Description)
		a.Icon = strings.TrimSpace(a.Icon)
		if a.Ontology == "" || a.AppName == "" {
			continue
		}
		key := a.Ontology + ":" + a.AppName + ":" + a.PageID
		if seenApps[key] {
			continue
		}
		seenApps[key] = true
		apps = append(apps, a)
	}
	ws.PinnedApps = apps

	reports := make([]PortalPinnedReport, 0, len(ws.PinnedReports))
	seenReports := map[string]bool{}
	for _, rp := range ws.PinnedReports {
		rp.Ontology = strings.TrimSpace(rp.Ontology)
		rp.ReportID = strings.TrimSpace(rp.ReportID)
		rp.Label = strings.TrimSpace(rp.Label)
		rp.Description = strings.TrimSpace(rp.Description)
		if rp.Ontology == "" || rp.ReportID == "" {
			continue
		}
		key := rp.Ontology + ":" + rp.ReportID
		if seenReports[key] {
			continue
		}
		seenReports[key] = true
		reports = append(reports, rp)
	}
	ws.PinnedReports = reports

	boards := make([]PortalPinnedBoard, 0, len(ws.PinnedBoards))
	seenBoards := map[string]bool{}
	for _, pb := range ws.PinnedBoards {
		pb.Ontology = strings.TrimSpace(pb.Ontology)
		pb.BoardID = strings.TrimSpace(pb.BoardID)
		pb.Label = strings.TrimSpace(pb.Label)
		pb.Description = strings.TrimSpace(pb.Description)
		if pb.Ontology == "" || pb.BoardID == "" {
			continue
		}
		key := pb.Ontology + ":" + pb.BoardID
		if seenBoards[key] {
			continue
		}
		seenBoards[key] = true
		boards = append(boards, pb)
	}
	ws.PinnedBoards = boards

	agents := make([]PortalPinnedAgent, 0, len(ws.PinnedAgents))
	seenAgents := map[string]bool{}
	for _, ag := range ws.PinnedAgents {
		ag.Ontology = strings.TrimSpace(ag.Ontology)
		ag.AgentName = strings.TrimSpace(ag.AgentName)
		ag.Label = strings.TrimSpace(ag.Label)
		ag.Description = strings.TrimSpace(ag.Description)
		if ag.Ontology == "" || ag.AgentName == "" {
			continue
		}
		key := ag.Ontology + ":" + ag.AgentName
		if seenAgents[key] {
			continue
		}
		seenAgents[key] = true
		agents = append(agents, ag)
	}
	ws.PinnedAgents = agents

	return ws, nil
}

func workspaceMatchesPrincipal(ws PortalWorkspace, p auth.Principal) bool {
	if len(ws.TargetGroups) == 0 && len(ws.TargetRoles) == 0 {
		return true
	}
	for _, g := range ws.TargetGroups {
		if slices.Contains(p.Groups, g) {
			return true
		}
	}
	for _, role := range ws.TargetRoles {
		if slices.Contains(p.Roles, role) {
			return true
		}
	}
	return false
}

func (h *Handler) loadActiveOntologiesForPortal(ctx context.Context, p auth.Principal) ([]*spec.CompiledOntology, error) {
	if h.portalOntologiesFn != nil {
		raw, err := h.portalOntologiesFn(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]*spec.CompiledOntology, 0, len(raw))
		for _, c := range raw {
			if c != nil && p.MayUseOntology(c.APIName) {
				out = append(out, c)
			}
		}
		return out, nil
	}
	if h.store == nil {
		return nil, nil
	}
	summaries, err := h.store.ListOntologies(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*spec.CompiledOntology, 0, len(summaries))
	for _, s := range summaries {
		if !p.MayUseOntology(s.APIName) || s.ActiveVersion == nil {
			continue
		}
		c, err := h.store.GetActiveCompiled(ctx, s.APIName)
		if err != nil || c == nil {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

func (h *Handler) buildPortalMeResponse(ctx context.Context, p auth.Principal, isAdmin bool) (*PortalMeResponse, error) {
	orgID := tenant.OrgFrom(ctx)

	allWorkspaces, err := h.portal.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}

	compiledOnts, err := h.loadActiveOntologiesForPortal(ctx, p)
	if err != nil {
		return nil, err
	}

	visibleApps := map[string]*spec.WorkshopApp{}
	visibleAgents := map[string]*spec.AgentType{}
	accessibleApps := make([]PortalAccessibleApp, 0)
	accessibleAgents := make([]PortalAccessibleAgent, 0)

	sort.Slice(compiledOnts, func(i, j int) bool { return compiledOnts[i].APIName < compiledOnts[j].APIName })
	for _, ont := range compiledOnts {
		ontDisplay := ont.DisplayName
		if ontDisplay == "" {
			ontDisplay = ont.APIName
		}
		appNames := make([]string, 0, len(ont.WorkshopApps))
		for name := range ont.WorkshopApps {
			appNames = append(appNames, name)
		}
		sort.Strings(appNames)
		for _, name := range appNames {
			filtered, ok := FilterWorkshopAppForPrincipal(p, ont.WorkshopApps[name])
			if !ok {
				continue
			}
			visibleApps[ont.APIName+":"+name] = filtered
			pageCount := len(filtered.Pages)
			if pageCount == 0 {
				pageCount = 1
			}
			accessibleApps = append(accessibleApps, PortalAccessibleApp{
				Ontology:            ont.APIName,
				OntologyDisplayName: ontDisplay,
				AppName:             filtered.APIName,
				DisplayName:         filtered.DisplayName,
				Description:         filtered.Description,
				I18n:                filtered.I18n,
				Icon:                filtered.Icon,
				PageCount:           pageCount,
			})
		}

		agentNames := make([]string, 0, len(ont.AgentTypes))
		for name := range ont.AgentTypes {
			agentNames = append(agentNames, name)
		}
		sort.Strings(agentNames)
		for _, name := range agentNames {
			ag := ont.AgentTypes[name]
			if ag == nil {
				continue
			}
			visibleAgents[ont.APIName+":"+name] = ag
			disp := ag.DisplayName
			if disp == "" {
				disp = ag.APIName
			}
			accessibleAgents = append(accessibleAgents, PortalAccessibleAgent{
				Ontology:    ont.APIName,
				AgentName:   ag.APIName,
				DisplayName: disp,
				Description: ag.Description,
			})
		}
	}

	matched := make([]PortalWorkspace, 0, len(allWorkspaces))
	var reportRefs []PortalPinnedReport
	var boardRefs []PortalPinnedBoard
	for _, ws := range allWorkspaces {
		if isAdmin || workspaceMatchesPrincipal(ws, p) {
			matched = append(matched, ws)
			reportRefs = append(reportRefs, ws.PinnedReports...)
			boardRefs = append(boardRefs, ws.PinnedBoards...)
		}
	}

	visibleReports, err := h.portal.FilterVisibleReports(ctx, p, isAdmin, reportRefs)
	if err != nil {
		return nil, err
	}
	visibleBoards, err := h.portal.FilterVisibleBoards(ctx, p, isAdmin, boardRefs)
	if err != nil {
		return nil, err
	}

	trimmed := make([]PortalWorkspace, 0, len(matched))
	anySwitchAllowed := false
	for _, ws := range matched {
		if ws.AllowConsoleSwitch {
			anySwitchAllowed = true
		}

		pinnedApps := make([]PortalPinnedApp, 0, len(ws.PinnedApps))
		allowedAppKeys := map[string]bool{}
		for _, pa := range ws.PinnedApps {
			app, ok := visibleApps[pa.Ontology+":"+pa.AppName]
			if !ok {
				continue
			}
			if pa.PageID != "" && len(app.Pages) > 0 {
				pageVisible := false
				for _, pg := range app.Pages {
					if pg.ID == pa.PageID {
						pageVisible = true
						break
					}
				}
				if !pageVisible {
					continue
				}
			}
			if pa.Label == "" {
				pa.Label = app.DisplayName
			}
			if pa.Description == "" {
				pa.Description = app.Description
			}
			if pa.Icon == "" {
				pa.Icon = app.Icon
			}
			if len(pa.I18n) == 0 && len(app.I18n) > 0 {
				pa.I18n = app.I18n
			}
			pinnedApps = append(pinnedApps, pa)
			allowedAppKeys[pa.Ontology+":"+pa.AppName] = true
		}

		pinnedReports := make([]PortalPinnedReport, 0, len(ws.PinnedReports))
		allowedReportKeys := map[string]bool{}
		for _, pr := range ws.PinnedReports {
			if !p.MayUseOntology(pr.Ontology) {
				continue
			}
			meta, ok := visibleReports[pr.Ontology+":"+pr.ReportID]
			if !ok {
				continue
			}
			if pr.Label == "" {
				pr.Label = meta.Title
			}
			if pr.Description == "" {
				pr.Description = meta.Description
			}
			pinnedReports = append(pinnedReports, pr)
			allowedReportKeys[pr.Ontology+":"+pr.ReportID] = true
		}

		pinnedBoards := make([]PortalPinnedBoard, 0, len(ws.PinnedBoards))
		allowedBoardKeys := map[string]bool{}
		for _, pb := range ws.PinnedBoards {
			if !p.MayUseOntology(pb.Ontology) {
				continue
			}
			meta, ok := visibleBoards[pb.Ontology+":"+pb.BoardID]
			if !ok {
				continue
			}
			if pb.Label == "" {
				pb.Label = meta.Name
			}
			if pb.Description == "" {
				pb.Description = meta.Description
			}
			pinnedBoards = append(pinnedBoards, pb)
			allowedBoardKeys[pb.Ontology+":"+pb.BoardID] = true
		}

		pinnedAgents := make([]PortalPinnedAgent, 0, len(ws.PinnedAgents))
		allowedAgentKeys := map[string]bool{}
		for _, pag := range ws.PinnedAgents {
			ag, ok := visibleAgents[pag.Ontology+":"+pag.AgentName]
			if !ok {
				continue
			}
			if pag.Label == "" {
				pag.Label = ag.DisplayName
				if pag.Label == "" {
					pag.Label = ag.APIName
				}
			}
			if pag.Description == "" {
				pag.Description = ag.Description
			}
			pinnedAgents = append(pinnedAgents, pag)
			allowedAgentKeys[pag.Ontology+":"+pag.AgentName] = true
		}

		var defItem *PortalDefaultItem
		if ws.DefaultItem != nil {
			cp := *ws.DefaultItem
			switch cp.Kind {
			case "home":
				defItem = &cp
			case "app":
				if allowedAppKeys[cp.Ontology+":"+cp.ResourceID] {
					defItem = &cp
				}
			case "report":
				if allowedReportKeys[cp.Ontology+":"+cp.ResourceID] {
					defItem = &cp
				}
			case "board":
				if allowedBoardKeys[cp.Ontology+":"+cp.ResourceID] {
					defItem = &cp
				}
			case "agent":
				if allowedAgentKeys[cp.Ontology+":"+cp.ResourceID] {
					defItem = &cp
				}
			}
		}

		ws.PinnedApps = pinnedApps
		ws.PinnedReports = pinnedReports
		ws.PinnedBoards = pinnedBoards
		ws.PinnedAgents = pinnedAgents
		ws.DefaultItem = defItem
		trimmed = append(trimmed, ws)
	}

	defaultMode := "portal"
	canSwitchConsole := anySwitchAllowed || len(allWorkspaces) == 0
	if isAdmin {
		defaultMode = "console"
		canSwitchConsole = true
	}

	return &PortalMeResponse{
		OrgID:            orgID,
		Actor:            p.ID,
		IsAdmin:          isAdmin,
		DefaultMode:      defaultMode,
		CanSwitchConsole: canSwitchConsole,
		Workspaces:       trimmed,
		AccessibleApps:   accessibleApps,
		AccessibleAgents: accessibleAgents,
	}, nil
}

func (h *Handler) getPortalMe(w http.ResponseWriter, r *http.Request) {
	if !h.requirePortal(w, r) {
		return
	}
	res, err := h.buildPortalMeResponse(r.Context(), principalFrom(r), h.isOwner(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Add("Vary", "Authorization")
	httpx.WriteJSON(w, http.StatusOK, res)
}

// searchPortal implements GET /api/v1/portal/search?q=... scoped strictly to caller-visible
// operational portal assets (apps, reports, boards, agents) — NEVER exposing admin console routes.
func (h *Handler) searchPortal(w http.ResponseWriter, r *http.Request) {
	if !h.requirePortal(w, r) {
		return
	}
	me, err := h.buildPortalMeResponse(r.Context(), principalFrom(r), h.isOwner(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rawQ := strings.TrimSpace(r.URL.Query().Get("q"))
	q := strings.ToLower(rawQ)
	matches := func(fields ...string) bool {
		if q == "" {
			return true
		}
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f), q) {
				return true
			}
		}
		return false
	}

	hits := make([]PortalSearchHit, 0)
	seen := map[string]bool{}
	addHit := func(hit PortalSearchHit) {
		key := hit.Kind + ":" + hit.Ontology + ":" + hit.ResourceID + ":" + hit.PageID
		if seen[key] {
			return
		}
		seen[key] = true
		if matches(hit.Title, hit.Description, hit.ResourceID, hit.Ontology, hit.WorkspaceSlug) {
			hits = append(hits, hit)
		}
	}

	for _, ws := range me.Workspaces {
		for _, a := range ws.PinnedApps {
			title := a.Label
			if title == "" {
				title = a.AppName
			}
			addHit(PortalSearchHit{
				Kind:          "app",
				WorkspaceSlug: ws.Slug,
				Ontology:      a.Ontology,
				ResourceID:    a.AppName,
				PageID:        a.PageID,
				Title:         title,
				Description:   a.Description,
				Icon:          a.Icon,
			})
		}
		for _, rp := range ws.PinnedReports {
			title := rp.Label
			if title == "" {
				title = rp.ReportID
			}
			addHit(PortalSearchHit{
				Kind:          "report",
				WorkspaceSlug: ws.Slug,
				Ontology:      rp.Ontology,
				ResourceID:    rp.ReportID,
				Title:         title,
				Description:   rp.Description,
			})
		}
		for _, pb := range ws.PinnedBoards {
			title := pb.Label
			if title == "" {
				title = pb.BoardID
			}
			addHit(PortalSearchHit{
				Kind:          "board",
				WorkspaceSlug: ws.Slug,
				Ontology:      pb.Ontology,
				ResourceID:    pb.BoardID,
				Title:         title,
				Description:   pb.Description,
			})
		}
		for _, ag := range ws.PinnedAgents {
			title := ag.Label
			if title == "" {
				title = ag.AgentName
			}
			addHit(PortalSearchHit{
				Kind:          "agent",
				WorkspaceSlug: ws.Slug,
				Ontology:      ag.Ontology,
				ResourceID:    ag.AgentName,
				Title:         title,
				Description:   ag.Description,
			})
		}
	}

	// Include accessible operational apps & agents when caller has no workspace pins yet (still strictly zero admin routes).
	for _, a := range me.AccessibleApps {
		addHit(PortalSearchHit{
			Kind:        "app",
			Ontology:    a.Ontology,
			ResourceID:  a.AppName,
			Title:       a.DisplayName,
			Description: a.Description,
			Icon:        a.Icon,
		})
	}
	for _, ag := range me.AccessibleAgents {
		addHit(PortalSearchHit{
			Kind:        "agent",
			Ontology:    ag.Ontology,
			ResourceID:  ag.AgentName,
			Title:       ag.DisplayName,
			Description: ag.Description,
		})
	}

	if len(hits) > 50 {
		hits = hits[:50]
	}
	w.Header().Add("Vary", "Authorization")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"query": rawQ,
		"hits":  hits,
	})
}

func (h *Handler) listPortalWorkspaces(w http.ResponseWriter, r *http.Request) {
	if !h.requirePortal(w, r) {
		return
	}
	list, err := h.portal.ListWorkspaces(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"workspaces": list})
}

func (h *Handler) createPortalWorkspace(w http.ResponseWriter, r *http.Request) {
	if !h.requirePortal(w, r) {
		return
	}
	var in PortalWorkspace
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in.UpdatedBy = principalFrom(r).ID
	clean, err := sanitizePortalWorkspaceInput(in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	saved, err := h.portal.CreateWorkspace(r.Context(), clean)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, saved)
}

func (h *Handler) updatePortalWorkspace(w http.ResponseWriter, r *http.Request) {
	if !h.requirePortal(w, r) {
		return
	}
	var in PortalWorkspace
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	in.UpdatedBy = principalFrom(r).ID
	clean, err := sanitizePortalWorkspaceInput(in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	saved, err := h.portal.UpdateWorkspace(r.Context(), id, clean)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) deletePortalWorkspace(w http.ResponseWriter, r *http.Request) {
	if !h.requirePortal(w, r) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := h.portal.DeleteWorkspace(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// ---------- PostgreSQL 19 Strict-RLS Store ----------

type portalDefaultItemEnvelope struct {
	Kind         string              `json:"kind,omitempty"`
	Ontology     string              `json:"ontology,omitempty"`
	ResourceID   string              `json:"resourceId,omitempty"`
	PageID       string              `json:"pageId,omitempty"`
	PinnedBoards []PortalPinnedBoard `json:"_pinnedBoards,omitempty"`
}

func scanPortalWorkspace(row pgx.Row) (PortalWorkspace, error) {
	var ws PortalWorkspace
	var defRaw, appsRaw, reportsRaw, agentsRaw []byte
	err := row.Scan(
		&ws.ID, &ws.OrgID, &ws.Slug, &ws.DisplayName, &ws.Description, &ws.Icon,
		&ws.TargetRoles, &ws.TargetGroups, &defRaw, &appsRaw, &reportsRaw, &agentsRaw,
		&ws.ShowInbox, &ws.AllowConsoleSwitch, &ws.SortOrder, &ws.UpdatedBy, &ws.CreatedAt, &ws.UpdatedAt,
	)
	if err != nil {
		return ws, err
	}
	if ws.TargetRoles == nil {
		ws.TargetRoles = []string{}
	}
	if ws.TargetGroups == nil {
		ws.TargetGroups = []string{}
	}
	ws.PinnedBoards = []PortalPinnedBoard{}
	if len(defRaw) > 0 && string(defRaw) != "{}" && string(defRaw) != "null" {
		var env portalDefaultItemEnvelope
		if json.Unmarshal(defRaw, &env) == nil {
			if env.Kind != "" {
				ws.DefaultItem = &PortalDefaultItem{
					Kind:       env.Kind,
					Ontology:   env.Ontology,
					ResourceID: env.ResourceID,
					PageID:     env.PageID,
				}
			}
			if len(env.PinnedBoards) > 0 {
				ws.PinnedBoards = env.PinnedBoards
			}
		}
	}
	_ = json.Unmarshal(appsRaw, &ws.PinnedApps)
	if ws.PinnedApps == nil {
		ws.PinnedApps = []PortalPinnedApp{}
	}
	_ = json.Unmarshal(reportsRaw, &ws.PinnedReports)
	if ws.PinnedReports == nil {
		ws.PinnedReports = []PortalPinnedReport{}
	}
	_ = json.Unmarshal(agentsRaw, &ws.PinnedAgents)
	if ws.PinnedAgents == nil {
		ws.PinnedAgents = []PortalPinnedAgent{}
	}
	return ws, nil
}

func marshalPortalJSONFields(ws PortalWorkspace) (string, string, string, string) {
	defJSON := "{}"
	var env portalDefaultItemEnvelope
	hasEnv := false
	if ws.DefaultItem != nil && ws.DefaultItem.Kind != "" {
		env.Kind = ws.DefaultItem.Kind
		env.Ontology = ws.DefaultItem.Ontology
		env.ResourceID = ws.DefaultItem.ResourceID
		env.PageID = ws.DefaultItem.PageID
		hasEnv = true
	}
	if len(ws.PinnedBoards) > 0 {
		env.PinnedBoards = ws.PinnedBoards
		hasEnv = true
	}
	if hasEnv {
		if b, err := json.Marshal(env); err == nil {
			defJSON = string(b)
		}
	}
	appsJSON := "[]"
	if len(ws.PinnedApps) > 0 {
		if b, err := json.Marshal(ws.PinnedApps); err == nil {
			appsJSON = string(b)
		}
	}
	reportsJSON := "[]"
	if len(ws.PinnedReports) > 0 {
		if b, err := json.Marshal(ws.PinnedReports); err == nil {
			reportsJSON = string(b)
		}
	}
	agentsJSON := "[]"
	if len(ws.PinnedAgents) > 0 {
		if b, err := json.Marshal(ws.PinnedAgents); err == nil {
			agentsJSON = string(b)
		}
	}
	return defJSON, appsJSON, reportsJSON, agentsJSON
}

func (s *PGPortalStore) ListWorkspaces(ctx context.Context) ([]PortalWorkspace, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []PortalWorkspace{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, slug, display_name, description, icon, target_roles, target_groups,
       default_item, pinned_apps, pinned_reports, pinned_agents,
       show_inbox, allow_console_switch, sort_order, updated_by, created_at, updated_at
FROM oms.portal_workspace
WHERE org_id = $1
ORDER BY sort_order ASC, updated_at DESC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			ws, err := scanPortalWorkspace(rows)
			if err != nil {
				return err
			}
			out = append(out, ws)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGPortalStore) GetWorkspace(ctx context.Context, idOrSlug string) (*PortalWorkspace, error) {
	orgID := tenant.OrgFrom(ctx)
	var out PortalWorkspace
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, slug, display_name, description, icon, target_roles, target_groups,
       default_item, pinned_apps, pinned_reports, pinned_agents,
       show_inbox, allow_console_switch, sort_order, updated_by, created_at, updated_at
FROM oms.portal_workspace
WHERE org_id = $1 AND (id = $2 OR slug = $2)
LIMIT 1`, orgID, idOrSlug)
		var scanErr error
		out, scanErr = scanPortalWorkspace(row)
		return scanErr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("portal workspace %q not found", idOrSlug)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGPortalStore) CreateWorkspace(ctx context.Context, ws PortalWorkspace) (*PortalWorkspace, error) {
	orgID := tenant.OrgFrom(ctx)
	if ws.ID == "" {
		ws.ID = "pws_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if ws.TargetRoles == nil {
		ws.TargetRoles = []string{}
	}
	if ws.TargetGroups == nil {
		ws.TargetGroups = []string{}
	}
	defJSON, appsJSON, reportsJSON, agentsJSON := marshalPortalJSONFields(ws)
	var out PortalWorkspace
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO oms.portal_workspace
  (id, org_id, slug, display_name, description, icon, target_roles, target_groups,
   default_item, pinned_apps, pinned_reports, pinned_agents,
   show_inbox, allow_console_switch, sort_order, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10::jsonb, $11::jsonb, $12::jsonb, $13, $14, $15, $16)
RETURNING id, org_id, slug, display_name, description, icon, target_roles, target_groups,
          default_item, pinned_apps, pinned_reports, pinned_agents,
          show_inbox, allow_console_switch, sort_order, updated_by, created_at, updated_at`,
			ws.ID, orgID, ws.Slug, ws.DisplayName, ws.Description, ws.Icon,
			ws.TargetRoles, ws.TargetGroups, defJSON, appsJSON, reportsJSON, agentsJSON,
			ws.ShowInbox, ws.AllowConsoleSwitch, ws.SortOrder, ws.UpdatedBy,
		)
		var scanErr error
		out, scanErr = scanPortalWorkspace(row)
		return scanErr
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, apperr.Conflict("PORTAL_WORKSPACE_EXISTS", "portal workspace with slug %q already exists", ws.Slug)
		}
		return nil, err
	}
	return &out, nil
}

func (s *PGPortalStore) UpdateWorkspace(ctx context.Context, idOrSlug string, ws PortalWorkspace) (*PortalWorkspace, error) {
	orgID := tenant.OrgFrom(ctx)
	if ws.TargetRoles == nil {
		ws.TargetRoles = []string{}
	}
	if ws.TargetGroups == nil {
		ws.TargetGroups = []string{}
	}
	defJSON, appsJSON, reportsJSON, agentsJSON := marshalPortalJSONFields(ws)
	var out PortalWorkspace
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE oms.portal_workspace
SET slug = $3,
    display_name = $4,
    description = $5,
    icon = $6,
    target_roles = $7,
    target_groups = $8,
    default_item = $9::jsonb,
    pinned_apps = $10::jsonb,
    pinned_reports = $11::jsonb,
    pinned_agents = $12::jsonb,
    show_inbox = $13,
    allow_console_switch = $14,
    sort_order = $15,
    updated_by = $16,
    updated_at = now()
WHERE org_id = $1 AND (id = $2 OR slug = $2)
RETURNING id, org_id, slug, display_name, description, icon, target_roles, target_groups,
          default_item, pinned_apps, pinned_reports, pinned_agents,
          show_inbox, allow_console_switch, sort_order, updated_by, created_at, updated_at`,
			orgID, idOrSlug, ws.Slug, ws.DisplayName, ws.Description, ws.Icon,
			ws.TargetRoles, ws.TargetGroups, defJSON, appsJSON, reportsJSON, agentsJSON,
			ws.ShowInbox, ws.AllowConsoleSwitch, ws.SortOrder, ws.UpdatedBy,
		)
		var scanErr error
		out, scanErr = scanPortalWorkspace(row)
		return scanErr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("portal workspace %q not found", idOrSlug)
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, apperr.Conflict("PORTAL_WORKSPACE_EXISTS", "portal workspace with slug %q already exists", ws.Slug)
		}
		return nil, err
	}
	return &out, nil
}

func (s *PGPortalStore) DeleteWorkspace(ctx context.Context, idOrSlug string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM oms.portal_workspace WHERE org_id = $1 AND (id = $2 OR slug = $2)`, orgID, idOrSlug)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("portal workspace %q not found", idOrSlug)
		}
		return nil
	})
}

func (s *PGPortalStore) FilterVisibleReports(ctx context.Context, p auth.Principal, isAdmin bool, refs []PortalPinnedReport) (map[string]PortalReportSummary, error) {
	out := map[string]PortalReportSummary{}
	if len(refs) == 0 || s.Pool == nil {
		return out, nil
	}
	ids := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref.ReportID == "" || seen[ref.ReportID] {
			continue
		}
		seen[ref.ReportID] = true
		ids = append(ids, ref.ReportID)
	}
	if len(ids) == 0 {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	groups := p.Groups
	if groups == nil {
		groups = []string{}
	}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT r.id, r.ontology, r.title, r.description
FROM query.live_report r
WHERE r.org_id = $1
  AND r.id = ANY($2::text[])
  AND (
    $3::boolean
    OR r.visibility = 'ORG'
    OR r.created_by = $4
    OR EXISTS (
      SELECT 1 FROM query.live_report_share s
      WHERE s.org_id = r.org_id
        AND s.report_id = r.id
        AND (
          (s.principal_kind = 'USER' AND s.principal_id = $4)
          OR (s.principal_kind = 'GROUP' AND s.principal_id = ANY($5::text[]))
        )
    )
  )`, orgID, ids, isAdmin, p.ID, groups)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rpt PortalReportSummary
			if err := rows.Scan(&rpt.ID, &rpt.Ontology, &rpt.Title, &rpt.Description); err != nil {
				return err
			}
			if p.MayUseOntology(rpt.Ontology) {
				out[rpt.Ontology+":"+rpt.ID] = rpt
			}
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGPortalStore) FilterVisibleBoards(ctx context.Context, p auth.Principal, isAdmin bool, refs []PortalPinnedBoard) (map[string]PortalBoardSummary, error) {
	out := map[string]PortalBoardSummary{}
	if len(refs) == 0 || s.Pool == nil {
		return out, nil
	}
	ids := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref.BoardID == "" || seen[ref.BoardID] {
			continue
		}
		seen[ref.BoardID] = true
		ids = append(ids, ref.BoardID)
	}
	if len(ids) == 0 {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	groups := p.Groups
	if groups == nil {
		groups = []string{}
	}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT b.id, b.ontology, b.name, b.description
FROM query.quiver_board b
WHERE b.org_id = $1
  AND b.id = ANY($2::text[])
  AND (
    $3::boolean
    OR b.visibility = 'ORG'
    OR b.created_by = $4
    OR EXISTS (
      SELECT 1 FROM query.quiver_board_share s
      WHERE s.org_id = b.org_id
        AND s.board_id = b.id
        AND (
          (s.principal_kind = 'USER' AND s.principal_id = $4)
          OR (s.principal_kind = 'GROUP' AND s.principal_id = ANY($5::text[]))
        )
    )
  )`, orgID, ids, isAdmin, p.ID, groups)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b PortalBoardSummary
			if err := rows.Scan(&b.ID, &b.Ontology, &b.Name, &b.Description); err != nil {
				return err
			}
			if p.MayUseOntology(b.Ontology) {
				out[b.Ontology+":"+b.ID] = b
			}
		}
		return rows.Err()
	})
	return out, err
}

// ---------- In-Memory Store (for unit tests) ----------

// MemPortalStore is an org-isolated in-memory PortalStore used in unit tests.
type MemPortalStore struct {
	mu      sync.Mutex
	items   map[string]PortalWorkspace // key: orgId + ":" + id
	reports map[string]struct {
		OrgID      string
		Summary    PortalReportSummary
		Visibility string
		CreatedBy  string
		Users      []string
		Groups     []string
	}
	boards map[string]struct {
		OrgID      string
		Summary    PortalBoardSummary
		Visibility string
		CreatedBy  string
		Users      []string
		Groups     []string
	}
}

// NewMemPortalStore constructs an in-memory PortalStore.
func NewMemPortalStore() *MemPortalStore {
	return &MemPortalStore{
		items: map[string]PortalWorkspace{},
		reports: map[string]struct {
			OrgID      string
			Summary    PortalReportSummary
			Visibility string
			CreatedBy  string
			Users      []string
			Groups     []string
		}{},
		boards: map[string]struct {
			OrgID      string
			Summary    PortalBoardSummary
			Visibility string
			CreatedBy  string
			Users      []string
			Groups     []string
		}{},
	}
}

// SeedBoard registers a QuiverBoard record inside MemPortalStore for visibility trimming tests.
func (m *MemPortalStore) SeedBoard(orgID, ontology, id, name, visibility, createdBy string, users, groups []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.boards[orgID+":"+ontology+":"+id] = struct {
		OrgID      string
		Summary    PortalBoardSummary
		Visibility string
		CreatedBy  string
		Users      []string
		Groups     []string
	}{
		OrgID:      orgID,
		Summary:    PortalBoardSummary{ID: id, Ontology: ontology, Name: name},
		Visibility: visibility,
		CreatedBy:  createdBy,
		Users:      users,
		Groups:     groups,
	}
}

// SeedReport registers a LiveReport record inside MemPortalStore for visibility trimming tests.
func (m *MemPortalStore) SeedReport(orgID, ontology, id, title, visibility, createdBy string, users, groups []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.reports[orgID+":"+ontology+":"+id] = struct {
		OrgID      string
		Summary    PortalReportSummary
		Visibility string
		CreatedBy  string
		Users      []string
		Groups     []string
	}{
		OrgID:      orgID,
		Summary:    PortalReportSummary{ID: id, Ontology: ontology, Title: title},
		Visibility: visibility,
		CreatedBy:  createdBy,
		Users:      users,
		Groups:     groups,
	}
}

func (m *MemPortalStore) ListWorkspaces(ctx context.Context) ([]PortalWorkspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := make([]PortalWorkspace, 0)
	for _, ws := range m.items {
		if ws.OrgID == orgID {
			out = append(out, ws)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func (m *MemPortalStore) GetWorkspace(ctx context.Context, idOrSlug string) (*PortalWorkspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for _, ws := range m.items {
		if ws.OrgID == orgID && (ws.ID == idOrSlug || ws.Slug == idOrSlug) {
			cp := ws
			return &cp, nil
		}
	}
	return nil, apperr.NotFound("portal workspace %q not found", idOrSlug)
}

func (m *MemPortalStore) CreateWorkspace(ctx context.Context, ws PortalWorkspace) (*PortalWorkspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for _, existing := range m.items {
		if existing.OrgID == orgID && existing.Slug == ws.Slug {
			return nil, apperr.Conflict("PORTAL_WORKSPACE_EXISTS", "portal workspace with slug %q already exists", ws.Slug)
		}
	}
	now := time.Now().UTC()
	if ws.ID == "" {
		ws.ID = "pws_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	ws.OrgID = orgID
	ws.CreatedAt = now
	ws.UpdatedAt = now
	m.items[orgID+":"+ws.ID] = ws
	cp := ws
	return &cp, nil
}

func (m *MemPortalStore) UpdateWorkspace(ctx context.Context, idOrSlug string, ws PortalWorkspace) (*PortalWorkspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var targetKey string
	var prev PortalWorkspace
	for k, existing := range m.items {
		if existing.OrgID == orgID && (existing.ID == idOrSlug || existing.Slug == idOrSlug) {
			targetKey = k
			prev = existing
			break
		}
	}
	if targetKey == "" {
		return nil, apperr.NotFound("portal workspace %q not found", idOrSlug)
	}
	for k, existing := range m.items {
		if k != targetKey && existing.OrgID == orgID && existing.Slug == ws.Slug {
			return nil, apperr.Conflict("PORTAL_WORKSPACE_EXISTS", "portal workspace with slug %q already exists", ws.Slug)
		}
	}
	ws.ID = prev.ID
	ws.OrgID = orgID
	ws.CreatedAt = prev.CreatedAt
	ws.UpdatedAt = time.Now().UTC()
	m.items[targetKey] = ws
	cp := ws
	return &cp, nil
}

func (m *MemPortalStore) DeleteWorkspace(ctx context.Context, idOrSlug string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for k, existing := range m.items {
		if existing.OrgID == orgID && (existing.ID == idOrSlug || existing.Slug == idOrSlug) {
			delete(m.items, k)
			return nil
		}
	}
	return apperr.NotFound("portal workspace %q not found", idOrSlug)
}

func (m *MemPortalStore) FilterVisibleReports(ctx context.Context, p auth.Principal, isAdmin bool, refs []PortalPinnedReport) (map[string]PortalReportSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := map[string]PortalReportSummary{}
	for _, ref := range refs {
		rec, ok := m.reports[orgID+":"+ref.Ontology+":"+ref.ReportID]
		if !ok || !p.MayUseOntology(ref.Ontology) {
			continue
		}
		visible := isAdmin || rec.Visibility == "ORG" || rec.CreatedBy == p.ID || slices.Contains(rec.Users, p.ID)
		if !visible {
			for _, g := range p.Groups {
				if slices.Contains(rec.Groups, g) {
					visible = true
					break
				}
			}
		}
		if visible {
			out[ref.Ontology+":"+ref.ReportID] = rec.Summary
		}
	}
	return out, nil
}

func (m *MemPortalStore) FilterVisibleBoards(ctx context.Context, p auth.Principal, isAdmin bool, refs []PortalPinnedBoard) (map[string]PortalBoardSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := map[string]PortalBoardSummary{}
	for _, ref := range refs {
		rec, ok := m.boards[orgID+":"+ref.Ontology+":"+ref.BoardID]
		if !ok || !p.MayUseOntology(ref.Ontology) {
			continue
		}
		visible := isAdmin || rec.Visibility == "ORG" || rec.CreatedBy == p.ID || slices.Contains(rec.Users, p.ID)
		if !visible {
			for _, g := range p.Groups {
				if slices.Contains(rec.Groups, g) {
					visible = true
					break
				}
			}
		}
		if visible {
			out[ref.Ontology+":"+ref.BoardID] = rec.Summary
		}
	}
	return out, nil
}
