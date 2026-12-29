package iam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/tenant"
)

// ServicePrincipalGrant lets the functions and event subscriptions of an ontology read as a service account.
type ServicePrincipalGrant struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"orgId"`
	Ontology    string    `json:"ontology"`
	PrincipalID string    `json:"principalId"` // ID of the account
	Description string    `json:"description,omitempty"`
	GrantedBy   string    `json:"grantedBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

// ServicePrincipalGrantStore keeps the grants of each organization.
type ServicePrincipalGrantStore interface {
	// ListServicePrincipalGrants returns the grants of an organization, only those to ontology unless it is empty.
	ListServicePrincipalGrants(ctx context.Context, orgID, ontology string) ([]ServicePrincipalGrant, error)
	// SaveServicePrincipalGrant adds a grant. An existing one of the same account to the same ontology keeps its ID.
	SaveServicePrincipalGrant(ctx context.Context, g ServicePrincipalGrant) (*ServicePrincipalGrant, error)
	DeleteServicePrincipalGrant(ctx context.Context, orgID, id string) error
}

// PGServicePrincipalGrantStore keeps grants in PostgreSQL.
type PGServicePrincipalGrantStore struct{ Pool *pgxpool.Pool }

func (p *PGServicePrincipalGrantStore) ListServicePrincipalGrants(ctx context.Context, orgID, ontology string) ([]ServicePrincipalGrant, error) {
	out := []ServicePrincipalGrant{}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, principal_id, description, granted_by, created_at
FROM iam.service_principal_grant
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY ontology, principal_id`, orgID, ontology)
		if err != nil {
			return err
		}
		out, err = pgx.AppendRows(out, rows, pgx.RowToStructByPos[ServicePrincipalGrant])
		return err
	})
	return out, err
}

func (p *PGServicePrincipalGrantStore) SaveServicePrincipalGrant(ctx context.Context, g ServicePrincipalGrant) (*ServicePrincipalGrant, error) {
	var saved ServicePrincipalGrant
	err := tenant.WithTx(tenant.WithOrg(ctx, g.OrgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
INSERT INTO iam.service_principal_grant (id, org_id, ontology, principal_id, description, granted_by)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (org_id, ontology, principal_id) DO UPDATE SET description = EXCLUDED.description, granted_by = EXCLUDED.granted_by
RETURNING id, org_id, ontology, principal_id, description, granted_by, created_at`,
			newServicePrincipalGrantID(), g.OrgID, g.Ontology, g.PrincipalID, g.Description, g.GrantedBy)
		if err != nil {
			return err
		}
		saved, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[ServicePrincipalGrant])
		return err
	})
	return &saved, err
}

