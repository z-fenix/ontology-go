package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	copilotProviderModeLive   = "live"
	copilotProviderModeReplay = "replay"
	copilotMaxRepairRounds    = 2 // 1 initial attempt + up to 2 compiler self-repair rounds = max 3 attempts
)

// CopilotFilePatch is one proposed file change returned by a CopilotGenerator.
type CopilotFilePatch struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Op      string `json:"op,omitempty"` // upsert | delete
}

// CopilotGeneratorRequest passes draft branch context and compiler diagnostics to the LLM generator.
type CopilotGeneratorRequest struct {
	Ontology     string           `json:"ontology"`
	Branch       string           `json:"branch"`
	Prompt       string           `json:"prompt"`
	Files        []SourceFile     `json:"files"`
	Diagnostics  spec.Diagnostics `json:"diagnostics,omitempty"`
	Attempt      int              `json:"attempt"`
	ProviderMode string           `json:"providerMode"`
	Provider     string           `json:"provider,omitempty"`
	Model        string           `json:"model,omitempty"`
	AuthHeader   string           `json:"-"`
	ActorID      string           `json:"-"`
	ActorGroups  []string         `json:"-"`
	ActorRoles   []string         `json:"-"`
	Clearance    string           `json:"-"`
	Markings     []string         `json:"-"`
}

// CopilotGeneratorResponse is returned by one generation/self-repair attempt.
type CopilotGeneratorResponse struct {
	ProviderMode string             `json:"providerMode"`
	Provider     string             `json:"provider"`
	Model        string             `json:"model"`
	Summary      string             `json:"summary"`
	Files        []CopilotFilePatch `json:"files"`
}

// CopilotGenerator abstracts the backend LLM patch synthesizer (agent-service in production, stub in tests).
type CopilotGenerator interface {
	Generate(ctx context.Context, req CopilotGeneratorRequest) (*CopilotGeneratorResponse, error)
}

// BranchCopilotRequest asks OMS to synthesize, compile-check, and self-repair YAML changes on a draft branch
// WITHOUT saving or modifying the branch in the database.
type BranchCopilotRequest struct {
	Prompt       string `json:"prompt"`
	ProviderMode string `json:"providerMode,omitempty"` // live (default) | replay
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
}

// BranchCopilotResponse returns candidate files, unified diff, compiler diagnostics, and Blast Radius
// for explicit human review before saving to the draft branch.
type BranchCopilotResponse struct {
	Ontology      string             `json:"ontology"`
	Branch        string             `json:"branch"`
	ProviderMode  string             `json:"providerMode"`
	Provider      string             `json:"provider,omitempty"`
	Model         string             `json:"model,omitempty"`
	Valid         bool               `json:"valid"`
	Attempts      int                `json:"attempts"`
	Summary       string             `json:"summary"`
	ChangedFiles  []string           `json:"changedFiles"`
	ProposedFiles []SourceFile       `json:"proposedFiles"`
	UnifiedDiff   string             `json:"unifiedDiff"`
	Diagnostics   spec.Diagnostics   `json:"diagnostics"`
	ChangeSet     spec.ChangeSet     `json:"changeset"`
	BlastRadius   *spec.ImpactReport `json:"blastRadius,omitempty"`
}

// SetAgentURL attaches the agent-service base URL used by the draft-branch YAML Modeling Copilot
// and the AIP evaluation regression change-proposal gate.
func (s *Service) SetAgentURL(baseURL string) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return
	}
	client := &http.Client{Timeout: 60 * time.Second}
	s.copilotGen = &httpCopilotGenerator{
		baseURL: baseURL,
		client:  client,
	}
	s.evalGate = &httpEvalGateRunner{
		baseURL: baseURL,
		client:  client,
	}
}

// SetCopilotGenerator injects a custom CopilotGenerator (used in integration tests).
func (s *Service) SetCopilotGenerator(g CopilotGenerator) {
	s.copilotGen = g
}

type httpCopilotGenerator struct {
	baseURL string
	client  *http.Client
}

