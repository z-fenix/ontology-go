package oms

import (
	"net/http"
	"net/netip"
	"strings"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// checkPipelineEgress tells pipeline-runner whether an organization may connect to the address of a connector. The
// runner asks about any organization, so it needs its token; membership in an owner group is not enough.
func (h *Handler) checkPipelineEgress(w http.ResponseWriter, r *http.Request) {
	if !h.hasRunnerToken(r) {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "UNAUTHORIZED", "invalid pipeline-runner callback token"))
		return
	}
	var req pipeline.RunnerEgressCheck
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orgID := strings.TrimSpace(req.OrgID)
	if orgID == "" {
		httpx.WriteError(w, r, apperr.BadRequest("ORG_REQUIRED", "orgId is required"))
		return
	}
	var address netip.Addr
	if req.Address != "" {
		var err error
		if address, err = netip.ParseAddr(req.Address); err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_ADDRESS", "address must be an IP address"))
			return
		}
	}
	res, err := h.egress.CheckConnection(tenant.WithOrg(r.Context(), orgID), req.Protocol, req.Host, address)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	decision := pipeline.RunnerEgressDecision{Allowed: res.Allowed}
	if !res.Allowed {
		decision.Reason = res.Reason
	}
	httpx.WriteJSON(w, http.StatusOK, decision)
}
