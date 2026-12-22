package oms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// RuntimeChannel is the PostgreSQL LISTEN/NOTIFY channel fired when a function runtime changes.
const RuntimeChannel = "oms_runtime"

// DiscoveredFunction describes one function advertised by a runtime's GET /functions manifest.
type DiscoveredFunction struct {
	Ref         string `json:"ref"`
	Kind        string `json:"kind"` // action | query
	Description string `json:"description,omitempty"`
}

// FunctionRuntimeRecord is a row in oms.function_runtime.
type FunctionRuntimeRecord struct {
	Ontology             string               `json:"ontology"`
	Branch               string               `json:"branch,omitempty"`
	RuntimeName          string               `json:"runtimeName"`
	BaseURL              string               `json:"baseUrl"`
	AuthTokenRef         string               `json:"authTokenRef,omitempty"`
	TimeoutMs            int                  `json:"timeoutMs"`
	MaxConcurrency       int                  `json:"maxConcurrency"`
	Status               string               `json:"status"` // ACTIVE | DISABLED
	DiscoveredFunctions  []DiscoveredFunction `json:"discoveredFunctions"`
	HealthStatus         string               `json:"healthStatus"`
	LastCheckedAt        *time.Time           `json:"lastCheckedAt,omitempty"`
	DeletedInBranch      bool                 `json:"deletedInBranch,omitempty"`
	BaseHash             string               `json:"baseHash,omitempty"`
	TargetReleaseVersion string               `json:"targetReleaseVersion,omitempty"`
	UpdatedBy            string               `json:"updatedBy,omitempty"`
	UpdatedAt            time.Time            `json:"updatedAt"`
}

