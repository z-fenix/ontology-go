package action

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	DelegationStatusUpcoming = "UPCOMING"
	DelegationStatusActive   = "ACTIVE"
	DelegationStatusExpired  = "EXPIRED"
	DelegationStatusRevoked  = "REVOKED"
	MaxDelegationDuration    = 90 * 24 * time.Hour
)

// ApprovalDelegation grants temporary single-hop approval authority from DelegatorID to DelegateID.
type ApprovalDelegation struct {
	ID              string     `json:"id"`
	OrgID           string     `json:"orgId,omitempty"`
	DelegatorID     string     `json:"delegatorId"`
	DelegatorGroups []string   `json:"delegatorGroups,omitempty"`
	DelegateID      string     `json:"delegateId"`
	Ontologies      []string   `json:"ontologies,omitempty"`
	ActionTypes     []string   `json:"actionTypes,omitempty"`
	StartsAt        time.Time  `json:"startsAt"`
	EndsAt          time.Time  `json:"endsAt"`
	Reason          string     `json:"reason,omitempty"`
	Status          string     `json:"status"`                    // ACTIVE | REVOKED (stored)
	EffectiveStatus string     `json:"effectiveStatus,omitempty"` // UPCOMING | ACTIVE | EXPIRED | REVOKED
	CreatedAt       time.Time  `json:"createdAt"`
	RevokedAt       *time.Time `json:"revokedAt,omitempty"`
}

func computeDelegationEffectiveStatus(d *ApprovalDelegation, now time.Time) string {
	if d == nil {
		return ""
	}
	if d.Status == DelegationStatusRevoked {
		return DelegationStatusRevoked
	}
	if now.Before(d.StartsAt) {
		return DelegationStatusUpcoming
	}
	if !now.Before(d.EndsAt) {
		return DelegationStatusExpired
	}
	return DelegationStatusActive
}

func stripPlatformAdminGroups(groups []string) []string {
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		gn := strings.TrimSpace(g)
		if gn == "" || strings.EqualFold(gn, "platform_admin") || strings.EqualFold(gn, "sys_admin") {
			continue
		}
		if !slices.Contains(out, gn) {
			out = append(out, gn)
		}
	}
	return out
}

// CreateApprovalDelegationRequest opens a new single-hop approval vacation delegation.
type CreateApprovalDelegationRequest struct {
	DelegatorID string    `json:"delegatorId,omitempty"` // optional; defaults to caller (admin-only override)
	DelegateID  string    `json:"delegateId"`
	Ontologies  []string  `json:"ontologies,omitempty"`
	ActionTypes []string  `json:"actionTypes,omitempty"`
	StartsAt    time.Time `json:"startsAt"`
	EndsAt      time.Time `json:"endsAt"`
	Reason      string    `json:"reason,omitempty"`
}

// ApprovalDelegationStore persists single-hop approval vacation delegations.
type ApprovalDelegationStore interface {
	Create(ctx context.Context, d *ApprovalDelegation) error
	Get(ctx context.Context, id string) (*ApprovalDelegation, error)
	List(ctx context.Context, userID string, includeAll bool) ([]*ApprovalDelegation, error)
	Revoke(ctx context.Context, id string, now time.Time) (*ApprovalDelegation, error)
	FindActiveForDelegate(ctx context.Context, delegateID, ontology, actionType string, now time.Time) ([]*ApprovalDelegation, error)
	FindActiveForDelegators(ctx context.Context, delegatorIDs []string, ontology, actionType string, now time.Time) ([]*ApprovalDelegation, error)
	FindOverlapping(ctx context.Context, startsAt, endsAt time.Time) ([]*ApprovalDelegation, error)
	ResolveUserGroups(ctx context.Context, userID string, fallbackGroups []string) ([]string, bool, error)
}

// PGApprovalDelegationStore implements ApprovalDelegationStore over PostgreSQL edits.approval_delegation.
type PGApprovalDelegationStore struct {
	DB *pgxpool.Pool
}

func (s *PGApprovalDelegationStore) Create(ctx context.Context, d *ApprovalDelegation) error {
	orgID := tenant.OrgFrom(ctx)
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO edits.approval_delegation
  (id, org_id, delegator_id, delegator_groups, delegate_id, ontologies, action_types, starts_at, ends_at, reason, status, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			d.ID, orgID, d.DelegatorID, nonNilStringSlice(d.DelegatorGroups), d.DelegateID,
			nonNilStringSlice(d.Ontologies), nonNilStringSlice(d.ActionTypes),
			d.StartsAt, d.EndsAt, d.Reason, d.Status, d.CreatedAt)
		return err
	})
}

