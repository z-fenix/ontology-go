package oms

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// SetFunctionHost attaches the lightweight container function hosting service to the OMS HTTP handler.
func (h *Handler) SetFunctionHost(svc *fnhost.Service) { h.fnhost = svc }

// SetServiceToken configures the shared internal service token guarding /api/v1/internal/runtimes/*.
func (h *Handler) SetServiceToken(tok string) { h.serviceToken = strings.TrimSpace(tok) }

func (h *Handler) requireFunctionHost(w http.ResponseWriter, r *http.Request) bool {
	if h.fnhost == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "FUNCTION_HOST_UNAVAILABLE",
			"function hosting service is not configured on this OMS instance"))
		return false
	}
	return true
}

func (h *Handler) requireInternalService(w http.ResponseWriter, r *http.Request) bool {
	if h.serviceToken != "" {
		got := strings.TrimSpace(r.Header.Get("X-Service-Token"))
		if got == "" {
			if authz := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(authz, "Bearer ") {
				got = strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
			}
		}
		if got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(h.serviceToken)) == 1 {
			return true
		}
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "INTERNAL_AUTH_REQUIRED",
			"valid internal service token is required for runtime routing control endpoints"))
		return false
	}
	// When no explicit service token is configured (e.g. unit/dev harness), require an authenticated SERVICE principal.
	p, err := h.auth.Authenticate(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return false
	}
	if !strings.EqualFold(p.Kind, "SERVICE") && !auth.HasAnyGroup(p, h.ownerGroups) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"internal runtime routing endpoints require a SERVICE principal"))
		return false
	}
	return true
}

func (h *Handler) listFunctionPackages(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	pkgs, err := h.fnhost.ListPackages(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":         ont,
		"availableDrivers": h.fnhost.AvailableDrivers(),
		"packages":         pkgs,
	})
}

func (h *Handler) getFunctionPackage(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	pkg, err := h.fnhost.GetPackage(r.Context(), ont, name)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rels, _ := h.fnhost.ListReleases(r.Context(), ont, name)
	auditEvents, _ := h.fnhost.ListAudit(r.Context(), ont, name, 30)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"package":          pkg,
		"releases":         rels,
		"audit":            auditEvents,
		"availableDrivers": h.fnhost.AvailableDrivers(),
	})
}

func (h *Handler) upsertFunctionPackage(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.UpdatePackageInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pkg, err := h.fnhost.UpsertPackage(r.Context(), ont, name, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pkg)
}

func (h *Handler) rotateFunctionPackageToken(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	pkg, err := h.fnhost.RotateToken(r.Context(), ont, name, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pkg)
}

func (h *Handler) listFunctionReleases(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	rels, err := h.fnhost.ListReleases(r.Context(), ont, name)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"releases": rels})
}

func (h *Handler) deployFunctionRelease(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.CreateReleaseInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if in.BranchForContractRef == "" {
		in.BranchForContractRef = requestBranch(r)
	}
	rel, err := h.fnhost.DeployRelease(r.Context(), ont, name, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rel)
}

func (h *Handler) updateFunctionRollout(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.RolloutUpdateInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pkg, err := h.fnhost.UpdateRollout(r.Context(), ont, name, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pkg)
}

func (h *Handler) promoteFunctionRelease(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.PromoteInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(in.Version) == "" {
		httpx.WriteError(w, r, apperr.BadRequest("VERSION_REQUIRED", "version is required"))
		return
	}
	rel, err := h.fnhost.PromoteRelease(r.Context(), ont, name, in.Version, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rel)
}

func (h *Handler) rollbackFunctionPackage(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.RollbackInput
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_JSON", "%v", err))
			return
		}
	}
	pkg, err := h.fnhost.Rollback(r.Context(), ont, name, in, principalFrom(r).ID, false)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pkg)
}

func (h *Handler) retireFunctionRelease(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	version := chi.URLParam(r, "version")
	rel, err := h.fnhost.RetireRelease(r.Context(), ont, name, version, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rel)
}

func (h *Handler) getFunctionReleaseLogs(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	version := chi.URLParam(r, "version")
	tail := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			tail = n
		}
	}
	logs, err := h.fnhost.GetReleaseLogs(r.Context(), ont, name, version, tail)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":    ont,
		"runtimeName": name,
		"version":     version,
		"tail":        tail,
		"logs":        logs,
	})
}

func (h *Handler) listFunctionHostAudit(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	runtimeName := strings.TrimSpace(r.URL.Query().Get("runtime"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	events, err := h.fnhost.ListAudit(r.Context(), ont, runtimeName, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (h *Handler) getInternalRuntimeRouting(w http.ResponseWriter, r *http.Request) {
	if !h.requireInternalService(w, r) {
		return
	}
	if !h.requireFunctionHost(w, r) {
		return
	}
	ctx := r.Context()
	if org := strings.TrimSpace(r.Header.Get("X-Org-ID")); org != "" {
		ctx = tenant.WithOrg(ctx, org)
	}
	entries, err := h.fnhost.BuildRoutingSnapshot(ctx)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (h *Handler) postInternalRuntimeAutoRollback(w http.ResponseWriter, r *http.Request) {
	if !h.requireInternalService(w, r) {
		return
	}
	if !h.requireFunctionHost(w, r) {
		return
	}
	var in fnhost.AutoRollbackInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if in.Ontology == "" || in.RuntimeName == "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "ontology and runtimeName are required"))
		return
	}
	pkg, err := h.fnhost.HandleAutoRollback(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pkg)
}
