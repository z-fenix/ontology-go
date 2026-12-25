// Package compassguard enforces Compass folder effective CBAC markings, soft-delete trash isolation,
// and inherited folder member roles (OWNER > EDITOR > VIEWER) across OMS, Query, and Agent services
// without introducing cross-service package import cycles.
package compassguard

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const (
	KindOntology       = "ONTOLOGY"
	KindPipeline       = "PIPELINE"
	KindWorkshopApp    = "WORKSHOP_APP"
	KindAgentWorkflow  = "AGENT_WORKFLOW"
	KindMediaSet       = "MEDIA_SET"
	KindQuiverAnalysis = "QUIVER_ANALYSIS"
	KindLiveReport     = "LIVE_REPORT"

	RoleNone   = ""
	RoleViewer = "VIEWER"
	RoleEditor = "EDITOR"
	RoleOwner  = "OWNER"
)

// Member mirrors one Compass folder member assignment stored in oms.project.members JSONB.
type Member struct {
	Principal string `json:"principal"`
	Role      string `json:"role"`
}

// Subject identifies the caller evaluated against Compass folder policies.
type Subject struct {
	ID       string
	Groups   []string
	Markings []string
	IsAdmin  bool
}

// Decision summarizes Compass runtime enforcement for one mounted or unmounted platform resource.
type Decision struct {
	Mounted           bool
	AllTrashed        bool
	EffectiveMarkings []string
	GrantedRole       string // "" | VIEWER | EDITOR | OWNER
	Allowed           bool
	DenialCode        string // "" | RESOURCE_IN_TRASH | COMPASS_MARKING_DENIED
	DenialStatus      int
	DenialMessage     string
}

// Err converts a denied Decision into a structured HTTP apperr.Error (409 RESOURCE_IN_TRASH or 403 COMPASS_MARKING_DENIED).
func (d Decision) Err() error {
	if d.Allowed {
		return nil
	}
	status := d.DenialStatus
	if status == 0 {
		status = http.StatusForbidden
	}
	code := d.DenialCode
	if code == "" {
		code = "COMPASS_ACCESS_DENIED"
	}
	msg := d.DenialMessage
	if msg == "" {
		msg = "access denied by Compass folder policy"
	}
	return apperr.New(status, code, "%s", msg)
}

