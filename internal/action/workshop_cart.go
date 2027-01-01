package action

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
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const maxWorkshopCartItems = 1000

// ErrCartVersionConflict signals an optimistic concurrency mismatch on edits.workshop_action_cart.
var ErrCartVersionConflict = errors.New("workshop action cart version conflict")

// ErrCartNotFound signals that no matching visible cart exists.
var ErrCartNotFound = errors.New("workshop action cart not found")

// WorkshopCartItem is one staged action invocation saved inside a persistent collaborative cart.
type WorkshopCartItem struct {
	ID         string         `json:"id"`
	ActionType string         `json:"actionType"`
	StepID     string         `json:"stepId,omitempty"`
	Label      string         `json:"label,omitempty"`
	Parameters map[string]any `json:"parameters"`
	AddedBy    string         `json:"addedBy,omitempty"`
	AddedAt    string         `json:"addedAt,omitempty"`
}

// WorkshopActionCart mirrors one row in edits.workshop_action_cart.
type WorkshopActionCart struct {
	ID            string             `json:"id"`
	OrgID         string             `json:"orgId,omitempty"`
	Ontology      string             `json:"ontology"`
	Branch        string             `json:"branch"`
	AppAPIName    string             `json:"appApiName"`
	ScenarioID    string             `json:"scenarioId"`
	OwnerID       string             `json:"ownerId"`
	Collaborators []string           `json:"collaborators"`
	Items         []WorkshopCartItem `json:"items"`
	Version       int64              `json:"version"`
	CreatedAt     time.Time          `json:"createdAt"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}

// WorkshopCartSummary summarizes a collaborative cart visible to the caller in the same org/app/scenario.
type WorkshopCartSummary struct {
	ID            string    `json:"id"`
	OwnerID       string    `json:"ownerId"`
	Collaborators []string  `json:"collaborators"`
	ItemCount     int       `json:"itemCount"`
	Version       int64     `json:"version"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// WorkshopCartStore persists collaborative Workshop action carts under tenant RLS.
type WorkshopCartStore interface {
	ListVisibleCarts(ctx context.Context, ontology, branch, appAPIName, scenarioID, userID string) ([]WorkshopActionCart, error)
	GetCartByID(ctx context.Context, ontology, branch, appAPIName, cartID string) (*WorkshopActionCart, error)
	UpsertCart(ctx context.Context, cart WorkshopActionCart, expectedVersion *int64) (*WorkshopActionCart, *WorkshopActionCart, error)
	DeleteCart(ctx context.Context, ontology, branch, appAPIName, cartID string) error
}

func newWorkshopCartID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "cart_" + hex.EncodeToString(b[:])
}