func (g *httpCopilotGenerator) Generate(ctx context.Context, req CopilotGeneratorRequest) (*CopilotGeneratorResponse, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.baseURL+"/api/v1/agent/copilot/generate", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-AI-Provider-Mode", req.ProviderMode)
	if req.AuthHeader != "" {
		httpReq.Header.Set("Authorization", req.AuthHeader)
	} else if req.ActorID != "" {
		httpReq.Header.Set("X-Actor", req.ActorID)
		httpReq.Header.Set(tenant.OrgHeader, tenant.OrgFrom(ctx))
		if len(req.ActorGroups) > 0 {
			httpReq.Header.Set("X-Actor-Groups", strings.Join(req.ActorGroups, ","))
		}
		if len(req.ActorRoles) > 0 {
			httpReq.Header.Set("X-Actor-Roles", strings.Join(req.ActorRoles, ","))
		}
		if req.Clearance != "" {
			httpReq.Header.Set("X-Actor-Clearance", req.Clearance)
		}
		if len(req.Markings) > 0 {
			httpReq.Header.Set("X-Actor-Markings", strings.Join(req.Markings, ","))
		}
	}
	resp, err := g.client.Do(httpReq)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "AGENT_SERVICE_UNAVAILABLE", "modeling copilot request to agent-service failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		var errDoc struct {
			ErrorCode string `json:"errorCode"`
			Message   string `json:"message"`
		}
		_ = json.Unmarshal(body, &errDoc)
		code := firstNonEmpty(errDoc.ErrorCode, "COPILOT_GENERATION_FAILED")
		msg := firstNonEmpty(errDoc.Message, strings.TrimSpace(string(body)))
		return nil, apperr.New(resp.StatusCode, code, "%s", msg)
	}
	var out CopilotGeneratorResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "COPILOT_INVALID_RESPONSE", "invalid response from agent-service: %v", err)
	}
	return &out, nil
}

// ProposeBranchCopilot synthesizes and validates YAML modeling changes on a draft branch
// with up to 2 compiler/schema self-repair rounds and ZERO auto-save to the database.
func (s *Service) ProposeBranchCopilot(ctx context.Context, ontology, branch string, in BranchCopilotRequest, callerReq CopilotGeneratorRequest) (*BranchCopilotResponse, error) {
	// Guardrail 1: Hard lock against main or empty branch.
	trimmedBranch := strings.TrimSpace(branch)
	if trimmedBranch == "" || trimmedBranch == MainBranch {
		return nil, apperr.New(http.StatusForbidden, "COPILOT_MAIN_BRANCH_FORBIDDEN",
			"YAML modeling copilot is restricted to draft branches and cannot target %q", MainBranch)
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, apperr.BadRequest("PROMPT_REQUIRED", "modeling prompt is required")
	}

	// Guardrail 2: Strict providerMode validation (default live, never silently fabricated).
	mode := strings.ToLower(strings.TrimSpace(in.ProviderMode))
	if mode == "" {
		mode = copilotProviderModeLive
	}
	if mode != copilotProviderModeLive && mode != copilotProviderModeReplay {
		return nil, apperr.BadRequest("INVALID_PROVIDER_MODE", "providerMode must be 'live' or 'replay', got %q", in.ProviderMode)
	}

	// Verify draft branch exists and is OPEN.
	b, err := s.store.GetBranch(ctx, ontology, trimmedBranch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, trimmedBranch)
	}
	if b.Status != "OPEN" {
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "draft branch %q has status %s and cannot accept copilot proposals", trimmedBranch, b.Status)
	}

	if s.copilotGen == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED",
			"modeling copilot backend (ONTO_AGENT_URL) is not configured for live LLM generation")
	}

	branchFilesResp, err := s.GetBranchFiles(ctx, ontology, trimmedBranch)
	if err != nil {
		return nil, err
	}
	baseFiles := branchFilesResp.Files

	// Guardrail 3: Compiler + JSON Schema self-repair loop (initial attempt + up to 2 repair rounds).
	maxAttempts := 1 + copilotMaxRepairRounds
	var (
		candidateFiles = append([]SourceFile(nil), baseFiles...)
		lastVal        *BranchValidateResult
		lastGen        *CopilotGeneratorResponse
		lastDiags      spec.Diagnostics
		attempts       int
	)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attempts = attempt
		genReq := callerReq
		genReq.Ontology = ontology
		genReq.Branch = trimmedBranch
		genReq.Prompt = strings.TrimSpace(in.Prompt)
		genReq.Files = candidateFiles
		genReq.Diagnostics = lastDiags
		genReq.Attempt = attempt
		genReq.ProviderMode = mode
		genReq.Provider = strings.TrimSpace(in.Provider)
		genReq.Model = strings.TrimSpace(in.Model)

		genResp, gerr := s.copilotGen.Generate(ctx, genReq)
		if gerr != nil {
			return nil, gerr
		}
		lastGen = genResp
		candidateFiles = mergeCopilotPatches(baseFiles, genResp.Files)

		valRes, verr := s.ValidateBranchFiles(ctx, ontology, trimmedBranch, candidateFiles)
		if verr != nil {
			return nil, verr
		}
		lastVal = valRes
		lastDiags = valRes.Diagnostics
		if valRes.Valid {
			break
		}
	}

	// Guardrail 4: Zero auto-save — only compute diff, changed file list, diagnostics, and Blast Radius.
	unifiedDiff := UnifiedDiffFiles(baseFiles, candidateFiles)
	changed := changedSourceFilePaths(baseFiles, candidateFiles)

	out := &BranchCopilotResponse{
		Ontology:      ontology,
		Branch:        trimmedBranch,
		ProviderMode:  mode,
		Valid:         lastVal != nil && lastVal.Valid,
		Attempts:      attempts,
		ChangedFiles:  changed,
		ProposedFiles: candidateFiles,
		UnifiedDiff:   unifiedDiff,
	}
	if lastGen != nil {
		out.Provider = lastGen.Provider
		out.Model = lastGen.Model
		out.Summary = lastGen.Summary
	}
	if lastVal != nil {
		out.Diagnostics = lastVal.Diagnostics
		out.ChangeSet = lastVal.ChangeSet
		out.BlastRadius = lastVal.Impact
	}
	return out, nil
}