// RoleRank orders Compass/resource collaborative roles: OWNER(3) > EDITOR(2) > VIEWER(1) > none(0).
func RoleRank(role string) int {
	switch strings.ToUpper(strings.TrimSpace(role)) {
	case RoleOwner:
		return 3
	case RoleEditor:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// MaxRole returns the higher-privilege role between a and b.
func MaxRole(a, b string) string {
	if RoleRank(b) > RoleRank(a) {
		return strings.ToUpper(strings.TrimSpace(b))
	}
	return strings.ToUpper(strings.TrimSpace(a))
}

type folderRow struct {
	ID        string
	ParentID  string
	Markings  []string
	Members   []Member
	TrashedAt *time.Time
}

type resolvedFolder struct {
	ID                string
	EffectiveMarkings []string
	EffectiveMembers  []Member
	EffectivelyTrash  bool
}

type mountRow struct {
	ProjectID    string
	ResourceKind string
	Ontology     string
	ResourceID   string
	TrashedAt    *time.Time
}

// Snapshot holds one tenant's resolved Compass folder hierarchy and resource mounts for O(1) batch checks.
type Snapshot struct {
	folders map[string]resolvedFolder
	mounts  []mountRow
}

// Guard evaluates Compass folder markings, trash state, and member roles against PostgreSQL.
type Guard struct {
	Pool *pgxpool.Pool
}

// New constructs a Guard backed by pool. A nil pool produces a safe permissive no-op guard for unit tests.
func New(pool *pgxpool.Pool) *Guard {
	if pool == nil {
		return nil
	}
	return &Guard{Pool: pool}
}

// BuildSnapshot constructs a Snapshot in memory (used directly by unit tests and by LoadSnapshot).
func BuildSnapshot(folders []folderRow, mounts []mountRow) *Snapshot {
	byID := make(map[string]folderRow, len(folders))
	for _, f := range folders {
		byID[f.ID] = f
	}
	resolved := make(map[string]resolvedFolder, len(folders))
	var resolve func(id string, visiting map[string]bool) (resolvedFolder, bool)
	resolve = func(id string, visiting map[string]bool) (resolvedFolder, bool) {
		if done, ok := resolved[id]; ok {
			return done, true
		}
		f, ok := byID[id]
		if !ok || visiting[id] {
			return resolvedFolder{}, false
		}
		visiting[id] = true
		defer delete(visiting, id)

		rf := resolvedFolder{
			ID:                f.ID,
			EffectiveMarkings: authz.NormalizeMarkings(f.Markings),
			EffectiveMembers:  append([]Member(nil), f.Members...),
			EffectivelyTrash:  f.TrashedAt != nil,
		}
		if f.ParentID != "" {
			if anc, aok := resolve(f.ParentID, visiting); aok {
				combined := make([]string, 0, len(anc.EffectiveMarkings)+len(f.Markings))
				combined = append(combined, anc.EffectiveMarkings...)
				combined = append(combined, f.Markings...)
				rf.EffectiveMarkings = authz.NormalizeMarkings(combined)
				rf.EffectiveMembers = append(append([]Member(nil), anc.EffectiveMembers...), f.Members...)
				if anc.EffectivelyTrash {
					rf.EffectivelyTrash = true
				}
			}
		}
		if rf.EffectiveMarkings == nil {
			rf.EffectiveMarkings = []string{}
		}
		resolved[id] = rf
		return rf, true
	}
	for _, f := range folders {
		_, _ = resolve(f.ID, map[string]bool{})
	}
	return &Snapshot{folders: resolved, mounts: mounts}
}

// LoadSnapshot reads the active tenant's Compass folders and mounted resources for kind (or all kinds if empty)
// in one read transaction under PG 19 tenant RLS.
func (g *Guard) LoadSnapshot(ctx context.Context, kind string) (*Snapshot, error) {
	if g == nil || g.Pool == nil {
		return &Snapshot{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var folders []folderRow
	var mounts []mountRow
	err := tenant.WithReadTx(ctx, g.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, COALESCE(parent_id, ''), markings, members, trashed_at
FROM oms.project
WHERE org_id = $1`, orgID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var f folderRow
			var membersRaw []byte
			if err := rows.Scan(&f.ID, &f.ParentID, &f.Markings, &membersRaw, &f.TrashedAt); err != nil {
				rows.Close()
				return err
			}
			_ = json.Unmarshal(membersRaw, &f.Members)
			folders = append(folders, f)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		var mRows pgx.Rows
		if strings.TrimSpace(kind) != "" {
			mRows, err = tx.Query(ctx, `
SELECT project_id, resource_kind, ontology, resource_id, trashed_at
FROM oms.project_resource
WHERE org_id = $1 AND resource_kind = $2`, orgID, strings.ToUpper(strings.TrimSpace(kind)))
		} else {
			mRows, err = tx.Query(ctx, `
SELECT project_id, resource_kind, ontology, resource_id, trashed_at
FROM oms.project_resource
WHERE org_id = $1`, orgID)
		}
		if err != nil {
			return err
		}
		for mRows.Next() {
			var m mountRow
			if err := mRows.Scan(&m.ProjectID, &m.ResourceKind, &m.Ontology, &m.ResourceID, &m.TrashedAt); err != nil {
				mRows.Close()
				return err
			}
			mounts = append(mounts, m)
		}
		err = mRows.Err()
		mRows.Close()
		return err
	})
	if err != nil {
		return nil, err
	}
	return BuildSnapshot(folders, mounts), nil
}

// Evaluate loads a single-kind snapshot and evaluates Compass access for one resource.
func (g *Guard) Evaluate(ctx context.Context, subj Subject, kind, ontology, primaryID, altID string) (Decision, error) {
	if g == nil || g.Pool == nil {
		return Decision{Allowed: true}, nil
	}
	snap, err := g.LoadSnapshot(ctx, kind)
	if err != nil {
		return Decision{}, err
	}
	return snap.Evaluate(subj, kind, ontology, primaryID, altID), nil
}

// Evaluate computes the Compass enforcement decision for one resource against this snapshot:
//   - Unmounted resources return Mounted=false, Allowed=true (100% backward compatible).
//   - Resources mounted only in trashed folders/mounts return 409 RESOURCE_IN_TRASH.
//   - Multi-folder mounts enforce the monotonic UNION of all active folders' EffectiveMarkings (403 COMPASS_MARKING_DENIED),
//     and grant the HIGHEST member role (OWNER > EDITOR > VIEWER) across reachable active folders.
func (s *Snapshot) Evaluate(subj Subject, kind, ontology, primaryID, altID string) Decision {
	if s == nil || len(s.mounts) == 0 {
		return Decision{Allowed: true}
	}
	normKind := strings.ToUpper(strings.TrimSpace(kind))
	ont := strings.TrimSpace(ontology)
	pID := strings.TrimSpace(primaryID)
	aID := strings.TrimSpace(altID)

	var activeFolders []resolvedFolder
	trashedCount := 0
	for _, m := range s.mounts {
		if m.ResourceKind != normKind {
			continue
		}
		if m.Ontology != "" && ont != "" && m.Ontology != ont {
			continue
		}
		if m.ResourceID != pID && (aID == "" || m.ResourceID != aID) {
			continue
		}
		folder, ok := s.folders[m.ProjectID]
		if !ok {
			continue
		}
		if m.TrashedAt != nil || folder.EffectivelyTrash {
			trashedCount++
			continue
		}
		activeFolders = append(activeFolders, folder)
	}

	if len(activeFolders) == 0 && trashedCount == 0 {
		return Decision{Mounted: false, Allowed: true}
	}
	if len(activeFolders) == 0 && trashedCount > 0 {
		return Decision{
			Mounted:       true,
			AllTrashed:    true,
			Allowed:       false,
			DenialCode:    "RESOURCE_IN_TRASH",
			DenialStatus:  http.StatusConflict,
			DenialMessage: "resource is currently in Compass trash; restore its Compass folder before accessing",
		}
	}

	// Monotonic UNION of EffectiveMarkings across all active mounting folders (strictest boundary).
	var combinedMarks []string
	bestRole := RoleNone
	for _, f := range activeFolders {
		combinedMarks = append(combinedMarks, f.EffectiveMarkings...)
		if r := subjectRoleInMembers(subj, f.EffectiveMembers); RoleRank(r) > RoleRank(bestRole) {
			bestRole = r
		}
	}
	unionMarks := authz.NormalizeMarkings(combinedMarks)
	if unionMarks == nil {
		unionMarks = []string{}
	}

	callerMarks := authz.NormalizeMarkings(subj.Markings)
	if len(unionMarks) > 0 && !authz.SatisfiesMarkings(callerMarks, unionMarks) {
		return Decision{
			Mounted:           true,
			EffectiveMarkings: unionMarks,
			GrantedRole:       RoleNone,
			Allowed:           false,
			DenialCode:        "COMPASS_MARKING_DENIED",
			DenialStatus:      http.StatusForbidden,
			DenialMessage:     "caller lacks mandatory Compass folder CBAC markings required to access this resource",
		}
	}

	return Decision{
		Mounted:           true,
		EffectiveMarkings: unionMarks,
		GrantedRole:       bestRole,
		Allowed:           true,
	}
}

func subjectRoleInMembers(subj Subject, members []Member) string {
	best := RoleNone
	for _, m := range members {
		principal := strings.TrimSpace(m.Principal)
		if principal == "" {
			continue
		}
		matched := (subj.ID != "" && principal == subj.ID) || slices.Contains(subj.Groups, principal)
		if !matched {
			continue
		}
		if r := strings.ToUpper(strings.TrimSpace(m.Role)); RoleRank(r) > RoleRank(best) {
			best = r
		}
	}
	return best
}
