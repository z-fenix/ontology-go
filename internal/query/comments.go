package query

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxCommentBodyLen bounds one object comment payload to prevent abuse.
	MaxCommentBodyLen = 8000
	// MaxCommentsPerObject bounds list results per object.
	MaxCommentsPerObject = 500
)

// ObjectComment is a tenant-scoped, object-level collaboration comment persisted in oms.object_comment.
type ObjectComment struct {
	ID         string     `json:"id"`
	OrgID      string     `json:"orgId,omitempty"`
	Ontology   string     `json:"ontology"`
	ObjectType string     `json:"objectType"`
	ObjectPK   string     `json:"objectPk"`
	ParentID   string     `json:"parentId,omitempty"`
	AuthorID   string     `json:"authorId"`
	AuthorName string     `json:"authorName,omitempty"`
	Body       string     `json:"body"`
	Mentions   []string   `json:"mentions"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	EditedAt   *time.Time `json:"editedAt,omitempty"`
}

// CommentStore persists object-level collaboration comments under tenant isolation.
type CommentStore interface {
	ListComments(ctx context.Context, ontology, objectType, objectPK string, limit int) ([]ObjectComment, error)
	GetComment(ctx context.Context, ontology, objectType, objectPK, commentID string) (*ObjectComment, error)
	CreateComment(ctx context.Context, c ObjectComment) (*ObjectComment, error)
	UpdateComment(ctx context.Context, ontology, objectType, objectPK, commentID, body string, mentions []string) (*ObjectComment, error)
	SoftDeleteComment(ctx context.Context, ontology, objectType, objectPK, commentID string) error
}

// PGCommentStore persists comments in PostgreSQL oms.object_comment with strict PG 19 tenant RLS.
type PGCommentStore struct {
	Pool *pgxpool.Pool
}

// NewPGCommentStore builds a PostgreSQL-backed CommentStore.
func NewPGCommentStore(pool *pgxpool.Pool) *PGCommentStore {
	if pool == nil {
		return nil
	}
	return &PGCommentStore{Pool: pool}
}

const objectCommentSelectCols = `
id, org_id, ontology, object_type, object_pk, parent_id,
author_id, author_name, body, mentions, created_at, updated_at, edited_at`

func scanObjectComment(row pgx.Row) (ObjectComment, error) {
	var c ObjectComment
	err := row.Scan(
		&c.ID, &c.OrgID, &c.Ontology, &c.ObjectType, &c.ObjectPK, &c.ParentID,
		&c.AuthorID, &c.AuthorName, &c.Body, &c.Mentions, &c.CreatedAt, &c.UpdatedAt, &c.EditedAt,
	)
	if c.Mentions == nil {
		c.Mentions = []string{}
	}
	return c, err
}

func (s *PGCommentStore) ListComments(ctx context.Context, ontology, objectType, objectPK string, limit int) ([]ObjectComment, error) {
	orgID := tenant.OrgFrom(ctx)
	if limit <= 0 || limit > MaxCommentsPerObject {
		limit = MaxCommentsPerObject
	}
	out := []ObjectComment{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+objectCommentSelectCols+`
FROM oms.object_comment
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4 AND deleted_at IS NULL
ORDER BY created_at ASC
LIMIT $5`, orgID, ontology, objectType, objectPK, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, serr := scanObjectComment(rows)
			if serr != nil {
				return serr
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGCommentStore) GetComment(ctx context.Context, ontology, objectType, objectPK, commentID string) (*ObjectComment, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ObjectComment
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanObjectComment(tx.QueryRow(ctx, `
SELECT `+objectCommentSelectCols+`
FROM oms.object_comment
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4 AND id = $5 AND deleted_at IS NULL`,
			orgID, ontology, objectType, objectPK, commentID))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "COMMENT_NOT_FOUND", "comment %q not found", commentID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGCommentStore) CreateComment(ctx context.Context, c ObjectComment) (*ObjectComment, error) {
	orgID := tenant.OrgFrom(ctx)
	if c.ID == "" {
		c.ID = "cmt_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if c.Mentions == nil {
		c.Mentions = []string{}
	}
	var out ObjectComment
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if c.ParentID != "" {
			var exists bool
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM oms.object_comment
  WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4 AND id = $5 AND deleted_at IS NULL
)`, orgID, c.Ontology, c.ObjectType, c.ObjectPK, c.ParentID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return apperr.BadRequest("INVALID_PARENT_COMMENT", "parent comment %q does not exist on %s/%s", c.ParentID, c.ObjectType, c.ObjectPK)
			}
		}
		var serr error
		out, serr = scanObjectComment(tx.QueryRow(ctx, `
INSERT INTO oms.object_comment
  (id, org_id, ontology, object_type, object_pk, parent_id, author_id, author_name, body, mentions)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
RETURNING `+objectCommentSelectCols,
			c.ID, orgID, c.Ontology, c.ObjectType, c.ObjectPK, c.ParentID,
			c.AuthorID, c.AuthorName, c.Body, c.Mentions))
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGCommentStore) UpdateComment(ctx context.Context, ontology, objectType, objectPK, commentID, body string, mentions []string) (*ObjectComment, error) {
	orgID := tenant.OrgFrom(ctx)
	if mentions == nil {
		mentions = []string{}
	}
	var out ObjectComment
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanObjectComment(tx.QueryRow(ctx, `
UPDATE oms.object_comment
SET body = $6,
    mentions = $7,
    edited_at = now(),
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4 AND id = $5 AND deleted_at IS NULL
RETURNING `+objectCommentSelectCols,
			orgID, ontology, objectType, objectPK, commentID, body, mentions))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "COMMENT_NOT_FOUND", "comment %q not found", commentID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGCommentStore) SoftDeleteComment(ctx context.Context, ontology, objectType, objectPK, commentID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE oms.object_comment
SET deleted_at = now(),
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4 AND id = $5 AND deleted_at IS NULL`,
			orgID, ontology, objectType, objectPK, commentID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "COMMENT_NOT_FOUND", "comment %q not found", commentID)
		}
		return nil
	})
}

// reCommentMention matches @userId or @group:groupName tokens preceded by start-of-line or whitespace/punctuation
// (avoiding email addresses such as alice@example.com).
var reCommentMention = regexp.MustCompile(`(?m)(?:^|[\s(\[，。、；：])@(group:[A-Za-z0-9._-]+|[A-Za-z0-9._-]+)`)

// ParseCommentMentions extracts deduplicated mention tokens, user recipients, and group recipients from comment body.
func ParseCommentMentions(body string) (all []string, users []string, groups []string) {
	seen := map[string]bool{}
	matches := reCommentMention.FindAllStringSubmatch(body, -1)
	all = make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		tok := strings.TrimRight(strings.TrimSpace(m[1]), ".,;:!?)")
		if tok == "" || seen[tok] {
			continue
		}
		seen[tok] = true
		all = append(all, tok)
		if strings.HasPrefix(strings.ToLower(tok), "group:") {
			grp := strings.TrimSpace(tok[len("group:"):])
			if grp != "" {
				groups = append(groups, grp)
			}
		} else {
			users = append(users, tok)
		}
	}
	return all, users, groups
}

func (h *Handler) requireComments(w http.ResponseWriter, r *http.Request) bool {
	if h.Service == nil || h.Service.Comments == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "COMMENTS_UNAVAILABLE", "object collaboration comments store is not configured on this service"))
		return false
	}
	return true
}

func (s *Service) isCommentAdmin(c Caller) bool {
	for _, role := range c.Roles {
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "admin", "ontology_admin", "owner", "iam:admin":
			return true
		}
	}
	for _, grp := range c.Groups {
		switch strings.ToLower(strings.TrimSpace(grp)) {
		case "admins", "ontology-admins", "platform-admins":
			return true
		}
	}
	return false
}

func callerDisplayName(c Caller) string {
	if c.Attributes != nil {
		for _, k := range []string{"displayName", "name", "fullName"} {
			if s, ok := c.Attributes[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return c.ID
}

// filterAuthorizedMentionRecipients enforces anti-exfiltration for @mentions: every mentioned user
// (and every member of a mentioned @group:<name>) must hold full visibility on the host object
// (Compass + OpenFGA viewer + RestrictedView + CBAC Markings + PBAC Purpose) before any notification
// is dispatched. Unauthorized targets are silently skipped with zero side-channel leakage.
func (h *Handler) filterAuthorizedMentionRecipients(
	ctx context.Context,
	ontName, objType, objPK, authorID string,
	users, groups []string,
) []string {
	if h == nil || h.Service == nil || (len(users) == 0 && len(groups) == 0) {
		return nil
	}
	ont, err := h.Service.ontology(ctx, nil)
	if err != nil || ont == nil {
		return nil
	}
	ot := ont.ObjectTypes[objType]
	if ot == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	rawCtx := tenant.WithOrg(context.Background(), orgID)
	if sc := objstore.ScenarioOverlayFromContext(ctx); sc != nil {
		rawCtx = objstore.WithScenarioOverlay(rawCtx, sc)
	}
	if br := tenant.BranchFrom(ctx); br != "" {
		rawCtx = tenant.WithBranch(rawCtx, br)
	}
	ref := objstore.ObjectRef{Type: ot.APIName, PK: objPK}
	found, err := h.Service.getObjects(rawCtx, ont, ot, []string{objPK}, nil)
	if err != nil {
		return nil
	}
	rawObj := found[ref]
	if rawObj == nil {
		return nil
	}

	requiresRecipientProfile := ot.Authz != nil ||
		(ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0) ||
		len(authz.ObjectEffectiveMarkings(ot, rawObj.Markings)) > 0 ||
		ot.RequirePurpose || len(ot.AllowedPurposes) > 0 ||
		h.Service.Compass != nil

	var candidates []RecipientAuthProfile
	if h.Service.RecipientAuth != nil {
		resolved, rerr := h.Service.RecipientAuth.ResolveActiveRecipients(ctx, users, groups)
		if rerr != nil {
			return nil
		}
		candidates = resolved
	} else {
		if requiresRecipientProfile {
			// Fail closed: cannot verify recipient OpenFGA/RestrictedView/Markings/PBAC without IAM resolver.
			return nil
		}
		for _, u := range users {
			u = strings.TrimSpace(u)
			if u != "" {
				candidates = append(candidates, RecipientAuthProfile{UserID: u, Clearance: "INTERNAL"})
			}
		}
	}

	var authorized []string
	seen := map[string]bool{}
	for _, rec := range candidates {
		uid := strings.TrimSpace(rec.UserID)
		if uid == "" || uid == authorID || seen[uid] {
			continue
		}
		recCaller := Caller{
			ID:                 uid,
			OrgID:              orgID,
			Kind:               "USER",
			Email:              rec.Email,
			Department:         rec.Department,
			Groups:             rec.Groups,
			Roles:              rec.Roles,
			Clearance:          rec.Clearance,
			Markings:           rec.Markings,
			AuthorizedPurposes: rec.Purposes,
			Attributes:         rec.Attributes,
		}
		if len(rec.Purposes) > 0 {
			recCaller.Purpose = rec.Purposes[0]
		}
		recCtx := callerCtx(ctx, recCaller)

		// 1. Compass ontology policy.
		if h.Service.Compass != nil {
			dec, cerr := h.Service.Compass.Evaluate(recCtx, compassguard.Subject{
				ID:       uid,
				Groups:   rec.Groups,
				Markings: rec.Markings,
				IsAdmin:  h.Service.isSavedSetAdmin(recCaller),
			}, compassguard.KindOntology, ont.APIName, ont.APIName, "")
			if cerr != nil || !dec.Allowed {
				continue
			}
		}
		// 2. PBAC Purpose check on host ObjectType.
		if ok, _ := authz.ObjectTypePermittedByPurpose(ot, rec.Purposes); !ok {
			continue
		}
		// 3. OpenFGA viewer + RestrictedView + CBAC Markings.
		vis, verr := h.Service.visibleObject(recCtx, recCaller, ot, rawObj)
		if verr != nil || !vis {
			continue
		}
		seen[uid] = true
		authorized = append(authorized, uid)
	}
	return authorized
}

func (h *Handler) emitCommentMentionNotifications(
	ctx context.Context,
	ont, objType, objPK string,
	comment *ObjectComment,
	users, groups []string,
	dedupeSuffix string,
) int {
	if h.Service == nil || h.Service.Notify == nil || comment == nil || (len(users) == 0 && len(groups) == 0) {
		return 0
	}
	authorizedUsers := h.filterAuthorizedMentionRecipients(ctx, ont, objType, objPK, comment.AuthorID, users, groups)
	if len(authorizedUsers) == 0 {
		return 0
	}
	deepLink := fmt.Sprintf("?page=object-explorer&ontology=%s&type=%s&pk=%s&tab=comments",
		url.QueryEscape(ont), url.QueryEscape(objType), url.QueryEscape(objPK))
	snippet := strings.TrimSpace(comment.Body)
	if r := []rune(snippet); len(r) > 200 {
		snippet = string(r[:200]) + "…"
	}
	author := comment.AuthorName
	if author == "" {
		author = comment.AuthorID
	}
	dedupeKey := "comment-mention:" + comment.ID
	if dedupeSuffix != "" {
		dedupeKey += ":" + dedupeSuffix
	}
	res, err := h.Service.Notify.Emit(ctx, notify.Event{
		Ontology:       ont,
		Category:       notify.CategoryCommentMention,
		Severity:       notify.SeverityInfo,
		Title:          fmt.Sprintf("%s mentioned you on %s/%s", author, objType, objPK),
		Body:           snippet,
		DeepLink:       deepLink,
		ResourceKind:   "ObjectComment",
		ResourceID:     comment.ID,
		RequesterID:    comment.AuthorID,
		ExcludeActorID: comment.AuthorID,
		RecipientUsers: authorizedUsers,
		SummaryFields: map[string]string{
			"objectType": objType,
			"objectPk":   objPK,
			"author":     author,
		},
		DedupeKey: dedupeKey,
	})
	if err != nil {
		return 0
	}
	return res.InboxCreated
}

func (h *Handler) listObjectComments(w http.ResponseWriter, r *http.Request) {
	if !h.requireComments(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	objType := chi.URLParam(r, "type")
	objPK := chi.URLParam(r, "pk")

	// Enforce OpenFGA viewer + RestrictedView + CBAC Markings + PBAC Purpose on the target object before returning any comment.
	objView, _, err := h.Service.Get(r.Context(), c, nil, objType, objPK)
	if err != nil {
		h.recordDeniedRead(r, c, "COMMENT_LIST", objType, objPK, err)
		httpx.WriteError(w, r, err)
		return
	}
	comments, err := h.Service.Comments.ListComments(callerCtx(r.Context(), c), ont, objType, objPK, MaxCommentsPerObject)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	// Audit comment reads on sensitive, marked, purpose-protected objects, or under active Break-Glass sessions.
	var ot *spec.ObjectType
	if compiled, cerr := h.Service.ontology(r.Context(), nil); cerr == nil && compiled != nil {
		ot = compiled.ObjectTypes[objType]
	}
	otSens := objectTypeSensitivity(ot)
	needAudit := c.EmergencySessionID != "" ||
		len(objView.Markings) > 0 ||
		(ot != nil && (ot.RequirePurpose || len(ot.AllowedPurposes) > 0)) ||
		strings.EqualFold(otSens, "CONFIDENTIAL") ||
		strings.EqualFold(otSens, "RESTRICTED")
	if needAudit {
		if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
			Channel:            "comments",
			Operation:          "COMMENT_LIST",
			ObjectType:         objType,
			ObjectPK:           objPK,
			Sensitivity:        otSens,
			Markings:           objView.Markings,
			PurposeID:          c.Purpose,
			EmergencySessionID: c.EmergencySessionID,
			ReturnedCount:      len(comments),
			SamplePKs:          []string{objPK},
			Outcome:            "ALLOWED",
		}) {
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"comments": comments})
}

func (h *Handler) createObjectComment(w http.ResponseWriter, r *http.Request) {
	if !h.requireComments(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	objType := chi.URLParam(r, "type")
	objPK := chi.URLParam(r, "pk")

	// Enforce OpenFGA viewer + RestrictedView + CBAC Markings on the target object before accepting a comment.
	if _, _, err := h.Service.Get(r.Context(), c, nil, objType, objPK); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req struct {
		Body     string `json:"body"`
		ParentID string `json:"parentId,omitempty"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		httpx.WriteError(w, r, apperr.BadRequest("EMPTY_COMMENT", "comment body is required"))
		return
	}
	if len([]rune(body)) > MaxCommentBodyLen {
		httpx.WriteError(w, r, apperr.BadRequest("COMMENT_TOO_LONG", "comment body exceeds maximum of %d characters", MaxCommentBodyLen))
		return
	}

	mentions, users, groups := ParseCommentMentions(body)
	ctx := callerCtx(r.Context(), c)
	created, err := h.Service.Comments.CreateComment(ctx, ObjectComment{
		Ontology:   ont,
		ObjectType: objType,
		ObjectPK:   objPK,
		ParentID:   strings.TrimSpace(req.ParentID),
		AuthorID:   c.ID,
		AuthorName: callerDisplayName(c),
		Body:       body,
		Mentions:   mentions,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	notified := h.emitCommentMentionNotifications(ctx, ont, objType, objPK, created, users, groups, "")
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"comment":       created,
		"notifiedCount": notified,
	})
}

func (h *Handler) updateObjectComment(w http.ResponseWriter, r *http.Request) {
	if !h.requireComments(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	objType := chi.URLParam(r, "type")
	objPK := chi.URLParam(r, "pk")
	commentID := chi.URLParam(r, "commentId")

	if _, _, err := h.Service.Get(r.Context(), c, nil, objType, objPK); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx := callerCtx(r.Context(), c)
	existing, err := h.Service.Comments.GetComment(ctx, ont, objType, objPK, commentID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if existing.AuthorID != c.ID && !h.Service.isCommentAdmin(c) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "COMMENT_FORBIDDEN", "only the comment author or an ontology administrator may edit this comment"))
		return
	}

	var req struct {
		Body string `json:"body"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		httpx.WriteError(w, r, apperr.BadRequest("EMPTY_COMMENT", "comment body is required"))
		return
	}
	if len([]rune(body)) > MaxCommentBodyLen {
		httpx.WriteError(w, r, apperr.BadRequest("COMMENT_TOO_LONG", "comment body exceeds maximum of %d characters", MaxCommentBodyLen))
		return
	}

	mentions, users, groups := ParseCommentMentions(body)
	updated, err := h.Service.Comments.UpdateComment(ctx, ont, objType, objPK, commentID, body, mentions)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	// Notify only newly added @mentions on edit.
	var newUsers, newGroups []string
	for _, u := range users {
		if !slices.Contains(existing.Mentions, u) {
			newUsers = append(newUsers, u)
		}
	}
	for _, g := range groups {
		if !slices.Contains(existing.Mentions, "group:"+g) {
			newGroups = append(newGroups, g)
		}
	}
	notified := h.emitCommentMentionNotifications(ctx, ont, objType, objPK, updated, newUsers, newGroups, fmt.Sprintf("edit-%d", time.Now().UnixNano()))
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"comment":       updated,
		"notifiedCount": notified,
	})
}

func (h *Handler) deleteObjectComment(w http.ResponseWriter, r *http.Request) {
	if !h.requireComments(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	objType := chi.URLParam(r, "type")
	objPK := chi.URLParam(r, "pk")
	commentID := chi.URLParam(r, "commentId")

	if _, _, err := h.Service.Get(r.Context(), c, nil, objType, objPK); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx := callerCtx(r.Context(), c)
	existing, err := h.Service.Comments.GetComment(ctx, ont, objType, objPK, commentID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if existing.AuthorID != c.ID && !h.Service.isCommentAdmin(c) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "COMMENT_FORBIDDEN", "only the comment author or an ontology administrator may delete this comment"))
		return
	}
	if err := h.Service.Comments.SoftDeleteComment(ctx, ont, objType, objPK, commentID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": commentID})
}
