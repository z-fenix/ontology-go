package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// QuiverBoardShare grants one user or group VIEWER, EDITOR, or OWNER access to a QuiverBoard.
type QuiverBoardShare = SavedObjectSetShare

// QuiverBoard is a server-persisted, shareable visual Quiver analysis canvas.
// Card definitions store declarative ObjectSet/aggregation/timeseries specs (never cached object rows),
// so opening any shared board evaluates every card live under the viewer's own permissions and markings.
type QuiverBoard struct {
	ID          string             `json:"boardId"`
	OrgID       string             `json:"orgId,omitempty"`
	Ontology    string             `json:"ontology"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Tags        []string           `json:"tags"`
	Visibility  string             `json:"visibility"` // PRIVATE | SHARED | ORG
	Cards       []map[string]any   `json:"cards"`
	CreatedBy   string             `json:"createdBy"`
	UpdatedBy   string             `json:"updatedBy,omitempty"`
	CreatedAt   time.Time          `json:"createdAt"`
	UpdatedAt   time.Time          `json:"updatedAt"`
	MyRole      string             `json:"myRole,omitempty"`
	Shares      []QuiverBoardShare `json:"shares,omitempty"`
}

// CreateQuiverBoardRequest creates a server-persisted Quiver analysis board.
type CreateQuiverBoardRequest struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Tags        []string           `json:"tags,omitempty"`
	Visibility  string             `json:"visibility,omitempty"` // PRIVATE (default) | SHARED | ORG
	Cards       []map[string]any   `json:"cards"`
	Shares      []QuiverBoardShare `json:"shares,omitempty"`
}

// UpdateQuiverBoardRequest updates an existing Quiver board's metadata, visibility, or cards.
type UpdateQuiverBoardRequest struct {
	Name        *string           `json:"name,omitempty"`
	Description *string           `json:"description,omitempty"`
	Tags        *[]string         `json:"tags,omitempty"`
	Visibility  *string           `json:"visibility,omitempty"`
	Cards       *[]map[string]any `json:"cards,omitempty"`
}

// QuiverBoardFilter filters visible Quiver boards returned to the caller.
type QuiverBoardFilter struct {
	Search     string
	Visibility string
}

// QuiverBoardStore persists Quiver boards and their share ACL entries.
type QuiverBoardStore interface {
	CreateQuiverBoard(ctx context.Context, rec QuiverBoard, shares []QuiverBoardShare) error
	GetQuiverBoard(ctx context.Context, ontology, id string) (*QuiverBoard, []QuiverBoardShare, error)
	ListQuiverBoards(ctx context.Context, ontology string) ([]QuiverBoard, map[string][]QuiverBoardShare, error)
	UpdateQuiverBoard(ctx context.Context, rec QuiverBoard) error
	DeleteQuiverBoard(ctx context.Context, ontology, id string) error
	ReplaceQuiverBoardShares(ctx context.Context, ontology, id string, shares []QuiverBoardShare) error
}

func newQuiverBoardID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "qvb_" + hex.EncodeToString(b[:])
}

func (s *Service) quiverBoardStore() QuiverBoardStore {
	if st, ok := s.objectSetStore().(QuiverBoardStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

// ---------- In-memory QuiverBoardStore implementation on MemObjectSetStore ----------

func (m *MemObjectSetStore) ensureBoardMaps() {
	if m.boards == nil {
		m.boards = map[string]QuiverBoard{}
	}
	if m.boardShares == nil {
		m.boardShares = map[string][]QuiverBoardShare{}
	}
}

func (m *MemObjectSetStore) CreateQuiverBoard(ctx context.Context, rec QuiverBoard, shares []QuiverBoardShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureBoardMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	m.boards[k] = rec
	m.boardShares[k] = append([]QuiverBoardShare(nil), shares...)
	return nil
}

func (m *MemObjectSetStore) GetQuiverBoard(ctx context.Context, ontology, id string) (*QuiverBoard, []QuiverBoardShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureBoardMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	rec, ok := m.boards[k]
	if !ok {
		return nil, nil, apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	cp := rec
	return &cp, append([]QuiverBoardShare(nil), m.boardShares[k]...), nil
}

func (m *MemObjectSetStore) ListQuiverBoards(ctx context.Context, ontology string) ([]QuiverBoard, map[string][]QuiverBoardShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureBoardMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var out []QuiverBoard
	sharesMap := map[string][]QuiverBoardShare{}
	for k, rec := range m.boards {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		out = append(out, rec)
		sharesMap[rec.ID] = append([]QuiverBoardShare(nil), m.boardShares[k]...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, sharesMap, nil
}

func (m *MemObjectSetStore) UpdateQuiverBoard(ctx context.Context, rec QuiverBoard) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureBoardMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	if _, ok := m.boards[k]; !ok {
		return apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", rec.ID)
	}
	m.boards[k] = rec
	return nil
}

func (m *MemObjectSetStore) DeleteQuiverBoard(ctx context.Context, ontology, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureBoardMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	delete(m.boards, k)
	delete(m.boardShares, k)
	return nil
}

func (m *MemObjectSetStore) ReplaceQuiverBoardShares(ctx context.Context, ontology, id string, shares []QuiverBoardShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureBoardMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.boards[k]; !ok {
		return apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	m.boardShares[k] = append([]QuiverBoardShare(nil), shares...)
	return nil
}

// ---------- PostgreSQL QuiverBoardStore implementation on PGObjectSetStore ----------

func (p *PGObjectSetStore) CreateQuiverBoard(ctx context.Context, rec QuiverBoard, shares []QuiverBoardShare) error {
	orgID := tenant.OrgFrom(ctx)
	cardsRaw, err := json.Marshal(rec.Cards)
	if err != nil {
		return err
	}
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		if _, err := db.Exec(ctx, `
INSERT INTO query.quiver_board (
  id, org_id, ontology, name, description, tags, visibility, cards, created_by, updated_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			rec.ID, orgID, rec.Ontology, rec.Name, rec.Description, tags, rec.Visibility, cardsRaw,
			rec.CreatedBy, rec.UpdatedBy, rec.CreatedAt, rec.UpdatedAt); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.quiver_board_share (org_id, board_id, principal_kind, principal_id, role, granted_by)
VALUES ($1,$2,$3,$4,$5,$6)`,
				orgID, rec.ID, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy); err != nil {
				return err
			}
		}
		return nil
	})
}

func scanQuiverBoardRow(scan func(dest ...any) error) (QuiverBoard, error) {
	var rec QuiverBoard
	var cardsRaw []byte
	if err := scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Name, &rec.Description, &rec.Tags,
		&rec.Visibility, &cardsRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return rec, err
	}
	if rec.Tags == nil {
		rec.Tags = []string{}
	}
	if len(cardsRaw) > 0 {
		_ = json.Unmarshal(cardsRaw, &rec.Cards)
	}
	if rec.Cards == nil {
		rec.Cards = []map[string]any{}
	}
	return rec, nil
}

func (p *PGObjectSetStore) GetQuiverBoard(ctx context.Context, ontology, id string) (*QuiverBoard, []QuiverBoardShare, error) {
	orgID := tenant.OrgFrom(ctx)
	var rec QuiverBoard
	var shares []QuiverBoardShare
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		row := db.QueryRow(ctx, `
SELECT id, org_id, ontology, name, description, tags, visibility, cards, created_by, updated_by, created_at, updated_at
FROM query.quiver_board
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		var serr error
		rec, serr = scanQuiverBoardRow(row.Scan)
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
		}
		if serr != nil {
			return serr
		}
		rows, qerr := db.Query(ctx, `
SELECT principal_kind, principal_id, role, granted_by, created_at
FROM query.quiver_board_share
WHERE org_id = $1 AND board_id = $2
ORDER BY principal_kind, principal_id`, orgID, id)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var sh QuiverBoardShare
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

