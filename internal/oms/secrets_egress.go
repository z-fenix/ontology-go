package oms

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
)

// SetSecrets attaches the AES-256-GCM Secrets Vault store and per-tenant Egress Allowlist store.
func (h *Handler) SetSecrets(provider *secrets.Provider, egress *secrets.EgressStore) {
	h.vault = provider.BuiltIn
	h.secrets = provider
	h.egress = egress
}

func (h *Handler) listSecrets(w http.ResponseWriter, r *http.Request) {
	if h.vault == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"enabled": false,
			"secrets": []secrets.SecretMeta{},
		})
		return
	}
	list, err := h.vault.List(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"enabled": true,
		"secrets": list,
	})
}

// secretName returns the name in the request's path. It may contain slashes (mro/db), which arrive escaped or, after a
// proxy has decoded them, as further segments.
func secretName(r *http.Request) string {
	name := chi.URLParam(r, "name")
	if rest := chi.URLParam(r, "*"); rest != "" {
		name += "/" + rest
	}
	if decoded, err := url.PathUnescape(name); err == nil {
		name = decoded
	}
	return strings.TrimSpace(name)
}

func (h *Handler) putSecret(w http.ResponseWriter, r *http.Request) {
	if h.vault == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "SECRETS_VAULT_UNAVAILABLE",
			"Secrets Vault requires ONTO_SECRETS_MASTER_KEY to be configured"))
		return
	}
	var in secrets.SetSecretRequest
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if pName := secretName(r); pName != "" {
		in.Name = pName
	}
	meta, err := h.vault.Set(r.Context(), principalFrom(r).ID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, meta)
}

func (h *Handler) deleteSecret(w http.ResponseWriter, r *http.Request) {
	if h.vault == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "SECRETS_VAULT_UNAVAILABLE",
			"Secrets Vault requires ONTO_SECRETS_MASTER_KEY to be configured"))
		return
	}
	name := secretName(r)
	if err := h.vault.Delete(r.Context(), principalFrom(r).ID, name); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (h *Handler) listSecretAudit(w http.ResponseWriter, r *http.Request) {
	if h.vault == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"audit": []secrets.AuditEntry{}})
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	entries, err := h.vault.ListAudit(r.Context(), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"audit": entries})
}

func (h *Handler) getEgressPolicy(w http.ResponseWriter, r *http.Request) {
	pol, err := h.egress.GetPolicy(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pol)
}

func (h *Handler) putEgressPolicy(w http.ResponseWriter, r *http.Request) {
	if h.egress == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "EGRESS_STORE_UNAVAILABLE", "egress policy store is unavailable"))
		return
	}
	var in secrets.EgressPolicy
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pol, err := h.egress.UpsertPolicy(r.Context(), principalFrom(r).ID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pol)
}

func (h *Handler) checkEgressURL(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(in.URL) == "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_URL", "url is required"))
		return
	}
	res, err := h.egress.CheckURL(r.Context(), in.URL)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
