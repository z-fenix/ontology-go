package oms

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var reSDKAppName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// SDKApplication is one row of oms.sdk_application defining a least-privilege application SDK scope.
type SDKApplication struct {
	ID               string    `json:"id"`
	OrgID            string    `json:"orgId"`
	Ontology         string    `json:"ontology"`
	APIName          string    `json:"apiName"`
	DisplayName      string    `json:"displayName"`
	Description      string    `json:"description,omitempty"`
	OAuthClientID    string    `json:"oauthClientId,omitempty"`
	ObjectTypes      []string  `json:"objectTypes"`
	Interfaces       []string  `json:"interfaces"`
	LinkTypes        []string  `json:"linkTypes"`
	ActionTypes      []string  `json:"actionTypes"`
	FunctionTypes    []string  `json:"functionTypes"`
	AgentTypes       []string  `json:"agentTypes"`
	IncludeMediaSets bool      `json:"includeMediaSets"`
	LatestSDKVersion string    `json:"latestSdkVersion"`
	CreatedBy        string    `json:"createdBy"`
	UpdatedBy        string    `json:"updatedBy"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// SDKApplicationInput creates or updates a registered SDK application.
type SDKApplicationInput struct {
	APIName          string   `json:"apiName"`
	DisplayName      string   `json:"displayName"`
	Description      string   `json:"description,omitempty"`
	OAuthClientID    string   `json:"oauthClientId,omitempty"`
	ObjectTypes      []string `json:"objectTypes"`
	Interfaces       []string `json:"interfaces"`
	LinkTypes        []string `json:"linkTypes"`
	ActionTypes      []string `json:"actionTypes"`
	FunctionTypes    []string `json:"functionTypes"`
	AgentTypes       []string `json:"agentTypes"`
	IncludeMediaSets bool     `json:"includeMediaSets"`
	LatestSDKVersion string   `json:"latestSdkVersion,omitempty"`
}

// SDKApplicationDetail enriches an SDKApplication with live transitive closure and ontology drift against active HEAD or a draft branch.
type SDKApplicationDetail struct {
	SDKApplication
	Branch            string               `json:"branch"`
	PreReleaseVersion string               `json:"preReleaseVersion,omitempty"`
	OntologyVersion   int64                `json:"ontologyVersion"`
	Closure           codegen.SubsetReport `json:"closure"`
	Drift             []codegen.DriftIssue `json:"drift"`
	DriftCount        int                  `json:"driftCount"`
}

// SDKApplicationRelease is one immutable row of oms.sdk_application_release.
type SDKApplicationRelease struct {
	ID              string               `json:"id"`
	OrgID           string               `json:"orgId"`
	AppID           string               `json:"appId"`
	Ontology        string               `json:"ontology"`
	SDKVersion      string               `json:"sdkVersion"`
	OntologyVersion int64                `json:"ontologyVersion"`
	Languages       []string             `json:"languages"`
	ScopeSnapshot   codegen.SubsetReport `json:"scopeSnapshot"`
	ChecksumSHA256  string               `json:"checksumSha256"`
	Notes           string               `json:"notes,omitempty"`
	CreatedBy       string               `json:"createdBy"`
	CreatedAt       time.Time            `json:"createdAt"`
}

// GenerateSDKInput selects language, optional draft branch, and language-specific flags for app-scoped SDK codegen.
type GenerateSDKInput struct {
	Lang        string `json:"lang"`
	Branch      string `json:"branch,omitempty"`
	SDKVersion  string `json:"sdkVersion,omitempty"`
	JavaPackage string `json:"javaPackage,omitempty"`
	JavaClass   string `json:"javaClass,omitempty"`
	GoPackage   string `json:"goPackage,omitempty"`
}

// CreateSDKReleaseInput records a new immutable SemVer release for an SDK application (main branch only).
type CreateSDKReleaseInput struct {
	SDKVersion string   `json:"sdkVersion"`
	Branch     string   `json:"branch,omitempty"`
	Languages  []string `json:"languages,omitempty"`
	Notes      string   `json:"notes,omitempty"`
}

// GeneratedSDKArtifact is the compiled source or npm tarball artifact generated for an SDK application.
type GeneratedSDKArtifact struct {
	Lang            string               `json:"lang"`
	Branch          string               `json:"branch"`
	IsPreRelease    bool                 `json:"isPreRelease"`
	Filename        string               `json:"filename"`
	ContentType     string               `json:"contentType"`
	ChecksumSHA256  string               `json:"checksumSha256"`
	OntologyVersion int64                `json:"ontologyVersion"`
	SDKVersion      string               `json:"sdkVersion"`
	Closure         codegen.SubsetReport `json:"closure"`
	Drift           []codegen.DriftIssue `json:"drift"`
	IsBinary        bool                 `json:"isBinary"`
	Bytes           []byte               `json:"-"`
}

func newSDKAppID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "sdkapp_" + hex.EncodeToString(b[:])
}

func newSDKReleaseID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "sdkrel_" + hex.EncodeToString(b[:])
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func cleanStringSlice(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func (a SDKApplication) toSubsetSpec(overrideVer string) codegen.SubsetSpec {
	ver := strings.TrimSpace(overrideVer)
	if ver == "" {
		ver = a.LatestSDKVersion
	}
	if ver == "" {
		ver = "0.1.0"
	}
	return codegen.SubsetSpec{
		AppID:            a.APIName,
		SDKVersion:       ver,
		OAuthClientID:    a.OAuthClientID,
		ObjectTypes:      a.ObjectTypes,
		Interfaces:       a.Interfaces,
		LinkTypes:        a.LinkTypes,
		ActionTypes:      a.ActionTypes,
		FunctionTypes:    a.FunctionTypes,
		AgentTypes:       a.AgentTypes,
		IncludeMediaSets: a.IncludeMediaSets,
	}
}

// --- Store layer (strict PG 19 tenant RLS via tenant.ApplyTx) ---

func (s *Store) ListSDKApplications(ctx context.Context, ontology string) ([]SDKApplication, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, oauth_client_id,
       object_types, interfaces, link_types, action_types, function_types,
       agent_types, include_media_sets,
       latest_sdk_version, created_by, updated_by, created_at, updated_at
FROM oms.sdk_application
WHERE org_id = $1 AND ontology = $2
ORDER BY updated_at DESC, api_name ASC`, orgID, ontology)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SDKApplication, 0)
	for rows.Next() {
		var rec SDKApplication
		if err := rows.Scan(
			&rec.ID, &rec.OrgID, &rec.Ontology, &rec.APIName, &rec.DisplayName, &rec.Description, &rec.OAuthClientID,
			&rec.ObjectTypes, &rec.Interfaces, &rec.LinkTypes, &rec.ActionTypes, &rec.FunctionTypes,
			&rec.AgentTypes, &rec.IncludeMediaSets,
			&rec.LatestSDKVersion, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, err
		}
		rec.normalizeSlices()
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *Store) GetSDKApplication(ctx context.Context, ontology, idOrAPIName string) (*SDKApplication, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var rec SDKApplication
	err = tx.QueryRow(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, oauth_client_id,
       object_types, interfaces, link_types, action_types, function_types,
       agent_types, include_media_sets,
       latest_sdk_version, created_by, updated_by, created_at, updated_at
FROM oms.sdk_application
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)
LIMIT 1`, orgID, ontology, idOrAPIName).Scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.APIName, &rec.DisplayName, &rec.Description, &rec.OAuthClientID,
		&rec.ObjectTypes, &rec.Interfaces, &rec.LinkTypes, &rec.ActionTypes, &rec.FunctionTypes,
		&rec.AgentTypes, &rec.IncludeMediaSets,
		&rec.LatestSDKVersion, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "SDK_APP_NOT_FOUND", "SDK application %q not found in ontology %q", idOrAPIName, ontology)
	}
	if err != nil {
		return nil, err
	}
	rec.normalizeSlices()
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) CreateSDKApplication(ctx context.Context, rec SDKApplication) (*SDKApplication, error) {
	orgID := tenant.OrgFrom(ctx)
	if rec.ID == "" {
		rec.ID = newSDKAppID()
	}
	rec.OrgID = orgID
	rec.normalizeSlices()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `
INSERT INTO oms.sdk_application
  (id, org_id, ontology, api_name, display_name, description, oauth_client_id,
   object_types, interfaces, link_types, action_types, function_types,
   agent_types, include_media_sets,
   latest_sdk_version, created_by, updated_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
RETURNING created_at, updated_at`,
		rec.ID, orgID, rec.Ontology, rec.APIName, rec.DisplayName, rec.Description, rec.OAuthClientID,
		rec.ObjectTypes, rec.Interfaces, rec.LinkTypes, rec.ActionTypes, rec.FunctionTypes,
		rec.AgentTypes, rec.IncludeMediaSets,
		rec.LatestSDKVersion, rec.CreatedBy, rec.UpdatedBy,
	).Scan(&rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, apperr.Conflict("SDK_APP_EXISTS", "SDK application %q already exists in ontology %q", rec.APIName, rec.Ontology)
		}
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) UpdateSDKApplication(ctx context.Context, rec SDKApplication) (*SDKApplication, error) {
	orgID := tenant.OrgFrom(ctx)
	rec.OrgID = orgID
	rec.normalizeSlices()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `
UPDATE oms.sdk_application
SET api_name = $4,
    display_name = $5,
    description = $6,
    oauth_client_id = $7,
    object_types = $8,
    interfaces = $9,
    link_types = $10,
    action_types = $11,
    function_types = $12,
    agent_types = $13,
    include_media_sets = $14,
    latest_sdk_version = $15,
    updated_by = $16,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING created_by, created_at, updated_at`,
		orgID, rec.Ontology, rec.ID, rec.APIName, rec.DisplayName, rec.Description, rec.OAuthClientID,
		rec.ObjectTypes, rec.Interfaces, rec.LinkTypes, rec.ActionTypes, rec.FunctionTypes,
		rec.AgentTypes, rec.IncludeMediaSets,
		rec.LatestSDKVersion, rec.UpdatedBy,
	).Scan(&rec.CreatedBy, &rec.CreatedAt, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "SDK_APP_NOT_FOUND", "SDK application %q not found", rec.ID)
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, apperr.Conflict("SDK_APP_EXISTS", "SDK application %q already exists in ontology %q", rec.APIName, rec.Ontology)
		}
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) DeleteSDKApplication(ctx context.Context, ontology, idOrAPIName string) error {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
DELETE FROM oms.sdk_application
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)`, orgID, ontology, idOrAPIName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(http.StatusNotFound, "SDK_APP_NOT_FOUND", "SDK application %q not found in ontology %q", idOrAPIName, ontology)
	}
	return tx.Commit(ctx)
}

