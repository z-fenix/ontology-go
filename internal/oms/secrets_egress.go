package oms

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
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
	principal := principalFrom(r)
	orgID := tenant.OrgFrom(r.Context())
	if orgID == "" {
		orgID = principal.OrgID
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	if h.egress.Pool != nil {
		var requireDual bool
		_ = tenant.WithReadTx(tenant.WithOrg(r.Context(), orgID), h.egress.Pool, func(tx pgx.Tx) error {
			err := tx.QueryRow(r.Context(), `
SELECT require_dual_approval_for_security
FROM iam.security_governance_policy
WHERE org_id = $1`, orgID).Scan(&requireDual)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		})
		if requireDual {
			just := audit.JustificationFromHeaders(r.Header)
			if len(just) < 8 {
				httpx.WriteError(w, r, apperr.New(http.StatusPreconditionRequired, "SECURITY_JUSTIFICATION_REQUIRED",
					"EGRESS_POLICY change requires X-Onto-Checkpoint-Justification (>= 8 characters) when Four-Eyes security governance is enabled"))
				return
			}
			reqID := "secchg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
			payloadRaw, _ := json.Marshal(in)
			diffSummary := fmt.Sprintf("Update egress policy (mode=%s, allowedHosts=%d, blockPrivateIps=%v, requireHttps=%v)",
				in.Mode, len(in.AllowedHosts), in.BlockPrivateIPs, in.RequireHTTPS)
			now := time.Now().UTC()
			if err := tenant.WithTx(tenant.WithOrg(r.Context(), orgID), h.egress.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(r.Context(), `
INSERT INTO iam.security_change_request (
  id, org_id, change_kind, target_id, payload_json, diff_summary, requested_by,
  justification, status, created_at, updated_at
) VALUES ($1,$2,'EGRESS_POLICY',$3,$4,$5,$6,$7,'PENDING',$8,$8)`,
					reqID, orgID, orgID, payloadRaw, diffSummary, principal.ID, just, now)
				return err
			}); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			if h.notifySvc != nil {
				_, _ = h.notifySvc.Emit(tenant.WithOrg(r.Context(), orgID), notify.Event{
					Ontology:        "platform",
					Category:        "ACTION_APPROVAL",
					Severity:        "WARNING",
					Title:           fmt.Sprintf("Security Four-Eyes approval required: EGRESS_POLICY (%s)", orgID),
					Body:            fmt.Sprintf("%s requested EGRESS_POLICY update: %s. Justification: %s", principal.ID, diffSummary, just),
					ResourceKind:    "SECURITY_CHANGE_REQUEST",
					ResourceID:      reqID,
					RequesterID:     principal.ID,
					ExcludeActorID:  principal.ID,
					RecipientGroups: []string{"sys_admin", "platform_admin"},
				})
			}
			httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
				"status":          "PENDING_APPROVAL",
				"changeRequestId": reqID,
				"diffSummary":     diffSummary,
			})
			return
		}
	}
	pol, err := h.egress.UpsertPolicy(r.Context(), principal.ID, in)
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