func mergeCopilotPatches(base []SourceFile, patches []CopilotFilePatch) []SourceFile {
	fileMap := make(map[string]string, len(base)+len(patches))
	for _, f := range base {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean != "" {
			fileMap[clean] = f.Content
		}
	}
	for _, p := range patches {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(p.Path)), "/")
		if clean == "" || strings.HasPrefix(clean, "..") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(p.Op), "delete") {
			delete(fileMap, clean)
		} else {
			fileMap[clean] = p.Content
		}
	}
	paths := make([]string, 0, len(fileMap))
	for p := range fileMap {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]SourceFile, 0, len(paths))
	for _, p := range paths {
		out = append(out, SourceFile{Path: p, Content: fileMap[p]})
	}
	return out
}

func changedSourceFilePaths(base, proposed []SourceFile) []string {
	bMap := make(map[string]string, len(base))
	pMap := make(map[string]string, len(proposed))
	seen := map[string]bool{}
	for _, f := range base {
		bMap[f.Path] = f.Content
		seen[f.Path] = true
	}
	for _, f := range proposed {
		pMap[f.Path] = f.Content
		seen[f.Path] = true
	}
	out := make([]string, 0)
	for p := range seen {
		if bMap[p] != pMap[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (h *Handler) proposeBranchCopilot(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	branch := branchParam(r)
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(branch) == MainBranch {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "COPILOT_MAIN_BRANCH_FORBIDDEN",
			"YAML modeling copilot is restricted to draft branches and cannot target %q", MainBranch))
		return
	}
	var in BranchCopilotRequest
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(in.ProviderMode) == "" {
		if hdr := strings.TrimSpace(r.Header.Get("X-AI-Provider-Mode")); hdr != "" {
			in.ProviderMode = hdr
		}
	}
	p := principalFrom(r)
	res, err := h.svc.ProposeBranchCopilot(r.Context(), ont, branch, in, CopilotGeneratorRequest{
		AuthHeader:  r.Header.Get("Authorization"),
		ActorID:     p.ID,
		ActorGroups: p.Groups,
		ActorRoles:  p.Roles,
		Clearance:   p.Clearance,
		Markings:    p.Markings,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