const approvalDelegationCols = `id, org_id, delegator_id, delegator_groups, delegate_id, ontologies, action_types, starts_at, ends_at, reason, status, created_at, revoked_at`

func scanApprovalDelegation(row pgx.Row) (*ApprovalDelegation, error) {
	var d ApprovalDelegation
	if err := row.Scan(&d.ID, &d.OrgID, &d.DelegatorID, &d.DelegatorGroups, &d.DelegateID,
		&d.Ontologies, &d.ActionTypes, &d.StartsAt, &d.EndsAt, &d.Reason, &d.Status, &d.CreatedAt, &d.RevokedAt); err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *PGApprovalDelegationStore) Get(ctx context.Context, id string) (*ApprovalDelegation, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ApprovalDelegation
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rec, err := scanApprovalDelegation(tx.QueryRow(ctx, `
SELECT `+approvalDelegationCols+`
FROM edits.approval_delegation
WHERE org_id = $1 AND id = $2`, orgID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = rec
		return err
	})
	return out, err
}

func (s *PGApprovalDelegationStore) List(ctx context.Context, userID string, includeAll bool) ([]*ApprovalDelegation, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []*ApprovalDelegation{}
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		var (
			rows pgx.Rows
			err  error
		)
		if includeAll {
			rows, err = tx.Query(ctx, `
SELECT `+approvalDelegationCols+`
FROM edits.approval_delegation
WHERE org_id = $1
ORDER BY created_at DESC LIMIT 200`, orgID)
		} else {
			rows, err = tx.Query(ctx, `
SELECT `+approvalDelegationCols+`
FROM edits.approval_delegation
WHERE org_id = $1 AND (delegator_id = $2 OR delegate_id = $2)
ORDER BY created_at DESC LIMIT 200`, orgID, userID)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanApprovalDelegation(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGApprovalDelegationStore) Revoke(ctx context.Context, id string, now time.Time) (*ApprovalDelegation, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ApprovalDelegation
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rec, err := scanApprovalDelegation(tx.QueryRow(ctx, `
UPDATE edits.approval_delegation
SET status = 'REVOKED', revoked_at = $3
WHERE org_id = $1 AND id = $2
RETURNING `+approvalDelegationCols, orgID, id, now))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = rec
		return err
	})
	return out, err
}