func normalizeCollaborators(ownerID string, in []string) []string {
	seen := map[string]bool{strings.TrimSpace(ownerID): true}
	out := make([]string, 0, len(in))
	for _, c := range in {
		v := strings.TrimSpace(c)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func canAccessWorkshopCart(userID string, cart *WorkshopActionCart) bool {
	if cart == nil || userID == "" {
		return false
	}
	return cart.OwnerID == userID || slices.Contains(cart.Collaborators, userID)
}

// ---------- PostgreSQL WorkshopCartStore ----------

// PGWorkshopCartStore implements WorkshopCartStore over edits.workshop_action_cart (PG 19 RLS).
type PGWorkshopCartStore struct {
	Pool *pgxpool.Pool
}

func scanWorkshopCart(row pgx.Row) (*WorkshopActionCart, error) {
	var c WorkshopActionCart
	var itemsRaw []byte
	if err := row.Scan(
		&c.ID, &c.OrgID, &c.Ontology, &c.Branch, &c.AppAPIName, &c.ScenarioID,
		&c.OwnerID, &c.Collaborators, &itemsRaw, &c.Version, &c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if c.Collaborators == nil {
		c.Collaborators = []string{}
	}
	c.Items = []WorkshopCartItem{}
	if len(itemsRaw) > 0 && string(itemsRaw) != "null" {
		_ = json.Unmarshal(itemsRaw, &c.Items)
	}
	return &c, nil
}

const workshopCartCols = `id, org_id, ontology, branch, app_api_name, scenario_id, owner_id, collaborators, items_json, version, created_at, updated_at`

func (s *PGWorkshopCartStore) ListVisibleCarts(ctx context.Context, ontology, branch, appAPIName, scenarioID, userID string) ([]WorkshopActionCart, error) {
	orgID := tenant.OrgFrom(ctx)
	branch = tenant.NormalizeBranch(branch)
	out := make([]WorkshopActionCart, 0)
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+workshopCartCols+`
FROM edits.workshop_action_cart
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND app_api_name = $4 AND scenario_id = $5
  AND (owner_id = $6 OR $6 = ANY(collaborators))
ORDER BY CASE WHEN owner_id = $6 THEN 0 ELSE 1 END ASC, updated_at DESC`,
			orgID, ontology, branch, appAPIName, scenarioID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, serr := scanWorkshopCart(rows)
			if serr != nil {
				return serr
			}
			out = append(out, *c)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGWorkshopCartStore) GetCartByID(ctx context.Context, ontology, branch, appAPIName, cartID string) (*WorkshopActionCart, error) {
	orgID := tenant.OrgFrom(ctx)
	branch = tenant.NormalizeBranch(branch)
	var out *WorkshopActionCart
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		c, qerr := scanWorkshopCart(tx.QueryRow(ctx, `
SELECT `+workshopCartCols+`
FROM edits.workshop_action_cart
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND app_api_name = $4 AND id = $5`,
			orgID, ontology, branch, appAPIName, cartID))
		if qerr != nil {
			return qerr
		}
		out = c
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCartNotFound
	}
	return out, err
}

func (s *PGWorkshopCartStore) UpsertCart(ctx context.Context, cart WorkshopActionCart, expectedVersion *int64) (*WorkshopActionCart, *WorkshopActionCart, error) {
	orgID := tenant.OrgFrom(ctx)
	cart.OrgID = orgID
	cart.Branch = tenant.NormalizeBranch(cart.Branch)
	if cart.Items == nil {
		cart.Items = []WorkshopCartItem{}
	}
	cart.Collaborators = normalizeCollaborators(cart.OwnerID, cart.Collaborators)
	itemsJSON, err := json.Marshal(cart.Items)
	if err != nil {
		return nil, nil, err
	}

	var saved, conflict *WorkshopActionCart
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var existing *WorkshopActionCart
		var qerr error
		if cart.ID != "" {
			existing, qerr = scanWorkshopCart(tx.QueryRow(ctx, `
SELECT `+workshopCartCols+`
FROM edits.workshop_action_cart
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND app_api_name = $4 AND id = $5
FOR UPDATE`,
				orgID, cart.Ontology, cart.Branch, cart.AppAPIName, cart.ID))
		} else {
			existing, qerr = scanWorkshopCart(tx.QueryRow(ctx, `
SELECT `+workshopCartCols+`
FROM edits.workshop_action_cart
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND app_api_name = $4 AND scenario_id = $5 AND owner_id = $6
FOR UPDATE`,
				orgID, cart.Ontology, cart.Branch, cart.AppAPIName, cart.ScenarioID, cart.OwnerID))
		}
		if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		if existing == nil {
			if expectedVersion != nil && *expectedVersion > 0 {
				return ErrCartVersionConflict
			}
			if cart.ID == "" {
				cart.ID = newWorkshopCartID()
			}
			c, ierr := scanWorkshopCart(tx.QueryRow(ctx, `
INSERT INTO edits.workshop_action_cart
  (id, org_id, ontology, branch, app_api_name, scenario_id, owner_id, collaborators, items_json, version)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,1)
RETURNING `+workshopCartCols,
				cart.ID, orgID, cart.Ontology, cart.Branch, cart.AppAPIName, cart.ScenarioID,
				cart.OwnerID, cart.Collaborators, string(itemsJSON)))
			if ierr != nil {
				return ierr
			}
			saved = c
			return nil
		}

		if expectedVersion != nil && existing.Version != *expectedVersion {
			conflict = existing
			return ErrCartVersionConflict
		}
		c, uerr := scanWorkshopCart(tx.QueryRow(ctx, `
UPDATE edits.workshop_action_cart
SET collaborators = $3,
    items_json = $4::jsonb,
    version = version + 1,
    updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING `+workshopCartCols,
			orgID, existing.ID, cart.Collaborators, string(itemsJSON)))
		if uerr != nil {
			return uerr
		}
		saved = c
		return nil
	})
	return saved, conflict, err
}