// ContentHash computes a deterministic SHA-256 digest of branch-governed runtime fields.
func (r FunctionRuntimeRecord) ContentHash() string {
	payload := struct {
		RuntimeName          string `json:"runtimeName"`
		BaseURL              string `json:"baseUrl"`
		AuthTokenRef         string `json:"authTokenRef"`
		TimeoutMs            int    `json:"timeoutMs"`
		MaxConcurrency       int    `json:"maxConcurrency"`
		Status               string `json:"status"`
		TargetReleaseVersion string `json:"targetReleaseVersion,omitempty"`
	}{
		RuntimeName:          r.RuntimeName,
		BaseURL:              r.BaseURL,
		AuthTokenRef:         r.AuthTokenRef,
		TimeoutMs:            r.TimeoutMs,
		MaxConcurrency:       r.MaxConcurrency,
		Status:               r.Status,
		TargetReleaseVersion: r.TargetReleaseVersion,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// UpsertRuntime inserts or updates a dynamic function runtime registration (main or branch overlay).
func (s *Store) UpsertRuntime(ctx context.Context, rec FunctionRuntimeRecord) (*FunctionRuntimeRecord, error) {
	if rec.TimeoutMs <= 0 {
		rec.TimeoutMs = 10000
	}
	if rec.Status == "" {
		rec.Status = "ACTIVE"
	}
	if rec.HealthStatus == "" {
		rec.HealthStatus = "UNKNOWN"
	}
	if rec.DiscoveredFunctions == nil {
		rec.DiscoveredFunctions = []DiscoveredFunction{}
	}
	branch := strings.TrimSpace(rec.Branch)
	if branch == "" {
		branch = tenant.BranchFrom(ctx)
	}
	rec.Branch = branch
	fnsJSON, err := json.Marshal(rec.DiscoveredFunctions)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	baseHash := rec.BaseHash
	if branch != tenant.DefaultBranch && baseHash == "" {
		if mainItems, merr := s.ListRuntimes(tenant.WithBranch(ctx, tenant.DefaultBranch), rec.Ontology); merr == nil {
			for _, m := range mainItems {
				if m.RuntimeName == rec.RuntimeName {
					baseHash = m.ContentHash()
					break
				}
			}
		}
	}
	var out FunctionRuntimeRecord
	var rawFns []byte
	err = s.db.QueryRow(ctx, `
INSERT INTO oms.function_runtime (
  org_id, ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
  status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
  target_release_version, updated_by, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12,$13,$14,$15,$16,now())
ON CONFLICT (org_id, ontology, branch, runtime_name) DO UPDATE SET
  base_url = EXCLUDED.base_url,
  auth_token_ref = EXCLUDED.auth_token_ref,
  timeout_ms = EXCLUDED.timeout_ms,
  max_concurrency = EXCLUDED.max_concurrency,
  status = EXCLUDED.status,
  discovered_functions = EXCLUDED.discovered_functions,
  health_status = EXCLUDED.health_status,
  last_checked_at = EXCLUDED.last_checked_at,
  deleted_in_branch = EXCLUDED.deleted_in_branch,
  base_hash = CASE WHEN oms.function_runtime.base_hash <> '' THEN oms.function_runtime.base_hash ELSE EXCLUDED.base_hash END,
  target_release_version = EXCLUDED.target_release_version,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
          status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
          target_release_version, updated_by, updated_at`,
		orgID, rec.Ontology, branch, rec.RuntimeName, rec.BaseURL, rec.AuthTokenRef, rec.TimeoutMs, rec.MaxConcurrency,
		rec.Status, string(fnsJSON), rec.HealthStatus, rec.LastCheckedAt, rec.DeletedInBranch, baseHash,
		rec.TargetReleaseVersion, rec.UpdatedBy,
	).Scan(
		&out.Ontology, &out.Branch, &out.RuntimeName, &out.BaseURL, &out.AuthTokenRef, &out.TimeoutMs, &out.MaxConcurrency,
		&out.Status, &rawFns, &out.HealthStatus, &out.LastCheckedAt, &out.DeletedInBranch, &out.BaseHash,
		&out.TargetReleaseVersion, &out.UpdatedBy, &out.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawFns, &out.DiscoveredFunctions)
	if branch == tenant.DefaultBranch {
		_, _ = s.db.Exec(ctx, `SELECT pg_notify($1, $2)`, RuntimeChannel, rec.Ontology+":"+rec.RuntimeName)
	}
	return &out, nil
}

// ListRuntimes returns registered function runtimes (with CoW branch overlay when branch != main).
func (s *Store) ListRuntimes(ctx context.Context, ontology string) ([]FunctionRuntimeRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	var (
		rows pgx.Rows
		err  error
	)
	if ontology != "" {
		if branch == tenant.DefaultBranch {
			rows, err = s.db.Query(ctx, `
SELECT ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
       status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
       target_release_version, updated_by, updated_at
FROM oms.function_runtime WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND deleted_in_branch = false ORDER BY runtime_name`, orgID, ontology)
		} else {
			rows, err = s.db.Query(ctx, `
SELECT ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
       status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
       target_release_version, updated_by, updated_at
FROM oms.function_runtime WHERE org_id = $1 AND ontology = $2 AND branch IN ($3, 'main')
ORDER BY runtime_name, CASE WHEN branch = $3 THEN 0 ELSE 1 END`, orgID, ontology, branch)
		}
	} else {
		rows, err = s.db.Query(ctx, `
SELECT ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
       status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
       target_release_version, updated_by, updated_at
FROM oms.function_runtime WHERE org_id = $1 AND branch = 'main' AND deleted_in_branch = false ORDER BY ontology, runtime_name`, orgID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FunctionRuntimeRecord{}
	seen := map[string]bool{}
	for rows.Next() {
		var r FunctionRuntimeRecord
		var rawFns []byte
		if err := rows.Scan(
			&r.Ontology, &r.Branch, &r.RuntimeName, &r.BaseURL, &r.AuthTokenRef, &r.TimeoutMs, &r.MaxConcurrency,
			&r.Status, &rawFns, &r.HealthStatus, &r.LastCheckedAt, &r.DeletedInBranch, &r.BaseHash,
			&r.TargetReleaseVersion, &r.UpdatedBy, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		key := r.Ontology + ":" + r.RuntimeName
		if seen[key] {
			continue
		}
		seen[key] = true
		if r.DeletedInBranch {
			continue
		}
		_ = json.Unmarshal(rawFns, &r.DiscoveredFunctions)
		if r.DiscoveredFunctions == nil {
			r.DiscoveredFunctions = []DiscoveredFunction{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteRuntime removes a function runtime on main, or writes a CoW tombstone overlay on a draft branch.
func (s *Store) DeleteRuntime(ctx context.Context, ontology, runtimeName string) error {
	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	if branch == tenant.DefaultBranch {
		tag, err := s.db.Exec(ctx, `DELETE FROM oms.function_runtime WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND runtime_name = $3`, orgID, ontology, runtimeName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		_, _ = s.db.Exec(ctx, `SELECT pg_notify($1, $2)`, RuntimeChannel, ontology+":"+runtimeName)
		return nil
	}
	var mainRec *FunctionRuntimeRecord
	if mainItems, err := s.ListRuntimes(tenant.WithBranch(ctx, tenant.DefaultBranch), ontology); err == nil {
		for _, m := range mainItems {
			if m.RuntimeName == runtimeName {
				cp := m
				mainRec = &cp
				break
			}
		}
	}
	if mainRec == nil {
		tag, err := s.db.Exec(ctx, `DELETE FROM oms.function_runtime WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND runtime_name = $4`, orgID, ontology, branch, runtimeName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return nil
	}
	_, err := s.UpsertRuntime(ctx, FunctionRuntimeRecord{
		Ontology:        ontology,
		Branch:          branch,
		RuntimeName:     runtimeName,
		BaseURL:         mainRec.BaseURL,
		Status:          "DISABLED",
		DeletedInBranch: true,
		BaseHash:        mainRec.ContentHash(),
	})
	return err
}

// probeRuntimeManifest calls GET <baseURL>/functions to verify reachability and discover exported functions.
func probeRuntimeManifest(ctx context.Context, baseURL string) (string, []DiscoveredFunction) {
	c := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/functions", nil)
	if err != nil {
		return "UNREACHABLE", nil
	}
	resp, err := c.Do(req)
	if err != nil {
		return "UNREACHABLE", nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("HTTP_%d", resp.StatusCode), nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "HEALTHY", nil
	}
	var parsed struct {
		Functions []DiscoveredFunction `json:"functions"`
	}
	if json.Unmarshal(raw, &parsed) == nil {
		return "HEALTHY", parsed.Functions
	}
	return "HEALTHY", nil
}

func (h *Handler) listAllRuntimes(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListRuntimes(r.Context(), "")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	items = slices.DeleteFunc(items, func(rt FunctionRuntimeRecord) bool { return !p.MayUseOntology(rt.Ontology) })
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runtimes": items})
}

func (h *Handler) listOntologyRuntimes(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	branch := requestBranch(r)
	ctx := tenant.WithBranch(r.Context(), branch)
	items, err := h.store.ListRuntimes(ctx, ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ontology": ont, "branch": branch, "runtimes": items})
}

func (h *Handler) upsertRuntime(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	branch := requestBranch(r)
	if branch != MainBranch && !h.requireOpenBranch(w, r, ont, branch) {
		return
	}
	if !spec.ValidRuntimeName(name) {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_RUNTIME_NAME", "runtime name %q must match ^[a-z][a-z0-9_-]{0,63}$", name))
		return
	}
	var body struct {
		BaseURL              string `json:"baseUrl"`
		AuthTokenRef         string `json:"authTokenRef"`
		TimeoutMs            int    `json:"timeoutMs"`
		MaxConcurrency       int    `json:"maxConcurrency"`
		Status               string `json:"status"`
		TargetReleaseVersion string `json:"targetReleaseVersion"`
		SkipProbe            bool   `json:"skipProbe"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_JSON", "%v", err))
		return
	}
	if strings.TrimSpace(body.BaseURL) != "" {
		u, err := url.Parse(strings.TrimSpace(body.BaseURL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_BASE_URL", "baseUrl must be a valid http(s) URL"))
			return
		}
	} else if strings.TrimSpace(body.TargetReleaseVersion) == "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BASE_URL", "baseUrl or targetReleaseVersion is required"))
		return
	}
	if body.Status != "" && body.Status != "ACTIVE" && body.Status != "DISABLED" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_STATUS", "status must be ACTIVE or DISABLED"))
		return
	}
	health := "UNKNOWN"
	var discovered []DiscoveredFunction
	var checkedAt *time.Time
	if !body.SkipProbe && strings.TrimSpace(body.BaseURL) != "" {
		health, discovered = probeRuntimeManifest(r.Context(), body.BaseURL)
		now := time.Now().UTC()
		checkedAt = &now
	}
	ctx := tenant.WithBranch(r.Context(), branch)
	saved, err := h.store.UpsertRuntime(ctx, FunctionRuntimeRecord{
		Ontology:             ont,
		Branch:               branch,
		RuntimeName:          name,
		BaseURL:              strings.TrimRight(strings.TrimSpace(body.BaseURL), "/"),
		AuthTokenRef:         strings.TrimSpace(body.AuthTokenRef),
		TimeoutMs:            body.TimeoutMs,
		MaxConcurrency:       body.MaxConcurrency,
		Status:               body.Status,
		DiscoveredFunctions:  discovered,
		HealthStatus:         health,
		LastCheckedAt:        checkedAt,
		TargetReleaseVersion: strings.TrimSpace(body.TargetReleaseVersion),
		UpdatedBy:            principalFrom(r).ID,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) deleteRuntime(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	branch := requestBranch(r)
	if branch != MainBranch && !h.requireOpenBranch(w, r, ont, branch) {
		return
	}
	ctx := tenant.WithBranch(r.Context(), branch)
	if err := h.store.DeleteRuntime(ctx, ont, name); err != nil {
		if err == pgx.ErrNoRows {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "RUNTIME_NOT_FOUND", "runtime %q not found on %q", name, ont))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "ontology": ont, "branch": branch, "runtimeName": name})
}