func (p *PGObjectSetStore) ListQuiverBoards(ctx context.Context, ontology string) ([]QuiverBoard, map[string][]QuiverBoardShare, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []QuiverBoard
	sharesMap := map[string][]QuiverBoardShare{}
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, name, description, tags, visibility, cards, created_by, updated_by, created_at, updated_at
FROM query.quiver_board
WHERE org_id = $1 AND ontology = $2
ORDER BY updated_at DESC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			rec, serr := scanQuiverBoardRow(rows.Scan)
			if serr != nil {
				return serr
			}
			out = append(out, rec)
			ids = append(ids, rec.ID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		srows, err := db.Query(ctx, `
SELECT board_id, principal_kind, principal_id, role, granted_by, created_at
FROM query.quiver_board_share
WHERE org_id = $1 AND board_id = ANY($2)
ORDER BY principal_kind, principal_id`, orgID, ids)
		if err != nil {
			return err
		}
		defer srows.Close()
		for srows.Next() {
			var bid string
			var sh QuiverBoardShare
			if err := srows.Scan(&bid, &sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			sharesMap[bid] = append(sharesMap[bid], sh)
		}
		return srows.Err()
	})
	return out, sharesMap, err
}

func (p *PGObjectSetStore) UpdateQuiverBoard(ctx context.Context, rec QuiverBoard) error {
	orgID := tenant.OrgFrom(ctx)
	cardsRaw, err := json.Marshal(rec.Cards)
	if err != nil {
		return err
	}
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
UPDATE query.quiver_board
SET name = $4, description = $5, tags = $6, visibility = $7, cards = $8, updated_by = $9, updated_at = $10
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, rec.Ontology, rec.ID, rec.Name, rec.Description, tags, rec.Visibility, cardsRaw, rec.UpdatedBy, rec.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", rec.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteQuiverBoard(ctx context.Context, ontology, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `DELETE FROM query.quiver_board WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		return err
	})
}

