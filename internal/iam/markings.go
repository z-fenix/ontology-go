package iam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

var validMarkingNameRe = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{0,62}$`)

// ValidMarkingCategory reports whether cat is a supported CBAC marking category.
func ValidMarkingCategory(cat string) bool {
	switch strings.ToUpper(strings.TrimSpace(cat)) {
	case MarkingCategoryClassification, MarkingCategoryCompartment, MarkingCategoryExportControl, MarkingCategoryOrganization:
		return true
	}
	return false
}

// CanonicalMarkingID builds and validates a canonical `CATEGORY:NAME` marking identifier.
func CanonicalMarkingID(category, name string) (string, string, string, error) {
	cat := strings.ToUpper(strings.TrimSpace(category))
	if !ValidMarkingCategory(cat) {
		return "", "", "", fmt.Errorf("invalid marking category %q (want CLASSIFICATION|COMPARTMENT|EXPORT_CONTROL|ORGANIZATION)", category)
	}
	n := strings.ToUpper(strings.TrimSpace(name))
	if !validMarkingNameRe.MatchString(n) {
		return "", "", "", fmt.Errorf("invalid marking name %q (must match %s)", name, validMarkingNameRe.String())
	}
	return cat + ":" + n, cat, n, nil
}

// ---------- PostgreSQL Store Implementation ----------

func (s *PGStore) ListMarkings(ctx context.Context, orgID string) ([]Marking, error) {
	q := `SELECT id, org_id, category, name, display_name, description, color, created_at, updated_at FROM iam.marking`
	var args []any
	if orgID != "" {
		q += ` WHERE org_id=$1`
		args = append(args, orgID)
	}
	q += ` ORDER BY category, name`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Marking
	for rows.Next() {
		var m Marking
		if err := rows.Scan(&m.ID, &m.OrgID, &m.Category, &m.Name, &m.DisplayName, &m.Description, &m.Color, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PGStore) GetMarking(ctx context.Context, id string) (*Marking, error) {
	var m Marking
	err := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, category, name, display_name, description, color, created_at, updated_at
		FROM iam.marking WHERE id=$1`, id).
		Scan(&m.ID, &m.OrgID, &m.Category, &m.Name, &m.DisplayName, &m.Description, &m.Color, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

func (s *PGStore) UpsertMarking(ctx context.Context, m *Marking) error {
	if m.OrgID == "" {
		m.OrgID = "default"
	}
	if m.Color == "" {
		m.Color = "#2563EB"
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.marking (id, org_id, category, name, display_name, description, color)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (id) DO UPDATE SET
			display_name=EXCLUDED.display_name,
			description=EXCLUDED.description,
			color=EXCLUDED.color,
			updated_at=now()`,
		m.ID, m.OrgID, m.Category, m.Name, m.DisplayName, m.Description, m.Color)
	return err
}

func (s *PGStore) DeleteMarking(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM iam.marking WHERE id=$1`, id)
	return err
}

func (s *PGStore) ListMarkingAssignments(ctx context.Context, orgID, markingID string) ([]MarkingAssignment, error) {
	q := `SELECT marking_id, org_id, subject_type, subject_id, granted_by, expires_at, created_at FROM iam.principal_marking WHERE 1=1`
	var args []any
	if orgID != "" {
		args = append(args, orgID)
		q += fmt.Sprintf(" AND org_id=$%d", len(args))
	}
	if markingID != "" {
		args = append(args, markingID)
		q += fmt.Sprintf(" AND marking_id=$%d", len(args))
	}
	q += ` ORDER BY marking_id, subject_type, subject_id`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MarkingAssignment
	for rows.Next() {
		var a MarkingAssignment
		if err := rows.Scan(&a.MarkingID, &a.OrgID, &a.SubjectType, &a.SubjectID, &a.GrantedBy, &a.ExpiresAt, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) AddMarkingAssignment(ctx context.Context, a MarkingAssignment) error {
	if a.OrgID == "" {
		a.OrgID = "default"
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.principal_marking (marking_id, org_id, subject_type, subject_id, granted_by, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (marking_id, subject_type, subject_id) DO UPDATE SET expires_at = EXCLUDED.expires_at, granted_by = EXCLUDED.granted_by`,
		a.MarkingID, a.OrgID, a.SubjectType, a.SubjectID, a.GrantedBy, a.ExpiresAt)
	return err
}

func (s *PGStore) RemoveMarkingAssignment(ctx context.Context, markingID, subjectType, subjectID string) error {
	_, err := s.Pool.Exec(ctx, `
		DELETE FROM iam.principal_marking WHERE marking_id=$1 AND subject_type=$2 AND subject_id=$3`,
		markingID, subjectType, subjectID)
	return err
}

func (s *PGStore) ListMarkingsForPrincipal(ctx context.Context, orgID, userID string, groupIDs []string) ([]string, error) {
	if orgID == "" {
		orgID = "default"
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT DISTINCT pm.marking_id
		FROM iam.principal_marking pm
		JOIN iam.marking m ON m.id = pm.marking_id
		WHERE pm.org_id = $1
		  AND (pm.expires_at IS NULL OR pm.expires_at > now())
		  AND (
		    (pm.subject_type = 'user' AND pm.subject_id = $2)
		    OR (pm.subject_type = 'group' AND pm.subject_id = ANY($3::text[]))
		  )
		ORDER BY pm.marking_id`,
		orgID, userID, nonNil(groupIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ---------- MemStore Implementation ----------

func (m *MemStore) ListMarkings(_ context.Context, orgID string) ([]Marking, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Marking
	for _, mk := range m.markings {
		if orgID != "" && mk.OrgID != orgID {
			continue
		}
		out = append(out, mk)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (m *MemStore) GetMarking(_ context.Context, id string) (*Marking, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	mk, ok := m.markings[id]
	if !ok {
		return nil, ErrNotFound
	}
	c := mk
	return &c, nil
}

func (m *MemStore) UpsertMarking(_ context.Context, mk *Marking) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *mk
	if c.OrgID == "" {
		c.OrgID = "default"
	}
	if c.Color == "" {
		c.Color = "#2563EB"
	}
	now := time.Now().UTC()
	if prev, ok := m.markings[c.ID]; ok {
		c.CreatedAt = prev.CreatedAt
	} else {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.markings[c.ID] = c
	return nil
}

func (m *MemStore) DeleteMarking(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.markings, id)
	kept := m.markingAssigns[:0]
	for _, a := range m.markingAssigns {
		if a.MarkingID != id {
			kept = append(kept, a)
		}
	}
	m.markingAssigns = kept
	return nil
}

func (m *MemStore) ListMarkingAssignments(_ context.Context, orgID, markingID string) ([]MarkingAssignment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []MarkingAssignment
	for _, a := range m.markingAssigns {
		if orgID != "" && a.OrgID != orgID {
			continue
		}
		if markingID != "" && a.MarkingID != markingID {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MarkingID != out[j].MarkingID {
			return out[i].MarkingID < out[j].MarkingID
		}
		if out[i].SubjectType != out[j].SubjectType {
			return out[i].SubjectType < out[j].SubjectType
		}
		return out[i].SubjectID < out[j].SubjectID
	})
	return out, nil
}

func (m *MemStore) AddMarkingAssignment(_ context.Context, a MarkingAssignment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a.OrgID == "" {
		a.OrgID = "default"
	}
	for _, cur := range m.markingAssigns {
		if cur.MarkingID == a.MarkingID && cur.SubjectType == a.SubjectType && cur.SubjectID == a.SubjectID {
			return nil
		}
	}
	a.CreatedAt = time.Now().UTC()
	m.markingAssigns = append(m.markingAssigns, a)
	return nil
}

func (m *MemStore) RemoveMarkingAssignment(_ context.Context, markingID, subjectType, subjectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.markingAssigns[:0]
	for _, cur := range m.markingAssigns {
		if cur.MarkingID == markingID && cur.SubjectType == subjectType && cur.SubjectID == subjectID {
			continue
		}
		kept = append(kept, cur)
	}
	m.markingAssigns = kept
	return nil
}

func (m *MemStore) ListMarkingsForPrincipal(_ context.Context, orgID, userID string, groupIDs []string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if orgID == "" {
		orgID = "default"
	}
	gset := make(map[string]bool, len(groupIDs))
	for _, gid := range groupIDs {
		gset[gid] = true
	}
	seen := map[string]bool{}
	for _, a := range m.markingAssigns {
		if a.OrgID != orgID {
			continue
		}
		if _, exists := m.markings[a.MarkingID]; !exists {
			continue
		}
		if (a.SubjectType == "user" && a.SubjectID == userID) || (a.SubjectType == "group" && gset[a.SubjectID]) {
			seen[a.MarkingID] = true
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// ---------- HTTP Handlers ----------

func (h *Handler) handleListMarkings(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := strings.TrimSpace(r.URL.Query().Get("orgId"))
	if orgID == "" && cc != nil && cc.Identity != nil {
		orgID = cc.Identity.User.OrgID
	}
	if orgID == "" {
		orgID = "default"
	}
	if orgID != cc.Identity.User.OrgID && !(h.isAdmin(r.Context()) && administersOrg(cc, orgID)) {
		writeErr(w, http.StatusForbidden, "OUTSIDE_ORGANIZATION", "markings of another organization are not visible")
		return
	}
	list, err := h.Svc.Store.ListMarkings(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	assigns, _ := h.Svc.Store.ListMarkingAssignments(r.Context(), orgID, "")
	counts := map[string]int{}
	for _, a := range assigns {
		counts[a.MarkingID]++
	}
	type markingView struct {
		Marking
		AssignmentCount int `json:"assignmentCount"`
	}
	views := make([]markingView, 0, len(list))
	for _, mk := range list {
		views = append(views, markingView{Marking: mk, AssignmentCount: counts[mk.ID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"markings": views})
}

func (h *Handler) handleUpsertMarking(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		ID          string `json:"id"`
		OrgID       string `json:"orgId"`
		Category    string `json:"category"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
		Color       string `json:"color"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if idParam := chi.URLParam(r, "id"); idParam != "" && req.ID == "" {
		req.ID = idParam
	}
	if req.Category == "" && req.Name == "" && strings.Contains(req.ID, ":") {
		req.Category, req.Name, _ = strings.Cut(req.ID, ":")
	}
	canonID, cat, name, err := CanonicalMarkingID(req.Category, req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_MARKING", err.Error())
		return
	}
	orgID := strings.TrimSpace(req.OrgID)
	if orgID == "" && cc != nil && cc.Identity != nil {
		orgID = cc.Identity.User.OrgID
	}
	if orgID == "" {
		orgID = "default"
	}
	if cur, err := h.Svc.Store.GetMarking(r.Context(), canonID); err == nil && !requireOrg(w, cc, cur.OrgID) {
		return
	}
	if !requireOrg(w, cc, orgID) {
		return
	}
	mk := &Marking{
		ID:          canonID,
		OrgID:       orgID,
		Category:    cat,
		Name:        name,
		DisplayName: firstNonEmpty(strings.TrimSpace(req.DisplayName), canonID),
		Description: strings.TrimSpace(req.Description),
		Color:       firstNonEmpty(strings.TrimSpace(req.Color), defaultMarkingColor(cat)),
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeMarkingPolicy, mk.ID, map[string]any{
		"op":          "upsert",
		"category":    mk.Category,
		"name":        mk.Name,
		"displayName": mk.DisplayName,
		"description": mk.Description,
		"color":       mk.Color,
	}, fmt.Sprintf("Upsert CBAC marking %s (%s)", mk.ID, mk.DisplayName)) {
		return
	}
	if err := h.Svc.Store.UpsertMarking(r.Context(), mk); err != nil {
		writeErr(w, http.StatusInternalServerError, "SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "marking.upsert", "marking", mk.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"category": mk.Category, "name": mk.Name})
	h.Svc.notifyIAM(r.Context(), "marking_changed:"+mk.ID)
	writeJSON(w, http.StatusOK, map[string]any{"marking": mk})
}

func (h *Handler) handleDeleteMarking(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_MARKING", "marking id is required")
		return
	}
	mk, err := h.Svc.Store.GetMarking(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "MARKING_NOT_FOUND", "marking not found")
		return
	}
	if !requireOrg(w, cc, mk.OrgID) {
		return
	}
	if h.maybeGuardSecurityChange(w, r, mk.OrgID, SecChangeMarkingPolicy, id, map[string]any{
		"op": "delete",
	}, fmt.Sprintf("Delete CBAC marking %s", id)) {
		return
	}
	if err := h.Svc.Store.DeleteMarking(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "DELETE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "marking.delete", "marking", id, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	h.Svc.notifyIAM(r.Context(), "marking_deleted:"+id)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *Handler) handleListMarkingAssignments(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	orgID := strings.TrimSpace(r.URL.Query().Get("orgId"))
	if orgID == "" && cc != nil && cc.Identity != nil {
		orgID = cc.Identity.User.OrgID
	}
	if !requireOrg(w, cc, orgID) {
		return
	}
	assigns, err := h.Svc.Store.ListMarkingAssignments(r.Context(), orgID, id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	// Resolve human-friendly subject names.
	users, _ := h.Svc.Store.ListUsers(r.Context(), orgID)
	groups, _ := h.Svc.Store.ListGroups(r.Context(), orgID)
	uMap := map[string]string{}
	for _, u := range users {
		uMap[u.ID] = u.Username
	}
	gMap := map[string]string{}
	for _, g := range groups {
		gMap[g.ID] = g.Name
	}
	for i := range assigns {
		if assigns[i].SubjectType == "user" {
			assigns[i].SubjectName = uMap[assigns[i].SubjectID]
		} else if assigns[i].SubjectType == "group" {
			assigns[i].SubjectName = gMap[assigns[i].SubjectID]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"assignments": assigns})
}

func (h *Handler) handleAddMarkingAssignment(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	mk, err := h.Svc.Store.GetMarking(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "MARKING_NOT_FOUND", "marking not found")
		return
	}
	var req struct {
		SubjectType string     `json:"subjectType"` // user | group
		SubjectID   string     `json:"subjectId"`
		ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	st := strings.ToLower(strings.TrimSpace(req.SubjectType))
	if st != "user" && st != "group" {
		writeErr(w, http.StatusBadRequest, "INVALID_SUBJECT_TYPE", "subjectType must be user or group")
		return
	}
	sid := strings.TrimSpace(req.SubjectID)
	if sid == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_SUBJECT_ID", "subjectId is required")
		return
	}
	if !requireOrg(w, cc, mk.OrgID) || !h.administeredSubject(w, r, st, sid) {
		return
	}
	a := MarkingAssignment{
		MarkingID:   mk.ID,
		OrgID:       mk.OrgID,
		SubjectType: st,
		SubjectID:   sid,
		GrantedBy:   cc.Identity.User.Username,
		ExpiresAt:   req.ExpiresAt,
	}
	if h.maybeGuardSecurityChange(w, r, mk.OrgID, SecChangeMarkingPolicy, mk.ID, map[string]any{
		"op":          "assign",
		"subjectType": st,
		"subjectId":   sid,
	}, fmt.Sprintf("Assign CBAC marking %s to %s:%s", mk.ID, st, sid)) {
		return
	}
	if err := h.Svc.Store.AddMarkingAssignment(r.Context(), a); err != nil {
		writeErr(w, http.StatusInternalServerError, "SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), mk.OrgID, cc.Identity.User.Username, "marking.assign", "marking", mk.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"subjectType": st, "subjectId": sid})
	h.Svc.notifyIAM(r.Context(), "marking_assigned:"+mk.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"assignment": a})
}

func (h *Handler) handleRemoveMarkingAssignment(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	st := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("subjectType")))
	sid := strings.TrimSpace(r.URL.Query().Get("subjectId"))
	if st == "" || sid == "" {
		var req struct {
			SubjectType string `json:"subjectType"`
			SubjectID   string `json:"subjectId"`
		}
		_ = decodeJSON(r, &req)
		if st == "" {
			st = strings.ToLower(strings.TrimSpace(req.SubjectType))
		}
		if sid == "" {
			sid = strings.TrimSpace(req.SubjectID)
		}
	}
	if st == "" || sid == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_SUBJECT", "subjectType and subjectId are required")
		return
	}
	mk, err := h.Svc.Store.GetMarking(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "MARKING_NOT_FOUND", "marking not found")
		return
	}
	if !requireOrg(w, cc, mk.OrgID) {
		return
	}
	if h.maybeGuardSecurityChange(w, r, mk.OrgID, SecChangeMarkingPolicy, id, map[string]any{
		"op":          "unassign",
		"subjectType": st,
		"subjectId":   sid,
	}, fmt.Sprintf("Revoke CBAC marking %s from %s:%s", id, st, sid)) {
		return
	}
	if err := h.Svc.Store.RemoveMarkingAssignment(r.Context(), id, st, sid); err != nil {
		writeErr(w, http.StatusInternalServerError, "DELETE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "marking.revoke", "marking", id, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"subjectType": st, "subjectId": sid})
	h.Svc.notifyIAM(r.Context(), "marking_revoked:"+id)
	writeJSON(w, http.StatusOK, map[string]any{"removed": true})
}

func defaultMarkingColor(category string) string {
	switch category {
	case MarkingCategoryClassification:
		return "#DC2626"
	case MarkingCategoryCompartment:
		return "#2563EB"
	case MarkingCategoryExportControl:
		return "#D97706"
	case MarkingCategoryOrganization:
		return "#0D9488"
	default:
		return "#475569"
	}
}
