package oms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/tenant"
)

const (
	GitOpsProviderGitHub = "GITHUB"
	GitOpsProviderGitLab = "GITLAB"
	GitOpsProviderGitea  = "GITEA"

	studioActionGitOpsConfig = "GITOPS_CONFIG_UPSERT"
	studioActionGitOpsSync   = "GITOPS_WEBHOOK_SYNC"
)

// GitOpsConfig stores per-ontology inbound GitOps webhook verification & 10-gate status writeback settings.
type GitOpsConfig struct {
	Ontology             string    `json:"ontology"`
	Enabled              bool      `json:"enabled"`
	Provider             string    `json:"provider"` // GITHUB | GITLAB | GITEA
	WebhookSecretRef     string    `json:"webhookSecretRef"`
	StatusCallbackURL    string    `json:"statusCallbackUrl,omitempty"`
	StatusTokenSecretRef string    `json:"statusTokenSecretRef,omitempty"`
	AutoCreateProposal   bool      `json:"autoCreateProposal"`
	UpdatedBy            string    `json:"updatedBy,omitempty"`
	UpdatedAt            time.Time `json:"updatedAt,omitempty"`
}

// GitOpsWebhookPayload accepts GitHub, GitLab, or Gitea push/PR payloads plus ontology source files.
type GitOpsWebhookPayload struct {
	Ref         string       `json:"ref,omitempty"`
	Branch      string       `json:"branch,omitempty"`
	HeadSHA     string       `json:"headSha,omitempty"`
	After       string       `json:"after,omitempty"`
	Title       string       `json:"title,omitempty"`
	Description string       `json:"description,omitempty"`
	Author      string       `json:"author,omitempty"`
	StatusURL   string       `json:"statusUrl,omitempty"`
	Files       []SourceFile `json:"files,omitempty"`
	PullRequest *struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Head  struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"pull_request,omitempty"`
	ObjectAttributes *struct {
		Title        string `json:"title"`
		Description  string `json:"description"`
		SourceBranch string `json:"source_branch"`
		LastCommit   struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"object_attributes,omitempty"`
}

// GitOpsWebhookResult summarizes the inbound sync and 10-gate commit status writeback outcome.
type GitOpsWebhookResult struct {
	Ontology           string          `json:"ontology"`
	Provider           string          `json:"provider"`
	Branch             string          `json:"branch"`
	HeadVersion        int64           `json:"headVersion"`
	CommitSHA          string          `json:"commitSha,omitempty"`
	ProposalID         string          `json:"proposalId,omitempty"`
	ProposalNumber     int64           `json:"proposalNumber,omitempty"`
	CanMerge           bool            `json:"canMerge"`
	Checks             []ProposalCheck `json:"checks"`
	StatusWriteback    string          `json:"statusWriteback"` // SKIPPED | DELIVERED | BLOCKED_BY_EGRESS | FAILED
	StatusWritebackErr string          `json:"statusWritebackError,omitempty"`
}

// GetGitOpsConfig loads the latest tenant-scoped GitOps config for an ontology (zero-DDL via oms.studio_audit).
func (s *Service) GetGitOpsConfig(ctx context.Context, ontology string) (*GitOpsConfig, error) {
	orgID := tenant.OrgFrom(ctx)
	def := &GitOpsConfig{
		Ontology:           ontology,
		Enabled:            false,
		Provider:           GitOpsProviderGitHub,
		AutoCreateProposal: true,
	}
	if s.store == nil || s.store.db == nil {
		return def, nil
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var raw []byte
	var actor string
	var createdAt time.Time
	err = tx.QueryRow(ctx, `
SELECT details, actor, created_at
FROM oms.studio_audit
WHERE org_id = $1 AND ontology = $2 AND action = 'PROTECTION_UPDATE' AND details->>'_kind' = $3
ORDER BY id DESC
LIMIT 1`, orgID, ontology, studioActionGitOpsConfig).Scan(&raw, &actor, &createdAt)
	if err != nil {
		return def, nil
	}
	var cfg GitOpsConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return def, nil
	}
	cfg.Ontology = ontology
	cfg.UpdatedBy = actor
	cfg.UpdatedAt = createdAt
	if cfg.Provider == "" {
		cfg.Provider = GitOpsProviderGitHub
	}
	return &cfg, nil
}