func (p *PGObjectSetStore) ReplaceQuiverBoardShares(ctx context.Context, ontology, id string, shares []QuiverBoardShare) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		if _, err := db.Exec(ctx, `DELETE FROM query.quiver_board_share WHERE org_id = $1 AND board_id = $2`, orgID, id); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.quiver_board_share (org_id, board_id, principal_kind, principal_id, role, granted_by)
VALUES ($1,$2,$3,$4,$5,$6)`,
				orgID, id, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy); err != nil {
				return err
			}
		}
		_, err := db.Exec(ctx, `UPDATE query.quiver_board SET updated_at = now() WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		return err
	})
}

// ---------- Service ACL & Business Methods ----------

func (s *Service) effectiveBoardRole(rec *QuiverBoard, shares []QuiverBoardShare, c Caller) string {
	if rec == nil {
		return ""
	}
	if c.ID != "" && (c.ID == rec.CreatedBy || s.isSavedSetAdmin(c)) {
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

// CreateQuiverBoard persists a new server-backed Quiver board for the caller.
func (s *Service) CreateQuiverBoard(ctx context.Context, c Caller, req CreateQuiverBoardRequest) (*QuiverBoard, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, apperr.BadRequest("INVALID_BOARD", "quiver board name is required")
	}
	shares, err := normalizeShares(req.Shares, c.ID)
	if err != nil {
		return nil, err
	}
	vis, err := normalizeVisibility(req.Visibility, len(shares) > 0)
	if err != nil {
		return nil, err
	}
	cards := req.Cards
	if cards == nil {
		cards = []map[string]any{}
	}
	now := time.Now().UTC()
	rec := QuiverBoard{
		ID:          newQuiverBoardID(),
		OrgID:       tenant.OrgFrom(ctx),
		Ontology:    ont.APIName,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Tags:        dedupeStrings(req.Tags),
		Visibility:  vis,
		Cards:       cards,
		CreatedBy:   c.ID,
		UpdatedBy:   c.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
		MyRole:      ShareRoleOwner,
		Shares:      shares,
	}
	if err := s.quiverBoardStore().CreateQuiverBoard(ctx, rec, shares); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Service) evalBoardCompass(ctx context.Context, c Caller, ont string, rec *QuiverBoard) (compassguard.Decision, error) {
	if s.Compass == nil || rec == nil || strings.EqualFold(c.Kind, "SERVICE") {
		return compassguard.Decision{Allowed: true}, nil
	}
	return s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindQuiverAnalysis, ont, rec.ID, rec.Name)
}