func (s *Store) ListSDKReleases(ctx context.Context, appID string) ([]SDKApplicationRelease, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
SELECT id, org_id, app_id, ontology, sdk_version, ontology_version, languages,
       scope_snapshot, checksum_sha256, notes, created_by, created_at
FROM oms.sdk_application_release
WHERE org_id = $1 AND app_id = $2
ORDER BY created_at DESC`, orgID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SDKApplicationRelease, 0)
	for rows.Next() {
		var rel SDKApplicationRelease
		var rawSnap []byte
		if err := rows.Scan(
			&rel.ID, &rel.OrgID, &rel.AppID, &rel.Ontology, &rel.SDKVersion, &rel.OntologyVersion,
			&rel.Languages, &rawSnap, &rel.ChecksumSHA256, &rel.Notes, &rel.CreatedBy, &rel.CreatedAt,
		); err != nil {
			return nil, err
		}
		if len(rawSnap) > 0 {
			_ = json.Unmarshal(rawSnap, &rel.ScopeSnapshot)
		}
		if rel.Languages == nil {
			rel.Languages = []string{}
		}
		out = append(out, rel)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *Store) CreateSDKRelease(ctx context.Context, rel SDKApplicationRelease) (*SDKApplicationRelease, error) {
	orgID := tenant.OrgFrom(ctx)
	if rel.ID == "" {
		rel.ID = newSDKReleaseID()
	}
	rel.OrgID = orgID
	if rel.Languages == nil {
		rel.Languages = []string{}
	}
	rawSnap, err := json.Marshal(rel.ScopeSnapshot)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `
INSERT INTO oms.sdk_application_release
  (id, org_id, app_id, ontology, sdk_version, ontology_version, languages,
   scope_snapshot, checksum_sha256, notes, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
RETURNING created_at`,
		rel.ID, orgID, rel.AppID, rel.Ontology, rel.SDKVersion, rel.OntologyVersion,
		rel.Languages, rawSnap, rel.ChecksumSHA256, rel.Notes, rel.CreatedBy,
	).Scan(&rel.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, apperr.Conflict("SDK_RELEASE_EXISTS", "SDK release %q already exists for application %q", rel.SDKVersion, rel.AppID)
		}
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE oms.sdk_application
SET latest_sdk_version = $3, updated_by = $4, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, rel.AppID, rel.SDKVersion, rel.CreatedBy); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rel, nil
}

func (a *SDKApplication) normalizeSlices() {
	a.ObjectTypes = cleanStringSlice(a.ObjectTypes)
	a.Interfaces = cleanStringSlice(a.Interfaces)
	a.LinkTypes = cleanStringSlice(a.LinkTypes)
	a.ActionTypes = cleanStringSlice(a.ActionTypes)
	a.FunctionTypes = cleanStringSlice(a.FunctionTypes)
	a.AgentTypes = cleanStringSlice(a.AgentTypes)
}

var reBranchSlugInvalid = regexp.MustCompile(`[^0-9A-Za-z-]+`)
var reMultiDash = regexp.MustCompile(`-{2,}`)

func normalizeRequestedSDKBranch(raw string) string {
	b := strings.TrimSpace(raw)
	if b == "" {
		return MainBranch
	}
	return b
}

func resolveRequestedSDKBranch(r *http.Request, bodyBranch string) string {
	if b := strings.TrimSpace(bodyBranch); b != "" {
		return b
	}
	if r != nil {
		if b := strings.TrimSpace(r.URL.Query().Get("branch")); b != "" {
			return b
		}
		if b := strings.TrimSpace(r.Header.Get(tenant.BranchHeader)); b != "" {
			return b
		}
	}
	return MainBranch
}

func sanitizeSemVerBranchSlug(branch string) string {
	slug := reBranchSlugInvalid.ReplaceAllString(strings.ToLower(strings.TrimSpace(branch)), "-")
	slug = reMultiDash.ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		return "draft"
	}
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	return slug
}

func formatBranchPreReleaseSemVer(baseVer, branch string, headVer int64) string {
	core := strings.TrimSpace(baseVer)
	if idx := strings.IndexAny(core, "-+"); idx > 0 {
		core = core[:idx]
	}
	if core == "" {
		core = "0.1.0"
	}
	if headVer <= 0 {
		headVer = 1
	}
	return fmt.Sprintf("%s-branch.%s.v%d", core, sanitizeSemVerBranchSlug(branch), headVer)
}

func (s *Service) resolveSDKTargetOntology(ctx context.Context, ontology, branch string) (*spec.CompiledOntology, string, bool, error) {
	branch = normalizeRequestedSDKBranch(branch)
	if branch == MainBranch {
		compiled, err := s.store.GetActiveCompiled(ctx, ontology)
		if err != nil {
			if errors.Is(err, ErrNoActive) {
				return nil, MainBranch, false, apperr.NotFound("ontology %q has no active version", ontology)
			}
			return nil, MainBranch, false, err
		}
		return compiled, MainBranch, false, nil
	}
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil {
		return nil, branch, true, err
	}
	if b == nil {
		return nil, branch, true, apperr.NotFound("branch %q not found in ontology %q", branch, ontology)
	}
	compiled, err := s.branchCompiled(ctx, ontology, b.Name, b.HeadVersion)
	if err != nil {
		return nil, b.Name, true, apperr.BadRequest("SDK_BRANCH_COMPILE_FAILED", "branch %q failed to compile: %v", b.Name, err)
	}
	return compiled, b.Name, true, nil
}

// --- Service layer ---

func buildSDKAppDetail(app SDKApplication, compiled *spec.CompiledOntology, branch string, isPreRelease bool) SDKApplicationDetail {
	branch = normalizeRequestedSDKBranch(branch)
	detail := SDKApplicationDetail{
		SDKApplication: app,
		Branch:         branch,
		Drift:          []codegen.DriftIssue{},
	}
	if compiled == nil {
		return detail
	}
	detail.OntologyVersion = compiled.Version
	overrideVer := ""
	if isPreRelease {
		overrideVer = formatBranchPreReleaseSemVer(app.LatestSDKVersion, branch, compiled.Version)
		detail.PreReleaseVersion = overrideVer
	}
	specSub := app.toSubsetSpec(overrideVer)
	_, rep, err := codegen.Subset(compiled, &specSub)
	if err == nil {
		detail.Closure = rep
		if rep.Drift != nil {
			detail.Drift = rep.Drift
		}
		detail.DriftCount = len(detail.Drift)
	}
	return detail
}

func validateSDKAppInput(in SDKApplicationInput) error {
	apiName := strings.TrimSpace(in.APIName)
	if !reSDKAppName.MatchString(apiName) {
		return apperr.BadRequest("INVALID_SDK_APP_NAME", "apiName must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
	}
	if len(in.ObjectTypes) == 0 && len(in.Interfaces) == 0 && len(in.LinkTypes) == 0 &&
		len(in.ActionTypes) == 0 && len(in.FunctionTypes) == 0 &&
		len(in.AgentTypes) == 0 && !in.IncludeMediaSets {
		return apperr.BadRequest("EMPTY_SDK_SCOPE", "at least one objectType, interface, linkType, actionType, functionType, agentType, or includeMediaSets must be selected")
	}
	if v := strings.TrimSpace(in.LatestSDKVersion); v != "" {
		if _, err := pkgbundle.ParseSemVer(v); err != nil {
			return apperr.BadRequest("INVALID_SDK_VERSION", "latestSdkVersion %q is not valid SemVer: %v", v, err)
		}
	}
	return nil
}

func (s *Service) ListSDKApplicationsDetail(ctx context.Context, ontology string, branch ...string) ([]SDKApplicationDetail, error) {
	apps, err := s.store.ListSDKApplications(ctx, ontology)
	if err != nil {
		return nil, err
	}
	reqBranch := MainBranch
	if len(branch) > 0 && strings.TrimSpace(branch[0]) != "" {
		reqBranch = strings.TrimSpace(branch[0])
	}
	compiled, resolvedBranch, isPreRelease, err := s.resolveSDKTargetOntology(ctx, ontology, reqBranch)
	if err != nil && reqBranch != MainBranch {
		return nil, err
	}
	out := make([]SDKApplicationDetail, 0, len(apps))
	for _, a := range apps {
		out = append(out, buildSDKAppDetail(a, compiled, resolvedBranch, isPreRelease))
	}
	return out, nil
}

func (s *Service) GetSDKApplicationDetail(ctx context.Context, ontology, idOrAPIName string, branch ...string) (*SDKApplicationDetail, error) {
	app, err := s.store.GetSDKApplication(ctx, ontology, idOrAPIName)
	if err != nil {
		return nil, err
	}
	reqBranch := MainBranch
	if len(branch) > 0 && strings.TrimSpace(branch[0]) != "" {
		reqBranch = strings.TrimSpace(branch[0])
	}
	compiled, resolvedBranch, isPreRelease, err := s.resolveSDKTargetOntology(ctx, ontology, reqBranch)
	if err != nil && reqBranch != MainBranch {
		return nil, err
	}
	d := buildSDKAppDetail(*app, compiled, resolvedBranch, isPreRelease)
	return &d, nil
}

func (s *Service) CreateSDKApplication(ctx context.Context, ontology string, in SDKApplicationInput, actor string) (*SDKApplicationDetail, error) {
	if err := validateSDKAppInput(in); err != nil {
		return nil, err
	}
	compiled, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			return nil, apperr.NotFound("ontology %q has no active version", ontology)
		}
		return nil, err
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		display = strings.TrimSpace(in.APIName)
	}
	ver := strings.TrimSpace(in.LatestSDKVersion)
	if ver == "" {
		ver = "0.1.0"
	}
	rec, err := s.store.CreateSDKApplication(ctx, SDKApplication{
		Ontology:         ontology,
		APIName:          strings.TrimSpace(in.APIName),
		DisplayName:      display,
		Description:      strings.TrimSpace(in.Description),
		OAuthClientID:    strings.TrimSpace(in.OAuthClientID),
		ObjectTypes:      in.ObjectTypes,
		Interfaces:       in.Interfaces,
		LinkTypes:        in.LinkTypes,
		ActionTypes:      in.ActionTypes,
		FunctionTypes:    in.FunctionTypes,
		AgentTypes:       in.AgentTypes,
		IncludeMediaSets: in.IncludeMediaSets,
		LatestSDKVersion: ver,
		CreatedBy:        actor,
		UpdatedBy:        actor,
	})
	if err != nil {
		return nil, err
	}
	d := buildSDKAppDetail(*rec, compiled, MainBranch, false)
	return &d, nil
}

func (s *Service) UpdateSDKApplication(ctx context.Context, ontology, idOrAPIName string, in SDKApplicationInput, actor string) (*SDKApplicationDetail, error) {
	existing, err := s.store.GetSDKApplication(ctx, ontology, idOrAPIName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.APIName) == "" {
		in.APIName = existing.APIName
	}
	if err := validateSDKAppInput(in); err != nil {
		return nil, err
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		display = existing.DisplayName
	}
	ver := strings.TrimSpace(in.LatestSDKVersion)
	if ver == "" {
		ver = existing.LatestSDKVersion
	}
	updated, err := s.store.UpdateSDKApplication(ctx, SDKApplication{
		ID:               existing.ID,
		Ontology:         ontology,
		APIName:          strings.TrimSpace(in.APIName),
		DisplayName:      display,
		Description:      strings.TrimSpace(in.Description),
		OAuthClientID:    strings.TrimSpace(in.OAuthClientID),
		ObjectTypes:      in.ObjectTypes,
		Interfaces:       in.Interfaces,
		LinkTypes:        in.LinkTypes,
		ActionTypes:      in.ActionTypes,
		FunctionTypes:    in.FunctionTypes,
		AgentTypes:       in.AgentTypes,
		IncludeMediaSets: in.IncludeMediaSets,
		LatestSDKVersion: ver,
		UpdatedBy:        actor,
	})
	if err != nil {
		return nil, err
	}
	compiled, _ := s.store.GetActiveCompiled(ctx, ontology)
	d := buildSDKAppDetail(*updated, compiled, MainBranch, false)
	return &d, nil
}

func (s *Service) GenerateAppSDK(ctx context.Context, ontology, idOrAPIName string, in GenerateSDKInput) (*GeneratedSDKArtifact, error) {
	app, err := s.store.GetSDKApplication(ctx, ontology, idOrAPIName)
	if err != nil {
		return nil, err
	}
	reqBranch := normalizeRequestedSDKBranch(in.Branch)
	if reqBranch == MainBranch {
		if ctxBranch := tenant.BranchFrom(ctx); ctxBranch != "" && ctxBranch != MainBranch {
			reqBranch = ctxBranch
		}
	}
	compiled, resolvedBranch, isPreRelease, err := s.resolveSDKTargetOntology(ctx, ontology, reqBranch)
	if err != nil {
		return nil, err
	}
	lang := strings.ToLower(strings.TrimSpace(in.Lang))
	if lang == "" {
		lang = "ts"
	}
	effectiveVer := strings.TrimSpace(in.SDKVersion)
	if isPreRelease && !strings.Contains(effectiveVer, "-branch.") {
		baseVer := effectiveVer
		if baseVer == "" {
			baseVer = app.LatestSDKVersion
		}
		effectiveVer = formatBranchPreReleaseSemVer(baseVer, resolvedBranch, compiled.Version)
	}
	subSpec := app.toSubsetSpec(effectiveVer)
	_, report, err := codegen.Subset(compiled, &subSpec)
	if err != nil {
		return nil, apperr.BadRequest("SDK_SUBSET_FAILED", "%v", err)
	}
	opts := codegen.Options{
		Subset:      &subSpec,
		JavaPackage: strings.TrimSpace(in.JavaPackage),
		JavaClass:   strings.TrimSpace(in.JavaClass),
		GoPackage:   strings.TrimSpace(in.GoPackage),
	}

	safeApp := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(app.APIName)
	var (
		data        []byte
		contentType string
		filename    string
		isBinary    bool
	)
	switch lang {
	case "ts", "typescript":
		lang = "ts"
		data, err = codegen.TypeScript(compiled, opts)
		contentType = "text/typescript; charset=utf-8"
		filename = fmt.Sprintf("%s-%s-sdk.ts", safeApp, subSpec.SDKVersion)
	case "react", "react-hooks":
		lang = "react"
		data, err = codegen.React(compiled, opts)
		contentType = "text/typescript; charset=utf-8"
		filename = fmt.Sprintf("%s-%s-react.ts", safeApp, subSpec.SDKVersion)
	case "react-package", "react-pkg":
		lang = "react-package"
		data, err = codegen.ReactPackage(compiled, opts)
		contentType = "application/gzip"
		filename = fmt.Sprintf("%s-%s-react-sdk.tar.gz", safeApp, subSpec.SDKVersion)
		isBinary = true
	case "python", "py":
		lang = "python"
		data, err = codegen.Python(compiled, opts)
		contentType = "text/x-python; charset=utf-8"
		filename = fmt.Sprintf("%s_%s_sdk.py", strings.ReplaceAll(safeApp, "-", "_"), subSpec.SDKVersion)
	case "java":
		lang = "java"
		data, err = codegen.Java(compiled, opts)
		contentType = "text/x-java-source; charset=utf-8"
		cls := opts.JavaClass
		if cls == "" {
			cls = "OntologySDK"
		}
		filename = cls + ".java"
	case "go", "golang":
		lang = "go"
		data, err = codegen.Go(compiled, opts)
		contentType = "text/x-go; charset=utf-8"
		filename = fmt.Sprintf("%s_sdk.go", strings.ReplaceAll(safeApp, "-", "_"))
	default:
		return nil, apperr.BadRequest("UNSUPPORTED_SDK_LANG", "unsupported lang %q (supported: ts, react, react-package, python, java, go)", in.Lang)
	}
	if err != nil {
		return nil, apperr.BadRequest("SDK_GENERATE_FAILED", "%v", err)
	}
	sum := sha256.Sum256(data)
	drift := report.Drift
	if drift == nil {
		drift = []codegen.DriftIssue{}
	}
	return &GeneratedSDKArtifact{
		Lang:            lang,
		Branch:          resolvedBranch,
		IsPreRelease:    isPreRelease,
		Filename:        filename,
		ContentType:     contentType,
		ChecksumSHA256:  hex.EncodeToString(sum[:]),
		OntologyVersion: compiled.Version,
		SDKVersion:      subSpec.SDKVersion,
		Closure:         report,
		Drift:           drift,
		IsBinary:        isBinary,
		Bytes:           data,
	}, nil
}

func (s *Service) PublishSDKRelease(ctx context.Context, ontology, idOrAPIName string, in CreateSDKReleaseInput, actor string) (*SDKApplicationRelease, error) {
	reqBranch := normalizeRequestedSDKBranch(in.Branch)
	if reqBranch == MainBranch {
		if ctxBranch := tenant.BranchFrom(ctx); ctxBranch != "" && ctxBranch != MainBranch {
			reqBranch = ctxBranch
		}
	}
	if reqBranch != MainBranch {
		return nil, apperr.Conflict("SDK_RELEASE_REQUIRES_MAIN",
			"official immutable SDK releases can only be published from main (got branch %q); merge the change proposal first", reqBranch)
	}
	ver := strings.TrimSpace(in.SDKVersion)
	if _, err := pkgbundle.ParseSemVer(ver); err != nil {
		return nil, apperr.BadRequest("INVALID_SDK_VERSION", "sdkVersion %q is not valid SemVer: %v", ver, err)
	}
	app, err := s.store.GetSDKApplication(ctx, ontology, idOrAPIName)
	if err != nil {
		return nil, err
	}
	compiled, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			return nil, apperr.NotFound("ontology %q has no active version", ontology)
		}
		return nil, err
	}
	subSpec := app.toSubsetSpec(ver)
	_, report, err := codegen.Subset(compiled, &subSpec)
	if err != nil {
		return nil, apperr.BadRequest("SDK_SUBSET_FAILED", "%v", err)
	}
	if len(report.Drift) > 0 {
		return nil, apperr.Conflict("SDK_SCOPE_DRIFT", "application %q references %d asset(s) missing from active ontology v%d; resolve drift before releasing",
			app.APIName, len(report.Drift), compiled.Version).WithDetails(map[string]any{"drift": report.Drift})
	}
	langs := cleanStringSlice(in.Languages)
	if len(langs) == 0 {
		langs = []string{"ts", "react", "react-package", "python", "java", "go"}
	}
	canonicalTS, err := codegen.TypeScript(compiled, codegen.Options{Subset: &subSpec})
	if err != nil {
		return nil, apperr.BadRequest("SDK_GENERATE_FAILED", "%v", err)
	}
	sum := sha256.Sum256(canonicalTS)
	return s.store.CreateSDKRelease(ctx, SDKApplicationRelease{
		AppID:           app.ID,
		Ontology:        ontology,
		SDKVersion:      ver,
		OntologyVersion: compiled.Version,
		Languages:       langs,
		ScopeSnapshot:   report,
		ChecksumSHA256:  hex.EncodeToString(sum[:]),
		Notes:           strings.TrimSpace(in.Notes),
		CreatedBy:       actor,
	})
}

// --- HTTP Handlers ---

func (h *Handler) listSDKApps(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	branch := resolveRequestedSDKBranch(r, "")
	items, err := h.svc.ListSDKApplicationsDetail(r.Context(), ont, branch)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"applications": items, "branch": branch})
}

func (h *Handler) createSDKApp(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	var in SDKApplicationInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	detail, err := h.svc.CreateSDKApplication(r.Context(), ont, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, detail)
}

func (h *Handler) getSDKApp(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	appID := chi.URLParam(r, "appId")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	branch := resolveRequestedSDKBranch(r, "")
	detail, err := h.svc.GetSDKApplicationDetail(r.Context(), ont, appID, branch)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) updateSDKApp(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	appID := chi.URLParam(r, "appId")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	var in SDKApplicationInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	detail, err := h.svc.UpdateSDKApplication(r.Context(), ont, appID, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) deleteSDKApp(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	appID := chi.URLParam(r, "appId")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	if err := h.store.DeleteSDKApplication(r.Context(), ont, appID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) generateSDKApp(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	appID := chi.URLParam(r, "appId")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	var in GenerateSDKInput
	if r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	if q := r.URL.Query().Get("lang"); q != "" && in.Lang == "" {
		in.Lang = q
	}
	in.Branch = resolveRequestedSDKBranch(r, in.Branch)
	art, err := h.svc.GenerateAppSDK(r.Context(), ont, appID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.EqualFold(r.URL.Query().Get("format"), "json") {
		resp := map[string]any{
			"lang":            art.Lang,
			"branch":          art.Branch,
			"isPreRelease":    art.IsPreRelease,
			"filename":        art.Filename,
			"contentType":     art.ContentType,
			"checksumSha256":  art.ChecksumSHA256,
			"ontologyVersion": art.OntologyVersion,
			"sdkVersion":      art.SDKVersion,
			"closure":         art.Closure,
			"drift":           art.Drift,
			"isBinary":        art.IsBinary,
		}
		if art.IsBinary {
			resp["archiveBase64"] = base64.StdEncoding.EncodeToString(art.Bytes)
		} else {
			resp["code"] = string(art.Bytes)
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}
	w.Header().Set("Content-Type", art.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", art.Filename))
	w.Header().Set("X-SDK-Checksum", art.ChecksumSHA256)
	w.Header().Set("X-SDK-Version", art.SDKVersion)
	w.Header().Set("X-Onto-Branch", art.Branch)
	w.Header().Set("X-Ontology-Version", strconv.FormatInt(art.OntologyVersion, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(art.Bytes)
}

func (h *Handler) listSDKAppReleases(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	appID := chi.URLParam(r, "appId")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	app, err := h.store.GetSDKApplication(r.Context(), ont, appID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	releases, err := h.store.ListSDKReleases(r.Context(), app.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"releases": releases})
}

func (h *Handler) publishSDKAppRelease(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	appID := chi.URLParam(r, "appId")
	if !principalFrom(r).MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	var in CreateSDKReleaseInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in.Branch = resolveRequestedSDKBranch(r, in.Branch)
	rel, err := h.svc.PublishSDKRelease(r.Context(), ont, appID, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rel)
}