// UpsertGitOpsConfig persists a tenant-scoped GitOps webhook configuration under strict PG 19 FORCE RLS.
func (s *Service) UpsertGitOpsConfig(ctx context.Context, ontology string, cfg GitOpsConfig, actor string) (*GitOpsConfig, error) {
	cfg.Ontology = ontology
	cfg.Provider = strings.ToUpper(strings.TrimSpace(cfg.Provider))
	if cfg.Provider == "" {
		cfg.Provider = GitOpsProviderGitHub
	}
	switch cfg.Provider {
	case GitOpsProviderGitHub, GitOpsProviderGitLab, GitOpsProviderGitea:
	default:
		return nil, apperr.BadRequest("INVALID_GITOPS_PROVIDER", "provider must be GITHUB, GITLAB, or GITEA")
	}
	cfg.WebhookSecretRef = strings.TrimSpace(cfg.WebhookSecretRef)
	cfg.StatusCallbackURL = strings.TrimSpace(cfg.StatusCallbackURL)
	cfg.StatusTokenSecretRef = strings.TrimSpace(cfg.StatusTokenSecretRef)
	if cfg.Enabled && cfg.WebhookSecretRef == "" {
		return nil, apperr.BadRequest("MISSING_WEBHOOK_SECRET_REF", "webhookSecretRef is required when GitOps webhook is enabled")
	}
	cfg.UpdatedBy = actor
	cfg.UpdatedAt = time.Now().UTC()

	rawMap := map[string]any{
		"_kind":                studioActionGitOpsConfig,
		"ontology":             cfg.Ontology,
		"enabled":              cfg.Enabled,
		"provider":             cfg.Provider,
		"webhookSecretRef":     cfg.WebhookSecretRef,
		"statusCallbackUrl":    cfg.StatusCallbackURL,
		"statusTokenSecretRef": cfg.StatusTokenSecretRef,
		"autoCreateProposal":   cfg.AutoCreateProposal,
	}
	raw, err := json.Marshal(rawMap)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO oms.studio_audit (org_id, ontology, branch, action, actor, summary, details)
VALUES ($1, $2, $3, 'PROTECTION_UPDATE', $4, $5, $6::jsonb)`,
		orgID, ontology, MainBranch, actor,
		fmt.Sprintf("Configured inbound GitOps webhook (%s, enabled=%v)", cfg.Provider, cfg.Enabled), string(raw)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func verifyGitOpsHMACSignature(provider string, secret string, rawBody []byte, headers http.Header) bool {
	if strings.TrimSpace(secret) == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	expectedHex := hex.EncodeToString(mac.Sum(nil))

	checkHex := func(sig string) bool {
		sig = strings.TrimSpace(sig)
		sig = strings.TrimPrefix(sig, "sha256=")
		if sig == "" {
			return false
		}
		return hmac.Equal([]byte(strings.ToLower(sig)), []byte(strings.ToLower(expectedHex)))
	}

	switch strings.ToUpper(strings.TrimSpace(provider)) {
	case GitOpsProviderGitLab:
		if sig := headers.Get("X-Gitlab-Signature"); sig != "" {
			return checkHex(sig)
		}
		if tok := strings.TrimSpace(headers.Get("X-Gitlab-Token")); tok != "" {
			return hmac.Equal([]byte(tok), []byte(secret))
		}
		return false
	case GitOpsProviderGitea:
		if sig := headers.Get("X-Gitea-Signature"); sig != "" {
			return checkHex(sig)
		}
		return checkHex(headers.Get("X-Hub-Signature-256"))
	default: // GITHUB
		return checkHex(headers.Get("X-Hub-Signature-256"))
	}
}

func (h *Handler) getGitOpsConfig(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	cfg, err := h.svc.GetGitOpsConfig(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (h *Handler) putGitOpsConfig(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	var in GitOpsConfig
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	saved, err := h.svc.UpsertGitOpsConfig(r.Context(), ont, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) handleGitOpsWebhook(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	orgID := strings.TrimSpace(r.Header.Get(tenant.OrgHeader))
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx := tenant.WithOrg(r.Context(), orgID)

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "failed to read webhook body"))
		return
	}

	cfg, err := h.svc.GetGitOpsConfig(ctx, ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !cfg.Enabled {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "GITOPS_WEBHOOK_DISABLED",
			"inbound GitOps webhook is not enabled for ontology %q", ont))
		return
	}

	secretVal := ""
	if h.secrets != nil && cfg.WebhookSecretRef != "" {
		secretVal, err = h.secrets.ResolveValue(ctx, cfg.WebhookSecretRef)
		if err != nil {
			httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "GITOPS_SECRET_UNAVAILABLE",
				"failed to resolve GitOps webhook secret: %v", err))
			return
		}
	} else {
		secretVal = strings.TrimPrefix(cfg.WebhookSecretRef, "literal:")
	}

	if !verifyGitOpsHMACSignature(cfg.Provider, secretVal, rawBody, r.Header) {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "GITOPS_SIGNATURE_INVALID",
			"invalid or missing %s HMAC webhook signature", cfg.Provider))
		return
	}

	var payload GitOpsWebhookPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_JSON", "invalid GitOps webhook payload: %v", err))
		return
	}

	branch := strings.TrimSpace(payload.Branch)
	commitSHA := strings.TrimSpace(payload.HeadSHA)
	if commitSHA == "" {
		commitSHA = strings.TrimSpace(payload.After)
	}
	title := strings.TrimSpace(payload.Title)
	desc := strings.TrimSpace(payload.Description)
	author := strings.TrimSpace(payload.Author)

	if payload.PullRequest != nil {
		if branch == "" {
			branch = strings.TrimSpace(payload.PullRequest.Head.Ref)
		}
		if commitSHA == "" {
			commitSHA = strings.TrimSpace(payload.PullRequest.Head.SHA)
		}
		if title == "" {
			title = strings.TrimSpace(payload.PullRequest.Title)
		}
		if desc == "" {
			desc = strings.TrimSpace(payload.PullRequest.Body)
		}
		if author == "" {
			author = strings.TrimSpace(payload.PullRequest.User.Login)
		}
	}
	if payload.ObjectAttributes != nil {
		if branch == "" {
			branch = strings.TrimSpace(payload.ObjectAttributes.SourceBranch)
		}
		if commitSHA == "" {
			commitSHA = strings.TrimSpace(payload.ObjectAttributes.LastCommit.ID)
		}
		if title == "" {
			title = strings.TrimSpace(payload.ObjectAttributes.Title)
		}
		if desc == "" {
			desc = strings.TrimSpace(payload.ObjectAttributes.Description)
		}
	}
	if branch == "" && payload.Ref != "" {
		branch = strings.TrimPrefix(strings.TrimSpace(payload.Ref), "refs/heads/")
	}
	if branch == "" {
		httpx.WriteError(w, r, apperr.BadRequest("MISSING_BRANCH", "GitOps webhook payload must specify a branch"))
		return
	}
	if strings.EqualFold(branch, MainBranch) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "GITOPS_MAIN_DIRECT_FORBIDDEN",
			"inbound GitOps webhooks cannot push directly to main; target a draft branch"))
		return
	}
	if author == "" {
		author = "gitops-bot"
	}
	if title == "" {
		title = fmt.Sprintf("GitOps sync: %s", branch)
	}

	// Ensure draft branch exists, then commit incoming YAML files if provided.
	br, err := h.svc.GetBranch(ctx, ont, branch)
	if err != nil || br == nil {
		br, err = h.svc.CreateBranch(ctx, ont, branch, author)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	headVer := br.HeadVersion
	if len(payload.Files) > 0 {
		pubRes, perr := h.svc.PublishBranch(ctx, ont, branch, payload.Files, author)
		if perr != nil {
			httpx.WriteError(w, r, perr)
			return
		}
		headVer = pubRes.Version
	}

	// Find or create an active ChangeProposal for this branch, then evaluate all 10 gates.
	var prop *ChangeProposal
	if existing, lerr := h.store.ListProposals(ctx, ont, ProposalFilter{Branch: branch}); lerr == nil {
		for i := range existing {
			if isProposalActive(existing[i].Status) {
				prop = &existing[i]
				break
			}
		}
	}
	if prop == nil && cfg.AutoCreateProposal {
		created, cerr := h.svc.CreateProposal(ctx, ont, CreateProposalInput{
			Title:             title,
			Description:       desc,
			SourceBranch:      branch,
			SubmitImmediately: true,
		}, author)
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		prop = created
	}

	var detail *ProposalDetail
	if prop != nil {
		detail, err = h.svc.GetProposalDetail(ctx, ont, prop.ID)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}

	res := GitOpsWebhookResult{
		Ontology:        ont,
		Provider:        cfg.Provider,
		Branch:          branch,
		HeadVersion:     headVer,
		CommitSHA:       commitSHA,
		Checks:          []ProposalCheck{},
		StatusWriteback: "SKIPPED",
	}
	if detail != nil {
		res.ProposalID = detail.Proposal.ID
		res.ProposalNumber = detail.Proposal.Number
		res.CanMerge = detail.CanMerge
		res.Checks = detail.Checks
	}

	callbackURL := strings.TrimSpace(cfg.StatusCallbackURL)
	if callbackURL == "" {
		callbackURL = strings.TrimSpace(payload.StatusURL)
	}
	if commitSHA != "" && strings.Contains(callbackURL, "{sha}") {
		callbackURL = strings.ReplaceAll(callbackURL, "{sha}", commitSHA)
	}
	if callbackURL != "" && detail != nil {
		if h.egress != nil {
			check, cerr := h.egress.CheckURL(ctx, callbackURL)
			if cerr != nil || !check.Allowed {
				res.StatusWriteback = "BLOCKED_BY_EGRESS"
				if cerr != nil {
					res.StatusWritebackErr = cerr.Error()
				} else {
					res.StatusWritebackErr = check.Reason
				}
			}
		}
		if res.StatusWriteback != "BLOCKED_BY_EGRESS" {
			wbState := "success"
			if !detail.CanMerge {
				wbState = "failure"
			}
			wbBody := map[string]any{
				"provider":    cfg.Provider,
				"ontology":    ont,
				"branch":      branch,
				"commitSha":   commitSHA,
				"proposalId":  detail.Proposal.ID,
				"state":       wbState,
				"canMerge":    detail.CanMerge,
				"context":     "ontology-platform/10-gate-checks",
				"description": fmt.Sprintf("%d gates evaluated (canMerge=%v)", len(detail.Checks), detail.CanMerge),
				"checks":      detail.Checks,
			}
			rawWB, _ := json.Marshal(wbBody)
			cbReq, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, callbackURL, bytes.NewReader(rawWB))
			if reqErr != nil {
				res.StatusWriteback = "FAILED"
				res.StatusWritebackErr = reqErr.Error()
			} else {
				cbReq.Header.Set("Content-Type", "application/json")
				if cfg.StatusTokenSecretRef != "" && h.secrets != nil {
					if tok, terr := h.secrets.ResolveValue(ctx, cfg.StatusTokenSecretRef); terr == nil && strings.TrimSpace(tok) != "" {
						cbReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tok))
					}
				}
				client := obs.Client(10 * time.Second)
				resp, doErr := client.Do(cbReq)
				if doErr != nil {
					res.StatusWriteback = "FAILED"
					res.StatusWritebackErr = doErr.Error()
				} else {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
					resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						res.StatusWriteback = "DELIVERED"
					} else {
						res.StatusWriteback = "FAILED"
						res.StatusWritebackErr = fmt.Sprintf("HTTP %d from status callback", resp.StatusCode)
					}
				}
			}
		}
	}

	h.svc.recordStudioAudit(ctx, ont, branch, "BRANCH_SAVE", author,
		fmt.Sprintf("Inbound GitOps webhook (%s) synced branch %s (%d checks, writeback=%s)", cfg.Provider, branch, len(res.Checks), res.StatusWriteback),
		map[string]any{
			"_kind":           studioActionGitOpsSync,
			"provider":        cfg.Provider,
			"commitSha":       commitSHA,
			"proposalId":      res.ProposalID,
			"checksCount":     len(res.Checks),
			"canMerge":        res.CanMerge,
			"statusWriteback": res.StatusWriteback,
		})

	httpx.WriteJSON(w, http.StatusOK, res)
}