func (s *PGApprovalDelegationStore) FindActiveForDelegate(ctx context.Context, delegateID, ontology, actionType string, now time.Time) ([]*ApprovalDelegation, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalDelegation
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+approvalDelegationCols+`
FROM edits.approval_delegation
WHERE org_id = $1 AND delegate_id = $2 AND status = 'ACTIVE'
  AND starts_at <= $3 AND ends_at > $3
  AND (cardinality(ontologies) = 0 OR $4 = '' OR $4 = ANY(ontologies))
  AND (cardinality(action_types) = 0 OR $5 = '' OR $5 = ANY(action_types))
ORDER BY created_at ASC`, orgID, delegateID, now, ontology, actionType)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanApprovalDelegation(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGApprovalDelegationStore) FindActiveForDelegators(ctx context.Context, delegatorIDs []string, ontology, actionType string, now time.Time) ([]*ApprovalDelegation, error) {
	if len(delegatorIDs) == 0 {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalDelegation
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+approvalDelegationCols+`
FROM edits.approval_delegation
WHERE org_id = $1 AND delegator_id = ANY($2) AND status = 'ACTIVE'
  AND starts_at <= $3 AND ends_at > $3
  AND (cardinality(ontologies) = 0 OR $4 = '' OR $4 = ANY(ontologies))
  AND (cardinality(action_types) = 0 OR $5 = '' OR $5 = ANY(action_types))
ORDER BY created_at ASC`, orgID, delegatorIDs, now, ontology, actionType)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanApprovalDelegation(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGApprovalDelegationStore) FindOverlapping(ctx context.Context, startsAt, endsAt time.Time) ([]*ApprovalDelegation, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalDelegation
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+approvalDelegationCols+`
FROM edits.approval_delegation
WHERE org_id = $1 AND status = 'ACTIVE'
  AND starts_at < $3 AND ends_at > $2`, orgID, startsAt, endsAt)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanApprovalDelegation(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// ResolveUserGroups loads live active IAM groups for userID when userID exists in iam.user;
// if userID is disabled/deleted in iam.user, returns active=false so delegation fails closed.
// When iam.user has no row (e.g. external OIDC / header dev mode), falls back to fallbackGroups.
func (s *PGApprovalDelegationStore) ResolveUserGroups(ctx context.Context, userID string, fallbackGroups []string) ([]string, bool, error) {
	if s.DB == nil {
		return slices.Clone(fallbackGroups), true, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var groups []string
	active := true
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `
SELECT status FROM iam.user
WHERE org_id = $1 AND (username = $2 OR id = $2)
LIMIT 1`, orgID, userID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			groups = slices.Clone(fallbackGroups)
			return nil
		}
		if err != nil {
			// If iam.user is unavailable in an isolated test schema, fall back cleanly.
			groups = slices.Clone(fallbackGroups)
			return nil
		}
		if strings.ToUpper(status) != "ACTIVE" {
			active = false
			return nil
		}
		rows, err := tx.Query(ctx, `
SELECT DISTINCT g.name
FROM iam.user u
JOIN iam.group g ON g.org_id = u.org_id
LEFT JOIN iam.user_group ug ON ug.user_id = u.id AND ug.group_id = g.id
WHERE u.org_id = $1 AND (u.username = $2 OR u.id = $2)
  AND (ug.user_id IS NOT NULL OR u.primary_group_id = g.id)`, orgID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var gname string
			if err := rows.Scan(&gname); err != nil {
				return err
			}
			groups = append(groups, gname)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// Keep fallback groups only if user has no explicit IAM groups (e.g. header-injected groups in tests).
		if len(groups) == 0 && len(fallbackGroups) > 0 {
			groups = slices.Clone(fallbackGroups)
		}
		return nil
	})
	return groups, active, err
}

// ---------- In-Memory ApprovalDelegationStore ----------

type MemApprovalDelegationStore struct {
	mu    sync.Mutex
	items map[string]*ApprovalDelegation
}

func NewMemApprovalDelegationStore() *MemApprovalDelegationStore {
	return &MemApprovalDelegationStore{items: map[string]*ApprovalDelegation{}}
}

func cloneDelegation(d *ApprovalDelegation) *ApprovalDelegation {
	if d == nil {
		return nil
	}
	cp := *d
	cp.DelegatorGroups = slices.Clone(d.DelegatorGroups)
	cp.Ontologies = slices.Clone(d.Ontologies)
	cp.ActionTypes = slices.Clone(d.ActionTypes)
	if d.RevokedAt != nil {
		t := *d.RevokedAt
		cp.RevokedAt = &t
	}
	return &cp
}

func (m *MemApprovalDelegationStore) Create(ctx context.Context, d *ApprovalDelegation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneDelegation(d)
	cp.OrgID = tenant.OrgFrom(ctx)
	m.items[cp.OrgID+":"+cp.ID] = cp
	return nil
}

func (m *MemApprovalDelegationStore) Get(ctx context.Context, id string) (*ApprovalDelegation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneDelegation(m.items[tenant.OrgFrom(ctx)+":"+id]), nil
}

func (m *MemApprovalDelegationStore) List(ctx context.Context, userID string, includeAll bool) ([]*ApprovalDelegation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := []*ApprovalDelegation{}
	for _, d := range m.items {
		if d.OrgID != orgID {
			continue
		}
		if !includeAll && d.DelegatorID != userID && d.DelegateID != userID {
			continue
		}
		out = append(out, cloneDelegation(d))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemApprovalDelegationStore) Revoke(ctx context.Context, id string, now time.Time) (*ApprovalDelegation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.items[tenant.OrgFrom(ctx)+":"+id]
	if d == nil {
		return nil, nil
	}
	d.Status = DelegationStatusRevoked
	t := now.UTC()
	d.RevokedAt = &t
	return cloneDelegation(d), nil
}

func delegationMatches(d *ApprovalDelegation, ontology, actionType string, now time.Time) bool {
	if d.Status != DelegationStatusActive {
		return false
	}
	if now.Before(d.StartsAt) || !now.Before(d.EndsAt) {
		return false
	}
	if len(d.Ontologies) > 0 && ontology != "" && !slices.Contains(d.Ontologies, ontology) {
		return false
	}
	if len(d.ActionTypes) > 0 && actionType != "" && !slices.Contains(d.ActionTypes, actionType) {
		return false
	}
	return true
}

func (m *MemApprovalDelegationStore) FindActiveForDelegate(ctx context.Context, delegateID, ontology, actionType string, now time.Time) ([]*ApprovalDelegation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalDelegation
	for _, d := range m.items {
		if d.OrgID == orgID && d.DelegateID == delegateID && delegationMatches(d, ontology, actionType, now) {
			out = append(out, cloneDelegation(d))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemApprovalDelegationStore) FindActiveForDelegators(ctx context.Context, delegatorIDs []string, ontology, actionType string, now time.Time) ([]*ApprovalDelegation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalDelegation
	for _, d := range m.items {
		if d.OrgID == orgID && slices.Contains(delegatorIDs, d.DelegatorID) && delegationMatches(d, ontology, actionType, now) {
			out = append(out, cloneDelegation(d))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (m *MemApprovalDelegationStore) FindOverlapping(ctx context.Context, startsAt, endsAt time.Time) ([]*ApprovalDelegation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalDelegation
	for _, d := range m.items {
		if d.OrgID == orgID && d.Status == DelegationStatusActive && d.StartsAt.Before(endsAt) && d.EndsAt.After(startsAt) {
			out = append(out, cloneDelegation(d))
		}
	}
	return out, nil
}

func (m *MemApprovalDelegationStore) ResolveUserGroups(_ context.Context, _ string, fallbackGroups []string) ([]string, bool, error) {
	return slices.Clone(fallbackGroups), true, nil
}

func nonNilStringSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if v := strings.TrimSpace(s); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// ---------- Engine Delegation Operations ----------

func (e *Engine) requireDelegations() (ApprovalDelegationStore, error) {
	if e.Delegations == nil {
		return nil, apperr.New(http.StatusNotImplemented, "DELEGATIONS_UNAVAILABLE", "approval delegations are not configured on this service")
	}
	return e.Delegations, nil
}

// CreateApprovalDelegation registers a single-hop, non-transitive vacation delegation.
func (e *Engine) CreateApprovalDelegation(ctx context.Context, actor Actor, req CreateApprovalDelegationRequest) (*ApprovalDelegation, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireDelegations()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	caller := person(actor)
	delegatorID := strings.TrimSpace(req.DelegatorID)
	if delegatorID == "" {
		delegatorID = caller
	}
	// Users may only delegate their own approvals; platform administrators cannot create delegations on behalf of others.
	if delegatorID != caller {
		return nil, apperr.New(http.StatusForbidden, "DELEGATION_FORBIDDEN",
			"you can only create approval delegations for yourself")
	}
	delegateID := strings.TrimSpace(req.DelegateID)
	if delegateID == "" {
		return nil, apperr.BadRequest("INVALID_DELEGATION", "delegateId is required")
	}
	if delegateID == delegatorID {
		return nil, apperr.BadRequest("INVALID_DELEGATION", "cannot delegate approvals to yourself")
	}
	if _, active, rerr := st.ResolveUserGroups(ctx, delegateID, nil); rerr != nil {
		return nil, rerr
	} else if !active {
		return nil, apperr.BadRequest("DELEGATE_INACTIVE", "delegate user %q is not active", delegateID)
	}
	now := e.nowTime()
	startsAt := req.StartsAt.UTC()
	endsAt := req.EndsAt.UTC()
	if startsAt.IsZero() {
		startsAt = now
	}
	if endsAt.IsZero() || !endsAt.After(startsAt) {
		return nil, apperr.BadRequest("INVALID_DELEGATION", "endsAt must be strictly after startsAt")
	}
	if !endsAt.After(now) {
		return nil, apperr.BadRequest("INVALID_DELEGATION", "endsAt must be in the future")
	}
	if endsAt.Sub(startsAt) > MaxDelegationDuration {
		return nil, apperr.BadRequest("DELEGATION_DURATION_EXCEEDED", "approval delegation duration must not exceed 90 days")
	}
	reason := strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(reason) > 500 {
		return nil, apperr.BadRequest("INVALID_DELEGATION", "delegation reason must not exceed 500 characters")
	}

	// Enforce strict single-hop non-transitive & anti-cycle invariant across overlapping active windows.
	overlapping, err := st.FindOverlapping(ctx, startsAt, endsAt)
	if err != nil {
		return nil, err
	}
	for _, existing := range overlapping {
		if existing.DelegatorID == delegateID || existing.DelegateID == delegatorID {
			return nil, apperr.New(http.StatusConflict, "DELEGATION_CHAIN_FORBIDDEN",
				"multi-hop or cyclic approval delegations are forbidden (%s -> %s conflicts with active delegation %s: %s -> %s)",
				delegatorID, delegateID, existing.ID, existing.DelegatorID, existing.DelegateID).
				WithDetails(map[string]any{
					"delegatorId":            delegatorID,
					"delegateId":             delegateID,
					"conflictingDelegation":  existing.ID,
					"conflictingDelegatorId": existing.DelegatorID,
					"conflictingDelegateId":  existing.DelegateID,
				})
		}
	}

	delegatorGroups := stripPlatformAdminGroups(actor.Groups)

	rec := &ApprovalDelegation{
		ID:              "del_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:           tenant.OrgFrom(ctx),
		DelegatorID:     delegatorID,
		DelegatorGroups: delegatorGroups,
		DelegateID:      delegateID,
		Ontologies:      nonNilStringSlice(req.Ontologies),
		ActionTypes:     nonNilStringSlice(req.ActionTypes),
		StartsAt:        startsAt,
		EndsAt:          endsAt,
		Reason:          reason,
		Status:          DelegationStatusActive,
		CreatedAt:       now,
	}
	rec.EffectiveStatus = computeDelegationEffectiveStatus(rec, now)
	if err := st.Create(ctx, rec); err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "DELEGATION_CREATE_FAILED", "cannot create approval delegation").Wrap(err)
	}
	e.notifyDelegationChange(ctx, rec, caller, false)
	return rec, nil
}

// ListApprovalDelegations lists delegations involving actor (or all org delegations for admins).
func (e *Engine) ListApprovalDelegations(ctx context.Context, actor Actor) ([]*ApprovalDelegation, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireDelegations()
	if err != nil {
		return nil, err
	}
	list, err := st.List(ctx, person(actor), isAdminActor(actor))
	if err != nil {
		return nil, err
	}
	now := e.nowTime()
	for _, d := range list {
		d.EffectiveStatus = computeDelegationEffectiveStatus(d, now)
	}
	return list, nil
}

// RevokeApprovalDelegation revokes an active delegation (permitted for delegator, delegate, or admin).
func (e *Engine) RevokeApprovalDelegation(ctx context.Context, actor Actor, id string) (*ApprovalDelegation, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireDelegations()
	if err != nil {
		return nil, err
	}
	cur, err := st.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, apperr.NotFound("approval delegation %q not found", id)
	}
	caller := person(actor)
	if cur.DelegatorID != caller && cur.DelegateID != caller && !isAdminActor(actor) {
		return nil, apperr.New(http.StatusForbidden, "DELEGATION_FORBIDDEN", "not allowed to revoke delegation %q", id)
	}
	now := e.nowTime()
	updated, err := st.Revoke(ctx, id, now)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, apperr.NotFound("approval delegation %q not found", id)
	}
	updated.EffectiveStatus = computeDelegationEffectiveStatus(updated, now)
	e.notifyDelegationChange(ctx, updated, caller, true)
	return updated, nil
}

func (e *Engine) notifyDelegationChange(ctx context.Context, d *ApprovalDelegation, actorID string, revoked bool) {
	if e == nil || e.Notify == nil || d == nil {
		return
	}
	var recipients []string
	var title, body string
	if !revoked {
		recipients = []string{d.DelegateID}
		title = fmt.Sprintf("新的审批委托：%s 委托您代办审批", d.DelegatorID)
		body = fmt.Sprintf("%s 将 %s 至 %s 的审批委托给您代办。", d.DelegatorID, d.StartsAt.Format("2006-01-02 15:04"), d.EndsAt.Format("2006-01-02 15:04"))
	} else {
		title = fmt.Sprintf("审批委托已撤销：%s → %s", d.DelegatorID, d.DelegateID)
		body = fmt.Sprintf("%s 撤销了 %s 至 %s 的审批委托。", actorID, d.DelegatorID, d.DelegateID)
		if actorID != d.DelegateID {
			recipients = append(recipients, d.DelegateID)
		}
		if actorID != d.DelegatorID {
			recipients = append(recipients, d.DelegatorID)
		}
	}
	if len(recipients) == 0 {
		return
	}
	e.emitNotification(ctx, notify.Event{
		Category:       notify.CategoryActionApproval,
		Severity:       notify.SeverityInfo,
		Title:          title,
		Body:           body,
		DeepLink:       "?page=approvals&tab=delegations",
		ResourceKind:   "ApprovalDelegation",
		ResourceID:     d.ID,
		RequesterID:    actorID,
		ExcludeActorID: actorID,
		RecipientUsers: recipients,
		DedupeKey:      fmt.Sprintf("delegation:%s:%v", d.ID, revoked),
	})
}

// ---------- HTTP Handlers for Approval Delegations ----------

func (h *Handler) listApprovalDelegations(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepareActor(w, r)
	if !ok {
		return
	}
	list, err := h.Engine.ListApprovalDelegations(r.Context(), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"delegations": list})
}

func (h *Handler) createApprovalDelegation(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepareActor(w, r)
	if !ok {
		return
	}
	var req CreateApprovalDelegationRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Engine.CreateApprovalDelegation(r.Context(), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) revokeApprovalDelegation(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepareActor(w, r)
	if !ok {
		return
	}
	rec, err := h.Engine.RevokeApprovalDelegation(r.Context(), actor, chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}