func (p *PGServicePrincipalGrantStore) DeleteServicePrincipalGrant(ctx context.Context, orgID, id string) error {
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.service_principal_grant WHERE org_id = $1 AND id = $2`, orgID, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// MemServicePrincipalGrantStore keeps grants in memory, for tests.
type MemServicePrincipalGrantStore struct {
	mu     sync.Mutex
	grants []ServicePrincipalGrant
}

func (m *MemServicePrincipalGrantStore) ListServicePrincipalGrants(_ context.Context, orgID, ontology string) ([]ServicePrincipalGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []ServicePrincipalGrant{}
	for _, g := range m.grants {
		if g.OrgID == orgID && (ontology == "" || g.Ontology == ontology) {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m *MemServicePrincipalGrantStore) SaveServicePrincipalGrant(_ context.Context, g ServicePrincipalGrant) (*ServicePrincipalGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, old := range m.grants {
		if old.OrgID == g.OrgID && old.Ontology == g.Ontology && old.PrincipalID == g.PrincipalID {
			g.ID, g.CreatedAt = old.ID, old.CreatedAt
			m.grants[i] = g
			return &g, nil
		}
	}
	g.ID, g.CreatedAt = newServicePrincipalGrantID(), time.Now().UTC()
	m.grants = append(m.grants, g)
	return &g, nil
}

func (m *MemServicePrincipalGrantStore) DeleteServicePrincipalGrant(_ context.Context, orgID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.grants, func(g ServicePrincipalGrant) bool { return g.OrgID == orgID && g.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	m.grants = slices.Delete(m.grants, i, i+1)
	return nil
}

func newServicePrincipalGrantID() string {
	return "spg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
}

func (s *Service) servicePrincipalGrantStore() ServicePrincipalGrantStore {
	if s.ServicePrincipalGrants == nil {
		if pg, ok := s.Store.(*PGStore); ok && pg != nil && pg.Pool != nil {
			s.ServicePrincipalGrants = &PGServicePrincipalGrantStore{Pool: pg.Pool}
		} else {
			s.ServicePrincipalGrants = &MemServicePrincipalGrantStore{}
		}
	}
	return s.ServicePrincipalGrants
}

var errNotAServiceAccount = errors.New("principalId must be the ID or username of a service account of the organization")

// serviceAccount returns the service account of the organization with the given ID or username.
func (s *Service) serviceAccount(ctx context.Context, orgID, principalID string) (*User, error) {
	u, err := s.Store.GetUser(ctx, principalID)
	if errors.Is(err, ErrNotFound) {
		u, err = s.Store.GetUserByUsername(ctx, principalID)
	}
	if errors.Is(err, ErrNotFound) || (err == nil && (u.OrgID != orgID || u.Kind != "SERVICE")) {
		return nil, errNotAServiceAccount
	}
	return u, err
}

func (h *Handler) handleListServicePrincipalGrants(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	grants, err := h.Svc.servicePrincipalGrantStore().ListServicePrincipalGrants(r.Context(), orgID, strings.TrimSpace(r.URL.Query().Get("ontology")))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVICE_PRINCIPAL_GRANT_LIST_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (h *Handler) handleGrantServicePrincipal(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var body struct {
		OrgID         string `json:"orgId"`
		Ontology      string `json:"ontology"`
		PrincipalID   string `json:"principalId"`
		Description   string `json:"description"`
		Justification string `json:"justification"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	ontology := strings.TrimSpace(body.Ontology)
	if ontology == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_SERVICE_PRINCIPAL_GRANT", "ontology is required")
		return
	}
	account, err := h.Svc.serviceAccount(r.Context(), orgID, strings.TrimSpace(body.PrincipalID))
	if errors.Is(err, errNotAServiceAccount) {
		writeErr(w, http.StatusBadRequest, "INVALID_SERVICE_PRINCIPAL_GRANT", err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVICE_PRINCIPAL_GRANT_SAVE_ERROR", err.Error())
		return
	}
	payload := map[string]any{"op": "grant", "ontology": ontology, "principalId": account.ID, "description": strings.TrimSpace(body.Description)}
	if just := strings.TrimSpace(body.Justification); just != "" && audit.JustificationFromHeaders(r.Header) == "" {
		r.Header.Set(audit.HeaderCheckpointJustification, just)
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeServicePrincipalGrant, ontology+"/"+account.ID, payload,
		fmt.Sprintf("Let functions of ontology %s read as service account %s", ontology, account.Username)) {
		return
	}
	saved, err := h.Svc.servicePrincipalGrantStore().SaveServicePrincipalGrant(r.Context(), ServicePrincipalGrant{
		OrgID: orgID, Ontology: ontology, PrincipalID: account.ID, Description: strings.TrimSpace(body.Description), GrantedBy: cc.Identity.User.Username,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVICE_PRINCIPAL_GRANT_SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "service_principal_grant.grant", "service_principal_grant", saved.ID, "SUCCESS", clientIP(r), r.UserAgent(), payload)
	writeJSON(w, http.StatusCreated, map[string]any{"grant": saved})
}

func (h *Handler) handleRevokeServicePrincipalGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	// Taking rights away needs no second administrator.
	err := h.Svc.servicePrincipalGrantStore().DeleteServicePrincipalGrant(r.Context(), orgID, id)
	if errors.Is(err, ErrNotFound) {
		writeErr(w, http.StatusNotFound, "SERVICE_PRINCIPAL_GRANT_NOT_FOUND", "there is no such grant")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVICE_PRINCIPAL_GRANT_DELETE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "service_principal_grant.revoke", "service_principal_grant", id, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// executeServicePrincipalGrant makes a grant that a second administrator has approved.
func (s *Service) executeServicePrincipalGrant(ctx context.Context, approver *ResolvedIdentity, req *SecurityChangeRequest) (map[string]any, error) {
	ontology := strFromMap(req.Payload, "ontology")
	if op := strFromMap(req.Payload, "op"); op != "grant" || ontology == "" {
		return nil, errors.New(`the payload needs op "grant", ontology and principalId`)
	}
	account, err := s.serviceAccount(ctx, req.OrgID, strFromMap(req.Payload, "principalId"))
	if err != nil {
		return nil, err
	}
	saved, err := s.servicePrincipalGrantStore().SaveServicePrincipalGrant(ctx, ServicePrincipalGrant{
		OrgID: req.OrgID, Ontology: ontology, PrincipalID: account.ID, Description: strFromMap(req.Payload, "description"), GrantedBy: approver.User.Username,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"grant": saved}, nil
}