func (s *PGWorkshopCartStore) DeleteCart(ctx context.Context, ontology, branch, appAPIName, cartID string) error {
	orgID := tenant.OrgFrom(ctx)
	branch = tenant.NormalizeBranch(branch)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
DELETE FROM edits.workshop_action_cart
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND app_api_name = $4 AND id = $5`,
			orgID, ontology, branch, appAPIName, cartID)
		return err
	})
}

// ---------- In-Memory WorkshopCartStore (unit tests) ----------

type MemWorkshopCartStore struct {
	mu    sync.Mutex
	carts map[string]WorkshopActionCart
}

func NewMemWorkshopCartStore() *MemWorkshopCartStore {
	return &MemWorkshopCartStore{carts: map[string]WorkshopActionCart{}}
}

func cloneCart(c WorkshopActionCart) WorkshopActionCart {
	c.Collaborators = append([]string(nil), c.Collaborators...)
	items := make([]WorkshopCartItem, len(c.Items))
	for i, it := range c.Items {
		it.Parameters = clonePropMap(it.Parameters)
		items[i] = it
	}
	c.Items = items
	return c
}

func (m *MemWorkshopCartStore) ListVisibleCarts(ctx context.Context, ontology, branch, appAPIName, scenarioID, userID string) ([]WorkshopActionCart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	branch = tenant.NormalizeBranch(branch)
	out := make([]WorkshopActionCart, 0)
	for _, c := range m.carts {
		if c.OrgID == orgID && c.Ontology == ontology && c.Branch == branch && c.AppAPIName == appAPIName && c.ScenarioID == scenarioID && canAccessWorkshopCart(userID, &c) {
			out = append(out, cloneCart(c))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ownI := out[i].OwnerID == userID
		ownJ := out[j].OwnerID == userID
		if ownI != ownJ {
			return ownI
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func (m *MemWorkshopCartStore) GetCartByID(ctx context.Context, ontology, branch, appAPIName, cartID string) (*WorkshopActionCart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	branch = tenant.NormalizeBranch(branch)
	c, ok := m.carts[cartID]
	if !ok || c.OrgID != orgID || c.Ontology != ontology || c.Branch != branch || c.AppAPIName != appAPIName {
		return nil, ErrCartNotFound
	}
	cp := cloneCart(c)
	return &cp, nil
}

func (m *MemWorkshopCartStore) UpsertCart(ctx context.Context, cart WorkshopActionCart, expectedVersion *int64) (*WorkshopActionCart, *WorkshopActionCart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	cart.OrgID = orgID
	cart.Branch = tenant.NormalizeBranch(cart.Branch)
	cart.Collaborators = normalizeCollaborators(cart.OwnerID, cart.Collaborators)
	if cart.Items == nil {
		cart.Items = []WorkshopCartItem{}
	}

	var existing *WorkshopActionCart
	if cart.ID != "" {
		if c, ok := m.carts[cart.ID]; ok && c.OrgID == orgID && c.Ontology == cart.Ontology && c.Branch == cart.Branch && c.AppAPIName == cart.AppAPIName {
			cp := cloneCart(c)
			existing = &cp
		}
	} else {
		for _, c := range m.carts {
			if c.OrgID == orgID && c.Ontology == cart.Ontology && c.Branch == cart.Branch && c.AppAPIName == cart.AppAPIName && c.ScenarioID == cart.ScenarioID && c.OwnerID == cart.OwnerID {
				cp := cloneCart(c)
				existing = &cp
				break
			}
		}
	}

	now := time.Now().UTC()
	if existing == nil {
		if expectedVersion != nil && *expectedVersion > 0 {
			return nil, nil, ErrCartVersionConflict
		}
		if cart.ID == "" {
			cart.ID = newWorkshopCartID()
		}
		cart.Version = 1
		cart.CreatedAt = now
		cart.UpdatedAt = now
		m.carts[cart.ID] = cloneCart(cart)
		cp := cloneCart(cart)
		return &cp, nil, nil
	}

	if expectedVersion != nil && existing.Version != *expectedVersion {
		return nil, existing, ErrCartVersionConflict
	}
	next := *existing
	next.Collaborators = cart.Collaborators
	next.Items = cart.Items
	next.Version = existing.Version + 1
	next.UpdatedAt = now
	m.carts[next.ID] = cloneCart(next)
	cp := cloneCart(next)
	return &cp, nil, nil
}

func (m *MemWorkshopCartStore) DeleteCart(ctx context.Context, ontology, branch, appAPIName, cartID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	branch = tenant.NormalizeBranch(branch)
	if c, ok := m.carts[cartID]; ok && c.OrgID == orgID && c.Ontology == ontology && c.Branch == branch && c.AppAPIName == appAPIName {
		delete(m.carts, cartID)
	}
	return nil
}

// ---------- HTTP Handlers for Collaborative Workshop Action Carts ----------

type workshopCartResponse struct {
	Cart        WorkshopActionCart    `json:"cart"`
	SharedCarts []WorkshopCartSummary `json:"sharedCarts"`
}

func summarizeCarts(list []WorkshopActionCart) []WorkshopCartSummary {
	out := make([]WorkshopCartSummary, 0, len(list))
	for _, c := range list {
		out = append(out, WorkshopCartSummary{
			ID:            c.ID,
			OwnerID:       c.OwnerID,
			Collaborators: c.Collaborators,
			ItemCount:     len(c.Items),
			Version:       c.Version,
			UpdatedAt:     c.UpdatedAt,
		})
	}
	return out
}

func (h *Handler) requireCartStore(w http.ResponseWriter, r *http.Request) bool {
	if h.CartStore == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "WORKSHOP_CART_UNAVAILABLE", "persistent workshop action cart store is not configured"))
		return false
	}
	return true
}

func (h *Handler) resolveCartScenario(r *http.Request, bodyScenario string) string {
	if s := strings.TrimSpace(bodyScenario); s != "" {
		return s
	}
	if s := strings.TrimSpace(r.URL.Query().Get("scenarioId")); s != "" {
		return s
	}
	return strings.TrimSpace(r.Header.Get(ScenarioHeader))
}

// getWorkshopCart serves GET /api/v1/ontologies/{ont}/workshop-apps/{app}/cart.
func (h *Handler) getWorkshopCart(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok || !h.requireCartStore(w, r) {
		return
	}
	ont := h.requestOntology(r)
	branch := tenant.BranchFrom(r.Context())
	appName := strings.TrimSpace(chi.URLParam(r, "app"))
	scenarioID := h.resolveCartScenario(r, "")
	userID := person(actor)

	visible, err := h.CartStore.ListVisibleCarts(r.Context(), ont, branch, appName, scenarioID, userID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	requestedID := strings.TrimSpace(r.URL.Query().Get("cartId"))
	var active *WorkshopActionCart
	if requestedID != "" {
		c, cerr := h.CartStore.GetCartByID(r.Context(), ont, branch, appName, requestedID)
		if errors.Is(cerr, ErrCartNotFound) || (cerr == nil && !canAccessWorkshopCart(userID, c)) {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "CART_NOT_FOUND", "workshop action cart %q not found", requestedID))
			return
		}
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		active = c
	} else {
		// Prefer caller's own non-empty cart; otherwise fall back to any shared cart or empty virtual cart.
		for i := range visible {
			if visible[i].OwnerID == userID && len(visible[i].Items) > 0 {
				cp := visible[i]
				active = &cp
				break
			}
		}
		if active == nil && len(visible) > 0 {
			for i := range visible {
				if visible[i].OwnerID != userID && len(visible[i].Items) > 0 {
					cp := visible[i]
					active = &cp
					break
				}
			}
		}
		if active == nil && len(visible) > 0 {
			cp := visible[0]
			active = &cp
		}
	}

	if active == nil {
		active = &WorkshopActionCart{
			Ontology:      ont,
			Branch:        branch,
			AppAPIName:    appName,
			ScenarioID:    scenarioID,
			OwnerID:       userID,
			Collaborators: []string{},
			Items:         []WorkshopCartItem{},
			Version:       0,
		}
	}
	httpx.WriteJSON(w, http.StatusOK, workshopCartResponse{
		Cart:        *active,
		SharedCarts: summarizeCarts(visible),
	})
}

type updateWorkshopCartBody struct {
	CartID          string             `json:"cartId,omitempty"`
	ScenarioID      string             `json:"scenarioId,omitempty"`
	Items           []WorkshopCartItem `json:"items"`
	Collaborators   []string           `json:"collaborators,omitempty"`
	ExpectedVersion *int64             `json:"expectedVersion,omitempty"`
}

// putWorkshopCart serves PUT /api/v1/ontologies/{ont}/workshop-apps/{app}/cart.
func (h *Handler) putWorkshopCart(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok || !h.requireCartStore(w, r) {
		return
	}
	var body updateWorkshopCartBody
	if err := decodeLimit(w, r, &body, maxBatchBodyBytes); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(body.Items) > maxWorkshopCartItems {
		httpx.WriteError(w, r, apperr.BadRequest("CART_LIMIT_EXCEEDED", "action cart cannot hold more than %d items", maxWorkshopCartItems))
		return
	}

	ont := h.requestOntology(r)
	branch := tenant.BranchFrom(r.Context())
	appName := strings.TrimSpace(chi.URLParam(r, "app"))
	scenarioID := h.resolveCartScenario(r, body.ScenarioID)
	userID := person(actor)

	target := WorkshopActionCart{
		ID:            strings.TrimSpace(body.CartID),
		Ontology:      ont,
		Branch:        branch,
		AppAPIName:    appName,
		ScenarioID:    scenarioID,
		OwnerID:       userID,
		Collaborators: body.Collaborators,
		Items:         body.Items,
	}

	if target.ID != "" {
		existing, cerr := h.CartStore.GetCartByID(r.Context(), ont, branch, appName, target.ID)
		if errors.Is(cerr, ErrCartNotFound) || (cerr == nil && !canAccessWorkshopCart(userID, existing)) {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "CART_NOT_FOUND", "workshop action cart %q not found", target.ID))
			return
		}
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		target.OwnerID = existing.OwnerID
		target.ScenarioID = existing.ScenarioID
		if existing.OwnerID != userID {
			// Only the cart owner may modify the collaborator list.
			target.Collaborators = existing.Collaborators
		}
	}

	for i := range target.Items {
		if strings.TrimSpace(target.Items[i].ID) == "" {
			target.Items[i].ID = fmt.Sprintf("item_%d_%d", time.Now().UnixNano(), i)
		}
		if strings.TrimSpace(target.Items[i].AddedBy) == "" {
			target.Items[i].AddedBy = userID
		}
		if strings.TrimSpace(target.Items[i].AddedAt) == "" {
			target.Items[i].AddedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if target.Items[i].Parameters == nil {
			target.Items[i].Parameters = map[string]any{}
		}
	}

	saved, conflict, err := h.CartStore.UpsertCart(r.Context(), target, body.ExpectedVersion)
	if errors.Is(err, ErrCartVersionConflict) {
		details := map[string]any{}
		if conflict != nil {
			details["currentVersion"] = conflict.Version
			details["cart"] = conflict
		}
		httpx.WriteError(w, r, apperr.Conflict("CART_VERSION_CONFLICT",
			"workshop action cart was modified concurrently by another collaborator; reload before saving").WithDetails(details))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	visible, _ := h.CartStore.ListVisibleCarts(r.Context(), ont, branch, appName, saved.ScenarioID, userID)
	httpx.WriteJSON(w, http.StatusOK, workshopCartResponse{
		Cart:        *saved,
		SharedCarts: summarizeCarts(visible),
	})
}

// deleteWorkshopCart serves DELETE /api/v1/ontologies/{ont}/workshop-apps/{app}/cart.
func (h *Handler) deleteWorkshopCart(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok || !h.requireCartStore(w, r) {
		return
	}
	ont := h.requestOntology(r)
	branch := tenant.BranchFrom(r.Context())
	appName := strings.TrimSpace(chi.URLParam(r, "app"))
	scenarioID := h.resolveCartScenario(r, "")
	userID := person(actor)

	cartID := strings.TrimSpace(r.URL.Query().Get("cartId"))
	if cartID != "" {
		existing, cerr := h.CartStore.GetCartByID(r.Context(), ont, branch, appName, cartID)
		if errors.Is(cerr, ErrCartNotFound) || (cerr == nil && !canAccessWorkshopCart(userID, existing)) {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "CART_NOT_FOUND", "workshop action cart %q not found", cartID))
			return
		}
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		if err := h.CartStore.DeleteCart(r.Context(), ont, branch, appName, cartID); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	} else {
		visible, err := h.CartStore.ListVisibleCarts(r.Context(), ont, branch, appName, scenarioID, userID)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		for _, c := range visible {
			if c.OwnerID == userID {
				_ = h.CartStore.DeleteCart(r.Context(), ont, branch, appName, c.ID)
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

type submitWorkshopCartBody struct {
	CartID             string `json:"cartId,omitempty"`
	ScenarioID         string `json:"scenarioId,omitempty"`
	ExpectedVersion    *int64 `json:"expectedVersion,omitempty"`
	TargetScenarioID   string `json:"targetScenarioId,omitempty"`
	CreateScenarioName string `json:"createScenarioName,omitempty"`
	ReturnEdits        bool   `json:"returnEdits,omitempty"`
}

type cartPreflightItemError struct {
	Index      int    `json:"index"`
	ItemID     string `json:"itemId"`
	ActionType string `json:"actionType"`
	ErrorCode  string `json:"errorCode"`
	Message    string `json:"message"`
}

// submitWorkshopCart serves POST /api/v1/ontologies/{ont}/workshop-apps/{app}/cart/submit.
// Before committing any edits, every staged item is preflight-validated via ModeValidate under the
// submitting actor's own live permissions, markings, and PBAC purpose, then executed atomically
// via Engine.ApplyBatchAtomic (either against baseline or into a CoW Scenario with SAVEPOINT rollback).
func (h *Handler) submitWorkshopCart(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok || !h.requireCartStore(w, r) {
		return
	}
	var body submitWorkshopCartBody
	if r.ContentLength != 0 {
		if err := decodeLimit(w, r, &body, maxBatchBodyBytes); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	ont := h.requestOntology(r)
	branch := tenant.BranchFrom(r.Context())
	appName := strings.TrimSpace(chi.URLParam(r, "app"))
	scenarioID := h.resolveCartScenario(r, body.ScenarioID)
	userID := person(actor)

	var cart *WorkshopActionCart
	if cid := strings.TrimSpace(body.CartID); cid != "" {
		c, cerr := h.CartStore.GetCartByID(r.Context(), ont, branch, appName, cid)
		if errors.Is(cerr, ErrCartNotFound) || (cerr == nil && !canAccessWorkshopCart(userID, c)) {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "CART_NOT_FOUND", "workshop action cart %q not found", cid))
			return
		}
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		cart = c
	} else {
		visible, err := h.CartStore.ListVisibleCarts(r.Context(), ont, branch, appName, scenarioID, userID)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		for i := range visible {
			if len(visible[i].Items) > 0 {
				cp := visible[i]
				cart = &cp
				break
			}
		}
	}

	if cart == nil || len(cart.Items) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("CART_EMPTY", "workshop action cart is empty"))
		return
	}
	if body.ExpectedVersion != nil && cart.Version != *body.ExpectedVersion {
		httpx.WriteError(w, r, apperr.Conflict("CART_VERSION_CONFLICT",
			"workshop action cart changed concurrently (expected version %d, actual %d)", *body.ExpectedVersion, cart.Version).
			WithDetails(map[string]any{"currentVersion": cart.Version, "cart": cart}))
		return
	}

	targetScenarioID := strings.TrimSpace(body.TargetScenarioID)
	createdScenario := false
	if targetScenarioID == "" && strings.TrimSpace(body.CreateScenarioName) == "" {
		targetScenarioID = cart.ScenarioID
	}

	// Step 1: Mandatory live ModeValidate preflight for every item under the submitting actor's own credentials.
	preflightTarget := targetScenarioID
	var activeOnt *spec.CompiledOntology
	if h.Engine != nil && h.Engine.Ontologies != nil {
		activeOnt, _ = h.Engine.Ontologies.Active(r.Context())
	}
	var preflightErrs []cartPreflightItemError
	for idx, it := range cart.Items {
		// Check rule target ObjectType markings & PBAC purpose before ModeValidate so even
		// createObject / intra-batch steps fail fast under the submitting collaborator's own credentials.
		if activeOnt != nil {
			if at := activeOnt.ActionTypes[it.ActionType]; at != nil {
				ruleDenied := false
				for _, rule := range at.Rules {
					if rule.ObjectType == "" {
						continue
					}
					ot := activeOnt.ObjectTypes[rule.ObjectType]
					if ot == nil {
						continue
					}
					if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) {
						preflightErrs = append(preflightErrs, cartPreflightItemError{
							Index:      idx,
							ItemID:     it.ID,
							ActionType: it.ActionType,
							ErrorCode:  "MARKING_REQUIRED",
							Message:    fmt.Sprintf("object type %s requires markings %v not held by caller", ot.APIName, ot.Markings),
						})
						ruleDenied = true
						break
					}
					if okP, _ := authz.ObjectTypePermittedByPurpose(ot, actor.AuthorizedPurposesForOntology(activeOnt.APIName)); !okP {
						preflightErrs = append(preflightErrs, cartPreflightItemError{
							Index:      idx,
							ItemID:     it.ID,
							ActionType: it.ActionType,
							ErrorCode:  "PURPOSE_REQUIRED",
							Message:    fmt.Sprintf("object type %s requires an authorized compliance purpose", ot.APIName),
						})
						ruleDenied = true
						break
					}
				}
				if ruleDenied {
					continue
				}
			}
		}
		// Skip ModeValidate when parameters reference an intra-batch {{$batch.<stepId>}} placeholder;
		// ApplyBatchAtomic still enforces full live permissions & criteria for every step atomically.
		if rawParams, _ := json.Marshal(it.Parameters); strings.Contains(string(rawParams), "$batch.") {
			continue
		}
		_, verr := h.Engine.Apply(r.Context(), ApplyRequest{
			ActionType: it.ActionType,
			Parameters: it.Parameters,
			ScenarioID: preflightTarget,
			Actor:      actor,
			Mode:       ModeValidate,
		})
		if verr != nil {
			ae := apperr.As(verr)
			preflightErrs = append(preflightErrs, cartPreflightItemError{
				Index:      idx,
				ItemID:     it.ID,
				ActionType: it.ActionType,
				ErrorCode:  ae.Code,
				Message:    ae.Message,
			})
		}
	}
	if len(preflightErrs) > 0 {
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "CART_PREFLIGHT_FAILED",
			"submitter preflight validation failed on %d of %d staged cart action(s)", len(preflightErrs), len(cart.Items)).
			WithDetails(map[string]any{"errors": preflightErrs}))
		return
	}

	// Step 2: If staging into a new CoW Scenario, create it now (and discard automatically if atomic batch fails).
	if targetScenarioID == "" && strings.TrimSpace(body.CreateScenarioName) != "" {
		scMeta, cerr := h.Engine.CreateScenario(r.Context(), actor, CreateScenarioRequest{
			Name:        strings.TrimSpace(body.CreateScenarioName),
			Description: fmt.Sprintf("Staged atomically from Workshop Action Cart (%s)", appName),
			BranchName:  branch,
		})
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		targetScenarioID = scMeta.ScenarioID
		createdScenario = true
	}

	// Step 3: Execute atomically via Engine.ApplyBatchAtomic (supports both baseline and CoW Scenario SAVEPOINT).
	reqs := make([]ApplyRequest, len(cart.Items))
	for i, it := range cart.Items {
		stepID := strings.TrimSpace(it.StepID)
		if stepID == "" {
			stepID = fmt.Sprintf("cart_%d", i+1)
		}
		reqs[i] = ApplyRequest{
			ActionType:  it.ActionType,
			StepID:      stepID,
			Parameters:  it.Parameters,
			ScenarioID:  targetScenarioID,
			Actor:       actor,
			Mode:        ModeApply,
			ReturnEdits: body.ReturnEdits,
		}
	}
	results, err := h.Engine.ApplyBatchAtomic(r.Context(), reqs)
	if err != nil {
		if createdScenario && targetScenarioID != "" {
			_, _ = h.Engine.DiscardScenario(r.Context(), ont, targetScenarioID, actor)
		}
		httpx.WriteError(w, r, err)
		return
	}

	// Step 4: Clear the persisted cart after atomic commit succeeds.
	clearedCart := *cart
	clearedCart.Items = []WorkshopCartItem{}
	_, _, _ = h.CartStore.UpsertCart(r.Context(), clearedCart, &cart.Version)

	itemsOut := make([]batchItem, len(results))
	for i, res := range results {
		itemsOut[i] = batchItem{
			Index:             i,
			StepID:            reqs[i].StepID,
			ActionType:        reqs[i].ActionType,
			CreatedPrimaryKey: firstCreatedOrModifiedPK(res),
			Result:            res,
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"cartId":     cart.ID,
		"atomic":     true,
		"scenarioId": targetScenarioID,
		"total":      len(results),
		"succeeded":  len(results),
		"failed":     0,
		"results":    itemsOut,
	})
}
