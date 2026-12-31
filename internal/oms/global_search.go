package oms

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CatalogSearchItem is one security-trimmed cross-asset entry returned by GET /api/v1/search/catalog.
type CatalogSearchItem struct {
	ID             string            `json:"id"`
	Kind           string            `json:"kind"` // OBJECT_TYPE | INTERFACE_TYPE | ACTION_TYPE | FUNCTION_TYPE | SKILL_TYPE | AGENT_TYPE | AUTOMATION | EVENT_SUBSCRIPTION | WORKSHOP_APP | PIPELINE | ICEBERG_DATASET | LIVE_REPORT | MEDIA_SET | SAVED_OBJECT_SET | COMPASS_FOLDER
	Ontology       string            `json:"ontology,omitempty"`
	APIName        string            `json:"apiName"`
	DisplayName    string            `json:"displayName"`
	Description    string            `json:"description,omitempty"`
	I18n           spec.I18nMap      `json:"i18n,omitempty"`
	Classification string            `json:"classification,omitempty"`
	Markings       []string          `json:"markings,omitempty"`
	PathSlugs      []string          `json:"pathSlugs,omitempty"`
	TargetPage     string            `json:"targetPage"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	score          int
}

func (h *Handler) searchCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := principalFrom(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	qLower := strings.ToLower(q)

	limit := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 100 {
		limit = 100
	}

	var kindFilter map[string]bool
	if rawKinds := strings.TrimSpace(r.URL.Query().Get("kinds")); rawKinds != "" {
		kindFilter = map[string]bool{}
		for _, k := range strings.Split(rawKinds, ",") {
			if tk := strings.ToUpper(strings.TrimSpace(k)); tk != "" {
				kindFilter[tk] = true
			}
		}
	}
	wantKind := func(kind string) bool {
		return len(kindFilter) == 0 || kindFilter[kind]
	}

	callerMarks := authz.NormalizeMarkings(p.Markings)
	if callerMarks == nil {
		callerMarks = []string{}
	}
	includeRestrictedWorkshop := h.isOwner(r) || strings.EqualFold(p.Kind, "SERVICE")
	isService := strings.EqualFold(p.Kind, "SERVICE")
	// Global catalog search always queries the active main branch.
	branch := MainBranch

	// Load Compass folder snapshot once so mounted assets/ontologies strictly respect Compass CBAC & trash isolation.
	var compassSnap *compassguard.Snapshot
	var compassSubj compassguard.Subject
	var visibleProjectIDs map[string]bool
	if !isService && h.compass != nil && h.compass.Pool != nil {
		compassSubj = h.compassSubject(r)
		if g := h.compassGuard(); g != nil {
			if snap, err := g.LoadSnapshot(ctx, ""); err == nil {
				compassSnap = snap
			}
		}
		if projects, err := h.compass.ListProjects(ctx, callerMarks); err == nil {
			visibleProjectIDs = make(map[string]bool, len(projects))
			for _, cp := range projects {
				visibleProjectIDs[cp.ID] = true
			}
		}
	}
	compassAllows := func(kind, ont, primaryID, altID string) bool {
		if compassSnap == nil || isService {
			return true
		}
		return compassSnap.Evaluate(compassSubj, kind, ont, primaryID, altID).Allowed
	}

	var items []CatalogSearchItem
	var failedKinds []string
	recordFailure := func(kinds ...string) {
		for _, k := range kinds {
			if wantKind(k) && !containsString(failedKinds, k) {
				failedKinds = append(failedKinds, k)
			}
		}
	}
	addIfMatch := func(it CatalogSearchItem) {
		if !wantKind(it.Kind) {
			return
		}
		sc := scoreCatalogMatch(qLower, it)
		if sc < 0 {
			return
		}
		it.score = sc
		items = append(items, it)
	}

	// 1. Compiled ontology assets across all ontologies permitted for caller (MayUseOntology + CBAC + WorkshopAccessPolicy).
	if h.store != nil {
		onts, err := h.store.ListOntologies(ctx)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		for _, ont := range onts {
			if !p.MayUseOntology(ont.APIName) {
				continue
			}
			if !compassAllows(compassguard.KindOntology, ont.APIName, ont.APIName, "") {
				continue
			}
			var compiled *spec.CompiledOntology
			if h.svc != nil {
				compiled, _ = h.svc.GetBranchCompiled(ctx, ont.APIName, branch)
			}
			if compiled == nil {
				compiled, _ = h.store.GetActiveCompiled(ctx, ont.APIName)
			}
			if compiled == nil {
				continue
			}

			if wantKind("OBJECT_TYPE") {
				for _, ot := range compiled.ObjectTypes {
					if ot == nil || ot.Virtual != nil {
						continue
					}
					if len(ot.Markings) > 0 && !authz.SatisfiesMarkings(callerMarks, ot.Markings) {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "OBJECT_TYPE:" + ont.APIName + ":" + ot.APIName,
						Kind:        "OBJECT_TYPE",
						Ontology:    ont.APIName,
						APIName:     ot.APIName,
						DisplayName: firstNonEmpty(ot.DisplayName, ot.APIName),
						Description: ot.Description,
						I18n:        ot.I18n,
						Markings:    ot.Markings,
						TargetPage:  "object-explorer",
						Metadata:    map[string]string{"primaryKey": ot.PrimaryKey},
					})
				}
			}
			if wantKind("INTERFACE_TYPE") {
				for _, it := range compiled.InterfaceTypes {
					if it == nil {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "INTERFACE_TYPE:" + ont.APIName + ":" + it.APIName,
						Kind:        "INTERFACE_TYPE",
						Ontology:    ont.APIName,
						APIName:     it.APIName,
						DisplayName: firstNonEmpty(it.DisplayName, it.APIName),
						Description: it.Description,
						I18n:        it.I18n,
						TargetPage:  "ontology-manager",
					})
				}
			}
			if wantKind("ACTION_TYPE") {
				for _, at := range compiled.ActionTypes {
					if at == nil {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "ACTION_TYPE:" + ont.APIName + ":" + at.APIName,
						Kind:        "ACTION_TYPE",
						Ontology:    ont.APIName,
						APIName:     at.APIName,
						DisplayName: firstNonEmpty(at.DisplayName, at.APIName),
						Description: at.Description,
						I18n:        at.I18n,
						TargetPage:  "ontology-manager",
					})
				}
			}
			if wantKind("FUNCTION_TYPE") {
				for _, ft := range compiled.FunctionTypes {
					if ft == nil {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "FUNCTION_TYPE:" + ont.APIName + ":" + ft.APIName,
						Kind:        "FUNCTION_TYPE",
						Ontology:    ont.APIName,
						APIName:     ft.APIName,
						DisplayName: firstNonEmpty(ft.DisplayName, ft.APIName),
						Description: ft.Description,
						I18n:        ft.I18n,
						TargetPage:  "ontology-manager",
					})
				}
			}
			if wantKind("SKILL_TYPE") {
				for _, sk := range compiled.SkillTypes {
					if sk == nil {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "SKILL_TYPE:" + ont.APIName + ":" + sk.APIName,
						Kind:        "SKILL_TYPE",
						Ontology:    ont.APIName,
						APIName:     sk.APIName,
						DisplayName: firstNonEmpty(sk.DisplayName, sk.APIName),
						Description: sk.Description,
						I18n:        sk.I18n,
						TargetPage:  "agent-studio",
					})
				}
			}
			if wantKind("AGENT_TYPE") {
				for _, ag := range compiled.AgentTypes {
					if ag == nil {
						continue
					}
					if !compassAllows(compassguard.KindAgentWorkflow, ont.APIName, ag.APIName, "") {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "AGENT_TYPE:" + ont.APIName + ":" + ag.APIName,
						Kind:        "AGENT_TYPE",
						Ontology:    ont.APIName,
						APIName:     ag.APIName,
						DisplayName: firstNonEmpty(ag.DisplayName, ag.APIName),
						Description: ag.Description,
						I18n:        ag.I18n,
						TargetPage:  "agent-studio",
					})
				}
			}
			if wantKind("AUTOMATION") {
				for _, au := range compiled.Automations {
					if au == nil {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "AUTOMATION:" + ont.APIName + ":" + au.APIName,
						Kind:        "AUTOMATION",
						Ontology:    ont.APIName,
						APIName:     au.APIName,
						DisplayName: firstNonEmpty(au.DisplayName, au.APIName),
						Description: au.Description,
						I18n:        au.I18n,
						TargetPage:  "platform-monitor",
						Metadata:    map[string]string{"actionType": au.Action.Type},
					})
				}
			}
			if wantKind("EVENT_SUBSCRIPTION") {
				for _, es := range compiled.EventSubscriptions {
					if es == nil {
						continue
					}
					addIfMatch(CatalogSearchItem{
						ID:          "EVENT_SUBSCRIPTION:" + ont.APIName + ":" + es.APIName,
						Kind:        "EVENT_SUBSCRIPTION",
						Ontology:    ont.APIName,
						APIName:     es.APIName,
						DisplayName: firstNonEmpty(es.DisplayName, es.APIName),
						Description: es.Description,
						I18n:        es.I18n,
						TargetPage:  "developer-console",
						Metadata:    map[string]string{"objectType": es.ObjectType, "envelope": es.Envelope},
					})
				}
			}
			if wantKind("WORKSHOP_APP") {
				for _, app := range compiled.WorkshopApps {
					if app == nil {
						continue
					}
					if !compassAllows(compassguard.KindWorkshopApp, ont.APIName, app.APIName, "") {
						continue
					}
					if !includeRestrictedWorkshop {
						if _, ok := FilterWorkshopAppForPrincipal(p, app); !ok {
							continue
						}
					}
					addIfMatch(CatalogSearchItem{
						ID:          "WORKSHOP_APP:" + ont.APIName + ":" + app.APIName,
						Kind:        "WORKSHOP_APP",
						Ontology:    ont.APIName,
						APIName:     app.APIName,
						DisplayName: firstNonEmpty(app.DisplayName, app.APIName),
						Description: app.Description,
						I18n:        app.I18n,
						TargetPage:  "workshop",
					})
				}
			}
		}

		// 2. Tenant-scoped PostgreSQL catalog assets (pipelines, Iceberg datasets, live reports, Media Sets, Saved ObjectSets).
		if h.store.db != nil {
			dbItems, dbFailed := queryTenantCatalogDB(ctx, h.store, p, callerMarks, qLower, wantKind)
			for _, it := range dbItems {
				if it.Ontology != "" && !compassAllows(compassguard.KindOntology, it.Ontology, it.Ontology, "") {
					continue
				}
				switch it.Kind {
				case "PIPELINE":
					if !compassAllows(compassguard.KindPipeline, it.Ontology, it.Metadata["pipelineId"], it.APIName) {
						continue
					}
				case "LIVE_REPORT":
					if !compassAllows(compassguard.KindLiveReport, it.Ontology, it.Metadata["reportId"], "") {
						continue
					}
				case "MEDIA_SET":
					if !compassAllows(compassguard.KindMediaSet, it.Ontology, it.Metadata["mediaSetId"], it.APIName) {
						continue
					}
				case "SAVED_OBJECT_SET":
					if projID := strings.TrimSpace(it.Metadata["projectId"]); projID != "" && visibleProjectIDs != nil && !visibleProjectIDs[projID] {
						continue
					}
				}
				addIfMatch(it)
			}
			recordFailure(dbFailed...)
		}
	}

	// 3. Compass multi-level folders (strictly trimmed by full ancestor effectiveMarkings).
	if wantKind("COMPASS_FOLDER") && h.compass != nil && h.compass.Pool != nil {
		if projects, err := h.compass.ListProjects(ctx, callerMarks); err == nil {
			for _, cp := range projects {
				addIfMatch(CatalogSearchItem{
					ID:             "COMPASS_FOLDER:" + cp.ID,
					Kind:           "COMPASS_FOLDER",
					APIName:        cp.Slug,
					DisplayName:    firstNonEmpty(cp.DisplayName, cp.Slug),
					Description:    cp.Description,
					Classification: cp.EffectiveClassification,
					Markings:       cp.EffectiveMarkings,
					PathSlugs:      cp.PathSlugs,
					TargetPage:     "compliance-governance",
					Metadata:       map[string]string{"projectId": cp.ID, "depth": strconv.Itoa(cp.Depth)},
				})
			}
		} else {
			recordFailure("COMPASS_FOLDER")
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		if items[i].Ontology != items[j].Ontology {
			return items[i].Ontology < items[j].Ontology
		}
		return items[i].APIName < items[j].APIName
	})

	total := len(items)
	if len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []CatalogSearchItem{}
	}
	resp := map[string]any{
		"query": q,
		"total": total,
		"items": items,
	}
	if len(failedKinds) > 0 {
		resp["failedKinds"] = failedKinds
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func queryTenantCatalogDB(
	ctx context.Context,
	store *Store,
	p auth.Principal,
	callerMarks []string,
	qLower string,
	wantKind func(string) bool,
) ([]CatalogSearchItem, []string) {
	orgID := tenant.OrgFrom(ctx)
	groups := p.Groups
	if groups == nil {
		groups = []string{}
	}
	pool, ok := store.db.(*pgxpool.Pool)
	if !ok || pool == nil {
		return nil, nil
	}
	pattern := ""
	if qLower != "" {
		pattern = "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(qLower) + "%"
	}
	var out []CatalogSearchItem
	var failed []string
	runQuery := func(kind string, fn func(tx pgx.Tx) error) {
		if !wantKind(kind) {
			return
		}
		if err := tenant.WithReadTx(ctx, pool, fn); err != nil {
			failed = append(failed, kind)
		}
	}

	runQuery("PIPELINE", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, ontology, api_name, display_name, description, status
FROM pipeline.definition
WHERE org_id = $1
  AND ($2 = '' OR LOWER(api_name) LIKE $2 ESCAPE '\' OR LOWER(display_name) LIKE $2 ESCAPE '\' OR LOWER(description) LIKE $2 ESCAPE '\' OR LOWER(ontology) LIKE $2 ESCAPE '\')
ORDER BY updated_at DESC`, orgID, pattern)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ont, apiName, disp, desc, status string
			if err := rows.Scan(&id, &ont, &apiName, &disp, &desc, &status); err != nil {
				return err
			}
			if !p.MayUseOntology(ont) {
				continue
			}
			out = append(out, CatalogSearchItem{
				ID:          "PIPELINE:" + id,
				Kind:        "PIPELINE",
				Ontology:    ont,
				APIName:     apiName,
				DisplayName: firstNonEmpty(disp, apiName),
				Description: desc,
				TargetPage:  "pipeline-builder",
				Metadata:    map[string]string{"pipelineId": id, "status": status},
			})
		}
		return rows.Err()
	})

	runQuery("ICEBERG_DATASET", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, ontology, name, display_name, description, markings
FROM pipeline.dataset
WHERE org_id = $1 AND `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$2::text[]")+`
  AND ($3 = '' OR LOWER(name) LIKE $3 ESCAPE '\' OR LOWER(display_name) LIKE $3 ESCAPE '\' OR LOWER(description) LIKE $3 ESCAPE '\' OR LOWER(ontology) LIKE $3 ESCAPE '\')
ORDER BY updated_at DESC`, orgID, callerMarks, pattern)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ont, name, disp, desc string
			var marks []string
			if err := rows.Scan(&id, &ont, &name, &disp, &desc, &marks); err != nil {
				return err
			}
			if !p.MayUseOntology(ont) {
				continue
			}
			out = append(out, CatalogSearchItem{
				ID:          "ICEBERG_DATASET:" + id,
				Kind:        "ICEBERG_DATASET",
				Ontology:    ont,
				APIName:     name,
				DisplayName: firstNonEmpty(disp, name),
				Description: desc,
				Markings:    marks,
				TargetPage:  "pipeline-builder",
				Metadata:    map[string]string{"datasetId": id},
			})
		}
		return rows.Err()
	})

	runQuery("LIVE_REPORT", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT r.id, r.ontology, r.title, r.description, r.visibility
FROM query.live_report r
WHERE r.org_id = $1
  AND (
    r.visibility = 'ORG'
    OR r.created_by = $2
    OR EXISTS (
      SELECT 1 FROM query.live_report_share s
      WHERE s.report_id = r.id AND s.org_id = r.org_id
        AND ((s.principal_kind = 'USER' AND s.principal_id = $2)
          OR (s.principal_kind = 'GROUP' AND s.principal_id = ANY($3::text[])))
    )
  )
  AND ($4 = '' OR LOWER(r.id) LIKE $4 ESCAPE '\' OR LOWER(r.title) LIKE $4 ESCAPE '\' OR LOWER(r.description) LIKE $4 ESCAPE '\' OR LOWER(r.ontology) LIKE $4 ESCAPE '\')
ORDER BY r.updated_at DESC`, orgID, p.ID, groups, pattern)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ont, title, desc, vis string
			if err := rows.Scan(&id, &ont, &title, &desc, &vis); err != nil {
				return err
			}
			if !p.MayUseOntology(ont) {
				continue
			}
			out = append(out, CatalogSearchItem{
				ID:          "LIVE_REPORT:" + id,
				Kind:        "LIVE_REPORT",
				Ontology:    ont,
				APIName:     id,
				DisplayName: firstNonEmpty(title, id),
				Description: desc,
				TargetPage:  "reports",
				Metadata:    map[string]string{"reportId": id, "visibility": vis},
			})
		}
		return rows.Err()
	})

	runQuery("MEDIA_SET", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, ontology, api_name, display_name, description, markings
FROM media.media_set
WHERE org_id = $1 AND `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$2::text[]")+`
  AND ($3 = '' OR LOWER(api_name) LIKE $3 ESCAPE '\' OR LOWER(display_name) LIKE $3 ESCAPE '\' OR LOWER(description) LIKE $3 ESCAPE '\' OR LOWER(ontology) LIKE $3 ESCAPE '\')
ORDER BY updated_at DESC`, orgID, callerMarks, pattern)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ont, apiName, disp, desc string
			var marks []string
			if err := rows.Scan(&id, &ont, &apiName, &disp, &desc, &marks); err != nil {
				return err
			}
			if !p.MayUseOntology(ont) {
				continue
			}
			out = append(out, CatalogSearchItem{
				ID:          "MEDIA_SET:" + id,
				Kind:        "MEDIA_SET",
				Ontology:    ont,
				APIName:     apiName,
				DisplayName: firstNonEmpty(disp, apiName),
				Description: desc,
				Markings:    marks,
				TargetPage:  "media-sets",
				Metadata:    map[string]string{"mediaSetId": id},
			})
		}
		return rows.Err()
	})

	runQuery("SAVED_OBJECT_SET", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT s.id, s.ontology, s.name, s.description, s.kind, s.result_kind, s.result_type, s.visibility, s.project_id
FROM query.saved_object_set s
WHERE s.org_id = $1
  AND (
    s.visibility = 'ORG'
    OR s.created_by = $2
    OR EXISTS (
      SELECT 1 FROM query.saved_object_set_acl a
      WHERE a.object_set_id = s.id AND a.org_id = s.org_id
        AND ((a.principal_kind = 'USER' AND a.principal_id = $2)
          OR (a.principal_kind = 'GROUP' AND a.principal_id = ANY($3::text[])))
    )
  )
  AND ($4 = '' OR LOWER(s.id) LIKE $4 ESCAPE '\' OR LOWER(s.name) LIKE $4 ESCAPE '\' OR LOWER(s.description) LIKE $4 ESCAPE '\' OR LOWER(s.ontology) LIKE $4 ESCAPE '\' OR LOWER(s.result_type) LIKE $4 ESCAPE '\')
ORDER BY s.updated_at DESC`, orgID, p.ID, groups, pattern)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ont, name, desc, setKind, resultKind, resultType, vis, projectID string
			if err := rows.Scan(&id, &ont, &name, &desc, &setKind, &resultKind, &resultType, &vis, &projectID); err != nil {
				return err
			}
			if !p.MayUseOntology(ont) {
				continue
			}
			meta := map[string]string{
				"objectSetId": id,
				"kind":        setKind,
				"resultKind":  resultKind,
				"resultType":  resultType,
				"visibility":  vis,
			}
			if projectID != "" {
				meta["projectId"] = projectID
			}
			out = append(out, CatalogSearchItem{
				ID:          "SAVED_OBJECT_SET:" + id,
				Kind:        "SAVED_OBJECT_SET",
				Ontology:    ont,
				APIName:     id,
				DisplayName: firstNonEmpty(name, id),
				Description: desc,
				TargetPage:  "object-explorer",
				Metadata:    meta,
			})
		}
		return rows.Err()
	})

	return out, failed
}

func scoreCatalogMatch(qLower string, it CatalogSearchItem) int {
	if qLower == "" {
		return 10
	}
	apiL := strings.ToLower(it.APIName)
	dispL := strings.ToLower(it.DisplayName)
	descL := strings.ToLower(it.Description)
	ontL := strings.ToLower(it.Ontology)
	pathL := strings.ToLower(strings.Join(it.PathSlugs, "/"))

	if apiL == qLower || dispL == qLower {
		return 100
	}
	if strings.HasPrefix(apiL, qLower) || strings.HasPrefix(dispL, qLower) {
		return 80
	}
	for _, doc := range it.I18n {
		ld := strings.ToLower(doc.DisplayName)
		if ld == qLower {
			return 95
		}
		if strings.HasPrefix(ld, qLower) {
			return 75
		}
		if strings.Contains(ld, qLower) || strings.Contains(strings.ToLower(doc.Description), qLower) {
			return 55
		}
	}
	if strings.Contains(apiL, qLower) || strings.Contains(dispL, qLower) || strings.Contains(pathL, qLower) {
		return 60
	}
	if strings.Contains(descL, qLower) || strings.Contains(ontL, qLower) {
		return 35
	}
	return -1
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
