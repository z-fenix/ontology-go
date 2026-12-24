package iam

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) handleListSIEMSinks(w http.ResponseWriter, r *http.Request) {
	if h.Svc.SIEM == nil {
		writeErr(w, http.StatusServiceUnavailable, "SIEM_UNAVAILABLE", "audit SIEM streaming store is not configured")
		return
	}
	cc := callerFrom(r.Context())
	orgCtx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	sinks, err := h.Svc.SIEM.ListSinks(orgCtx)
	if err != nil {
		ae := apperr.As(err)
		writeErr(w, ae.HTTPStatus, ae.Code, ae.Message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sinks":           sinks,
		"supportedTables": audit.AllAuditTables,
	})
}

func (h *Handler) handleCreateSIEMSink(w http.ResponseWriter, r *http.Request) {
	if h.Svc.SIEM == nil {
		writeErr(w, http.StatusServiceUnavailable, "SIEM_UNAVAILABLE", "audit SIEM streaming store is not configured")
		return
	}
	cc := callerFrom(r.Context())
	var req audit.UpsertSIEMSinkRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgCtx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	sink, err := h.Svc.SIEM.CreateSink(orgCtx, req)
	if err != nil {
		ae := apperr.As(err)
		writeErr(w, ae.HTTPStatus, ae.Code, ae.Message)
		return
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "compliance.siem_sink_created", "audit_siem_sink", sink.ID, "SUCCESS",
		clientIP(r), r.UserAgent(), map[string]any{"name": sink.Name, "kind": sink.Kind, "endpoint": sink.Endpoint, "hmacAlg": sink.HMACAlg})
	writeJSON(w, http.StatusCreated, sink)
}

func (h *Handler) handleUpdateSIEMSink(w http.ResponseWriter, r *http.Request) {
	if h.Svc.SIEM == nil {
		writeErr(w, http.StatusServiceUnavailable, "SIEM_UNAVAILABLE", "audit SIEM streaming store is not configured")
		return
	}
	cc := callerFrom(r.Context())
	sinkID := chi.URLParam(r, "id")
	var req audit.UpsertSIEMSinkRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgCtx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	sink, err := h.Svc.SIEM.UpdateSink(orgCtx, sinkID, req)
	if err != nil {
		ae := apperr.As(err)
		writeErr(w, ae.HTTPStatus, ae.Code, ae.Message)
		return
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "compliance.siem_sink_updated", "audit_siem_sink", sink.ID, "SUCCESS",
		clientIP(r), r.UserAgent(), map[string]any{"name": sink.Name, "kind": sink.Kind, "enabled": sink.Enabled, "hmacAlg": sink.HMACAlg})
	writeJSON(w, http.StatusOK, sink)
}

func (h *Handler) handleDeleteSIEMSink(w http.ResponseWriter, r *http.Request) {
	if h.Svc.SIEM == nil {
		writeErr(w, http.StatusServiceUnavailable, "SIEM_UNAVAILABLE", "audit SIEM streaming store is not configured")
		return
	}
	cc := callerFrom(r.Context())
	sinkID := chi.URLParam(r, "id")
	orgCtx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	if err := h.Svc.SIEM.DeleteSink(orgCtx, sinkID); err != nil {
		ae := apperr.As(err)
		writeErr(w, ae.HTTPStatus, ae.Code, ae.Message)
		return
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "compliance.siem_sink_deleted", "audit_siem_sink", sinkID, "SUCCESS",
		clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": sinkID})
}

func (h *Handler) handleTestSIEMSink(w http.ResponseWriter, r *http.Request) {
	if h.Svc.SIEM == nil {
		writeErr(w, http.StatusServiceUnavailable, "SIEM_UNAVAILABLE", "audit SIEM streaming store is not configured")
		return
	}
	cc := callerFrom(r.Context())
	sinkID := chi.URLParam(r, "id")
	orgCtx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	res, err := h.Svc.SIEM.TestSink(orgCtx, sinkID, cc.Identity.User.Username)
	if err != nil {
		ae := apperr.As(err)
		writeErr(w, ae.HTTPStatus, ae.Code, ae.Message)
		return
	}
	outcome := "SUCCESS"
	if !res.Delivered {
		outcome = "FAILURE"
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "compliance.siem_sink_tested", "audit_siem_sink", sinkID, outcome,
		clientIP(r), r.UserAgent(), map[string]any{"delivered": res.Delivered, "latencyMs": res.LatencyMs, "error": res.Error})
	writeJSON(w, http.StatusOK, res)
}
