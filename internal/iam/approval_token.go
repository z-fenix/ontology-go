package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// approvalTokenTTL is the lifetime of a token issued for an approved request.
	approvalTokenTTL = 5 * time.Minute
	// approvalTokenWindow is how long after the decision such a token may be issued.
	approvalTokenWindow = 15 * time.Minute
)

// ApprovedRequest is who asked for something that has been approved, as recorded when they asked.
type ApprovedRequest struct {
	Ontology  string
	Requester string // the person the request was made for
	Agent     string // the agent that made it, if any: agent:<client>
	DecidedBy string
	DecidedAt time.Time
}

// ApprovedRequests finds approved requests that still have to be carried out.
type ApprovedRequests interface {
	// Approved returns pgx.ErrNoRows unless the request exists in the organization, was decided and still has to be
	// carried out.
	Approved(ctx context.Context, kind, id string) (*ApprovedRequest, error)
}

// pgApprovedRequests reads the approvals and scheduled actions of the action service, and the approvals and workflow
// runs of the agent service.
type pgApprovedRequests struct{ pool *pgxpool.Pool }

func (s pgApprovedRequests) Approved(ctx context.Context, kind, id string) (*ApprovedRequest, error) {
	var ar ApprovedRequest
	err := tenant.WithReadTx(ctx, s.pool, func(tx pgx.Tx) error {
		org := tenant.OrgFrom(ctx)
		switch kind {
		case auth.ApprovalOfWorkflow: // a rejected run continues as well, if its workflow says how
			return tx.QueryRow(ctx, `SELECT r.ontology, r.triggered_by, r.started_via, step.o->>'reviewedBy', (step.o->>'reviewedAt')::timestamptz
FROM agent.workflow_run r, LATERAL (SELECT r.node_states->r.pending_approval_node_id->'output' AS o) step
WHERE r.org_id = $1 AND r.id = $2 AND r.status = 'WAITING_APPROVAL' AND r.started_via IS NOT NULL
  AND step.o->>'decision' IN ('APPROVE', 'REJECT')`, org, id).
				Scan(&ar.Ontology, &ar.Requester, &ar.Agent, &ar.DecidedBy, &ar.DecidedAt)
		case auth.ApprovalOfAgent:
			return tx.QueryRow(ctx, `SELECT ontology, requester_id, decided_by, decided_at FROM agent.approval
WHERE org_id = $1 AND approval_id = $2 AND status = 'APPROVED' AND decided_at IS NOT NULL`, org, id).
				Scan(&ar.Ontology, &ar.Requester, &ar.DecidedBy, &ar.DecidedAt)
		case auth.ScheduledExecution: // from when a worker takes it on until the result is recorded
			var kind, onBehalfOf string
			err := tx.QueryRow(ctx, `SELECT ontology, actor_id, actor_kind, actor_on_behalf_of, updated_at FROM edits.scheduled_action
WHERE org_id = $1 AND id = $2 AND status = 'EXECUTING'`, org, id).Scan(&ar.Ontology, &ar.Requester, &kind, &onBehalfOf, &ar.DecidedAt)
			if kind == "agent" {
				ar.Requester, ar.Agent = onBehalfOf, ar.Requester
			}
			return err
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT r.ontology, r.actor, r.updated_at, coalesce((SELECT d.approver_id FROM edits.approval_decision d
  WHERE d.org_id = r.org_id AND d.request_id = r.id ORDER BY d.id DESC LIMIT 1), '')
FROM edits.approval_request r WHERE r.org_id = $1 AND r.id = $2 AND r.status = 'APPROVED'`, org, id).
			Scan(&ar.Ontology, &raw, &ar.DecidedAt, &ar.DecidedBy); err != nil {
			return err
		}
		var actor struct{ ID, Kind, OnBehalfOf string }
		if err := json.Unmarshal(raw, &actor); err != nil {
			return err
		}
		ar.Requester = actor.ID
		if actor.Kind == "AGENT" {
			ar.Requester, ar.Agent = actor.OnBehalfOf, actor.ID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &ar, nil
}

var errApprovalToken = errors.New("no token for this request")

// IssueForApproval issues a short-lived token with which a platform service carries out an approved request as its
// requester, who may have signed out since. The approval decides who that is and for which ontology; the token has
// the requester's present rights.
func (s *Service) IssueForApproval(ctx context.Context, kind, id string) (*TokenResponse, *ApprovedRequest, error) {
	if s.Approvals == nil {
		return nil, nil, fmt.Errorf("%w: approvals are not available", errApprovalToken)
	}
	ar, err := s.Approvals.Approved(ctx, kind, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("%w: %s approval %s is not waiting to be carried out", errApprovalToken, kind, id)
	}
	if err != nil {
		return nil, nil, err
	}
	if time.Since(ar.DecidedAt) > approvalTokenWindow {
		return nil, ar, fmt.Errorf("%w: it was approved more than %s ago", errApprovalToken, approvalTokenWindow)
	}
	if clientID, ok := strings.CutPrefix(ar.Requester, auth.ApplicationIDPrefix); ok && kind == auth.ScheduledExecution {
		tok, err := s.issueForClient(ctx, clientID, ar.Ontology)
		return tok, ar, err
	}
	user, err := s.Store.GetUserByUsername(ctx, ar.Requester)
	if errors.Is(err, ErrNotFound) {
		return nil, ar, fmt.Errorf("%w: %q has no account", errApprovalToken, ar.Requester)
	}
	if err != nil {
		return nil, ar, err
	}
	if user.Status != UserStatusActive || user.OrgID != tenant.OrgFrom(ctx) {
		return nil, ar, fmt.Errorf("%w: the account of %q is not active in this organization", errApprovalToken, ar.Requester)
	}
	res, err := s.ResolveIdentity(ctx, user.ID)
	if err != nil {
		return nil, ar, err
	}
	opts := IssueOptions{Scopes: []string{"ontology:read"}, Ontologies: []string{ar.Ontology}, TTL: approvalTokenTTL}
	if kind != auth.ApprovalOfAction && kind != auth.ScheduledExecution {
		opts.Scopes = append(opts.Scopes, "ontology:write")
	}
	if ar.Agent != "" {
		opts.ActSub, opts.ClientID = ar.Agent, strings.TrimPrefix(ar.Agent, "agent:")
		app, err := s.Store.GetApplication(ctx, opts.ClientID)
		if err != nil || !app.Enabled || !slices.Contains(app.AllowedOntologies, ar.Ontology) {
			return nil, ar, fmt.Errorf("%w: agent %q may not use ontology %q", errApprovalToken, ar.Agent, ar.Ontology)
		}
	}
	tok, err := s.IssueTokens(ctx, res, opts)
	return tok, ar, err
}

// issueForClient issues the token for what an application scheduled that signed in as itself, if it still could.
func (s *Service) issueForClient(ctx context.Context, clientID, ontology string) (*TokenResponse, error) {
	app, err := s.Store.GetApplication(ctx, clientID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err != nil || !app.Enabled || app.OrgID != tenant.OrgFrom(ctx) || !slices.Contains(app.GrantTypes, GrantClientCredentials) ||
		(len(app.AllowedOntologies) > 0 && !slices.Contains(app.AllowedOntologies, ontology)) {
		return nil, fmt.Errorf("%w: the application %q may not use ontology %q in this organization", errApprovalToken, clientID, ontology)
	}
	return s.IssueTokens(ctx, app.identity(), IssueOptions{ClientID: clientID, Scopes: []string{auth.ScopeOntologyRead},
		Ontologies: []string{ontology}, TTL: approvalTokenTTL})
}

func (h *Handler) handleApprovalToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind       string `json:"kind"`
		ApprovalID string `json:"approvalId"`
		OrgID      string `json:"orgId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	org, err := tenant.NormalizeOrgID(req.OrgID)
	kinds := []string{auth.ApprovalOfAction, auth.ApprovalOfAgent, auth.ApprovalOfWorkflow, auth.ScheduledExecution}
	if err != nil || req.ApprovalID == "" || !slices.Contains(kinds, req.Kind) {
		writeErr(w, http.StatusBadRequest, "INVALID_REQUEST", "kind (action, agent, workflow or scheduled), approvalId and a valid orgId are required")
		return
	}
	ctx := tenant.WithOrg(r.Context(), org)
	tok, ar, err := h.Svc.IssueForApproval(ctx, req.Kind, req.ApprovalID)
	detail := map[string]any{"approvalId": req.ApprovalID, "kind": req.Kind}
	requester := ""
	if ar != nil {
		requester, detail["ontology"], detail["approvedBy"], detail["agent"] = ar.Requester, ar.Ontology, ar.DecidedBy, ar.Agent
	}
	if err != nil {
		detail["reason"] = err.Error()
		h.Svc.audit(ctx, org, "platform-service", "auth.approval_token", "user", requester, "DENIED", clientIP(r), r.UserAgent(), detail)
		if errors.Is(err, errApprovalToken) {
			writeErr(w, http.StatusForbidden, "APPROVAL_TOKEN_REFUSED", err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", "the token could not be issued")
		return
	}
	h.Svc.audit(ctx, org, "platform-service", "auth.approval_token", "user", requester, "SUCCESS", clientIP(r), r.UserAgent(), detail)
	writeJSON(w, http.StatusOK, tok)
}
