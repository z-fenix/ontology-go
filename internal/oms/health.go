package oms

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) healthEvaluator() (*indexer.HealthEvaluator, error) {
	if h.store == nil || h.store.db == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "HEALTH_UNAVAILABLE", "database pool unavailable")
	}
	pool, ok := h.store.db.(*pgxpool.Pool)
	if !ok {
		return nil, apperr.New(http.StatusServiceUnavailable, "HEALTH_UNAVAILABLE", "database pool unavailable")
	}
	return indexer.NewHealthEvaluator(pool), nil
}

func (h *Handler) getHealth(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rep, err := ev.LoadReport(r.Context(), c)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		rep.WithoutData()
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) runHealthChecks(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	objectType := r.URL.Query().Get("objectType")
	rep, err := ev.RunOntology(r.Context(), c, objectType)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) ackHealthAlert(w http.ResponseWriter, r *http.Request) {
	h.transitionHealthAlert(w, r, "ACKNOWLEDGED")
}

func (h *Handler) resolveHealthAlert(w http.ResponseWriter, r *http.Request) {
	h.transitionHealthAlert(w, r, "RESOLVED")
}

func (h *Handler) transitionHealthAlert(w http.ResponseWriter, r *http.Request, status string) {
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	alert, err := ev.UpdateAlertStatus(r.Context(), chi.URLParam(r, "ont"), chi.URLParam(r, "id"), status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, r, apperr.NotFound("health alert %q not found", chi.URLParam(r, "id")))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, alert)
}

type circuitOverrideRequest struct {
	ObjectType       string `json:"objectType"`
	CheckName        string `json:"checkName,omitempty"`
	TargetKind       string `json:"targetKind,omitempty"` // "" | PIPELINE | MATERIALIZATION
	TargetID         string `json:"targetId,omitempty"`
	Justification    string `json:"justification,omitempty"`
	ExpiresInMinutes int    `json:"expiresInMinutes,omitempty"`
}

func (h *Handler) overrideHealthCircuit(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req circuitOverrideRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req.ObjectType = strings.TrimSpace(req.ObjectType)
	if req.ObjectType == "" || c.ObjectTypes[req.ObjectType] == nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_OBJECT_TYPE", "objectType %q not found in ontology %q", req.ObjectType, c.APIName))
		return
	}
	req.TargetKind = strings.ToUpper(strings.TrimSpace(req.TargetKind))
	if req.TargetKind != "" && req.TargetKind != pipeline.OrchestrationTargetPipeline && req.TargetKind != pipeline.OrchestrationTargetMaterialization {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_TARGET_KIND", "targetKind must be PIPELINE or MATERIALIZATION"))
		return
	}

	justification := strings.TrimSpace(req.Justification)
	if justification == "" {
		justification = audit.JustificationFromHeaders(r.Header)
	}
	orgID := tenant.OrgFrom(r.Context())
	minLen, policyID := audit.HealthCircuitOverridePolicyRequirement(r.Context(), ev.DB, orgID)
	if len([]rune(justification)) < minLen {
		httpx.WriteError(w, r, apperr.New(http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED",
			"mandatory compliance justification (justification or X-Justification) must be at least %d characters to override a Data Health circuit breaker", minLen))
		return
	}

	ttlMin := req.ExpiresInMinutes
	if ttlMin <= 0 {
		ttlMin = 60
	}
	if ttlMin > 1440 {
		ttlMin = 1440
	}
	p := principalFrom(r)
	checkpointID, err := audit.AppendCheckpointEvent(r.Context(), ev.DB, audit.CheckpointEventInput{
		OrgID:         orgID,
		PolicyID:      policyID,
		ScopeKind:     "HEALTH_CIRCUIT_OVERRIDE",
		Actor:         p.ID,
		ActorRoles:    p.Roles,
		ResourceType:  "ObjectType",
		ResourceID:    c.APIName + "/" + req.ObjectType,
		ActionName:    "health_circuit_override",
		Justification: justification,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"ontology":         c.APIName,
			"objectType":       req.ObjectType,
			"checkName":        strings.TrimSpace(req.CheckName),
			"targetKind":       req.TargetKind,
			"targetId":         strings.TrimSpace(req.TargetID),
			"expiresInMinutes": ttlMin,
		},
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	ov, err := ev.CreateCircuitOverride(r.Context(), indexer.HealthCircuitOverride{
		Ontology:      c.APIName,
		ObjectType:    req.ObjectType,
		CheckName:     strings.TrimSpace(req.CheckName),
		TargetKind:    req.TargetKind,
		TargetID:      strings.TrimSpace(req.TargetID),
		Justification: justification,
		CheckpointID:  checkpointID,
		OverriddenBy:  p.ID,
		ExpiresAt:     time.Now().UTC().Add(time.Duration(ttlMin) * time.Minute),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	reopened, _ := pipeline.ReopenCircuitSkippedEvents(r.Context(), ev.DB, c.APIName, req.TargetKind, strings.TrimSpace(req.TargetID))
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"override":       ov,
		"checkpointId":   checkpointID,
		"reopenedEvents": reopened,
	})
}