// ListQuiverBoards returns every Quiver board the caller can view (owned, shared via user/group, Compass folder members, or ORG-wide).
func (s *Service) ListQuiverBoards(ctx context.Context, c Caller, f QuiverBoardFilter) ([]QuiverBoard, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	all, sharesByID, err := s.quiverBoardStore().ListQuiverBoards(ctx, ont.APIName)
	if err != nil {
		return nil, err
	}
	var snap *compassguard.Snapshot
	if s.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") {
		snap, _ = s.Compass.LoadSnapshot(ctx, compassguard.KindQuiverAnalysis)
	}
	subj := s.compassSubject(c)
	q := strings.ToLower(strings.TrimSpace(f.Search))
	visFilter := strings.ToUpper(strings.TrimSpace(f.Visibility))
	out := make([]QuiverBoard, 0, len(all))
	for _, rec := range all {
		shares := sharesByID[rec.ID]
		role := s.effectiveBoardRole(&rec, shares, c)
		if snap != nil {
			dec := snap.Evaluate(subj, compassguard.KindQuiverAnalysis, ont.APIName, rec.ID, rec.Name)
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
		if q != "" && !strings.Contains(strings.ToLower(rec.Name), q) && !strings.Contains(strings.ToLower(rec.Description), q) {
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

// GetQuiverBoard returns a single Quiver board if the caller holds at least VIEWER access.
func (s *Service) GetQuiverBoard(ctx context.Context, c Caller, id string) (*QuiverBoard, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.quiverBoardStore().GetQuiverBoard(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalBoardCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveBoardRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	rec.MyRole = role
	if role == ShareRoleOwner {
		rec.Shares = shares
	}
	return rec, nil
}

// UpdateQuiverBoard updates a Quiver board when the caller holds EDITOR or OWNER access.
func (s *Service) UpdateQuiverBoard(ctx context.Context, c Caller, id string, req UpdateQuiverBoardRequest) (*QuiverBoard, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.quiverBoardStore().GetQuiverBoard(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalBoardCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveBoardRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleEditor) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "editing quiver board %q requires EDITOR or OWNER role", id)
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return nil, apperr.BadRequest("INVALID_BOARD", "quiver board name cannot be empty")
		}
		rec.Name = n
	}
	if req.Description != nil {
		rec.Description = strings.TrimSpace(*req.Description)
	}
	if req.Tags != nil {
		rec.Tags = dedupeStrings(*req.Tags)
	}
	if req.Visibility != nil {
		if roleRank(role) < roleRank(ShareRoleOwner) {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "changing visibility of quiver board %q requires OWNER role", id)
		}
		vis, err := normalizeVisibility(*req.Visibility, len(shares) > 0)
		if err != nil {
			return nil, err
		}
		rec.Visibility = vis
	}
	if req.Cards != nil {
		if *req.Cards == nil {
			rec.Cards = []map[string]any{}
		} else {
			rec.Cards = *req.Cards
		}
	}
	rec.UpdatedBy = c.ID
	rec.UpdatedAt = time.Now().UTC()
	if err := s.quiverBoardStore().UpdateQuiverBoard(ctx, *rec); err != nil {
		return nil, err
	}
	rec.MyRole = role
	if role == ShareRoleOwner {
		rec.Shares = shares
	}
	return rec, nil
}

// DeleteQuiverBoard deletes a Quiver board when the caller is OWNER or platform admin.
func (s *Service) DeleteQuiverBoard(ctx context.Context, c Caller, id string) error {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return err
	}
	rec, shares, err := s.quiverBoardStore().GetQuiverBoard(ctx, ont.APIName, id)
	if err != nil {
		return err
	}
	dec, err := s.evalBoardCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveBoardRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "deleting quiver board %q requires OWNER role", id)
	}
	return s.quiverBoardStore().DeleteQuiverBoard(ctx, ont.APIName, id)
}

// ListQuiverBoardShares returns share ACL entries for an OWNER caller.
func (s *Service) ListQuiverBoardShares(ctx context.Context, c Caller, id string) ([]QuiverBoardShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.quiverBoardStore().GetQuiverBoard(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalBoardCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveBoardRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "viewing shares of quiver board %q requires OWNER role", id)
	}
	if shares == nil {
		shares = []QuiverBoardShare{}
	}
	return shares, nil
}

// ReplaceQuiverBoardShares atomically replaces share ACL entries (and optionally visibility) for an OWNER caller.
func (s *Service) ReplaceQuiverBoardShares(ctx context.Context, c Caller, id string, in []QuiverBoardShare, visibility string) ([]QuiverBoardShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, existing, err := s.quiverBoardStore().GetQuiverBoard(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalBoardCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveBoardRole(rec, existing, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "QUIVER_BOARD_NOT_FOUND", "quiver board %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "managing shares of quiver board %q requires OWNER role", id)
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
		if err := s.quiverBoardStore().UpdateQuiverBoard(ctx, *rec); err != nil {
			return nil, err
		}
	}
	if err := s.quiverBoardStore().ReplaceQuiverBoardShares(ctx, ont.APIName, id, shares); err != nil {
		return nil, err
	}
	return shares, nil
}
