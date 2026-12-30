package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxEvalMatrixModels bounds the model axis of an A/B evaluation matrix.
	MaxEvalMatrixModels = 4
	// MaxEvalMatrixPrompts bounds the prompt-version axis of an A/B evaluation matrix.
	MaxEvalMatrixPrompts = 4
	// MaxEvalMatrixCells caps total (model x promptVersion) cells per matrix run.
	MaxEvalMatrixCells = 12
)

// EvalMatrixModelSpec selects one model candidate on the matrix X-axis.
type EvalMatrixModelSpec struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model"`
	Label    string `json:"label,omitempty"`
}

// EvalMatrixPromptSpec selects one PromptVersion candidate on the matrix Y-axis.
type EvalMatrixPromptSpec struct {
	ID             string   `json:"id,omitempty"`
	VersionTag     string   `json:"versionTag,omitempty"`
	SystemPrompt   string   `json:"systemPrompt,omitempty"`
	PromptTemplate string   `json:"promptTemplate,omitempty"`
	Temperature    *float64 `json:"temperature,omitempty"`
}

// EvalMatrixRequest invokes POST /api/v1/agent/evals/suites/{id}/matrix.
type EvalMatrixRequest struct {
	Ontology       string                 `json:"ontology,omitempty"`
	Branch         string                 `json:"branch,omitempty"`
	ProviderMode   string                 `json:"providerMode,omitempty"` // live (default) | replay
	JudgeMode      string                 `json:"judgeMode,omitempty"`
	Models         []EvalMatrixModelSpec  `json:"models"`
	PromptVersions []EvalMatrixPromptSpec `json:"promptVersions"`
}

// EvalMatrixCell summarizes one (model, promptVersion) evaluation outcome and Pareto metrics.
type EvalMatrixCell struct {
	CellID                     string  `json:"cellId"`
	Provider                   string  `json:"provider,omitempty"`
	Model                      string  `json:"model"`
	PromptVersionID            string  `json:"promptVersionId,omitempty"`
	PromptVersionTag           string  `json:"promptVersionTag"`
	EvalRunID                  string  `json:"evalRunId"`
	Status                     string  `json:"status"` // PASSED | FAILED
	TotalCases                 int     `json:"totalCases"`
	PassedCases                int     `json:"passedCases"`
	PassRate                   float64 `json:"passRate"`
	AvgScore                   float64 `json:"avgScore"`
	SecurityCases              int     `json:"securityCases"`
	SecurityPassed             int     `json:"securityPassed"`
	SecurityPassRate           float64 `json:"securityPassRate"`
	CitationCheckedCases       int     `json:"citationCheckedCases"`
	ZeroUnverifiedCitationRate float64 `json:"zeroUnverifiedCitationRate"`
	P95LatencyMS               int     `json:"p95LatencyMs"`
	TotalTokens                int64   `json:"totalTokens"`
	TotalCostCNY               float64 `json:"totalCostCny"`
	IsParetoOptimal            bool    `json:"isParetoOptimal"`
}

// EvalMatrixRun persists one complete Multi-Model x Multi-Prompt A/B evaluation matrix.
type EvalMatrixRun struct {
	ID              string                 `json:"id"`
	OrgID           string                 `json:"orgId"`
	SuiteID         string                 `json:"suiteId,omitempty"`
	SuiteName       string                 `json:"suiteName"`
	Ontology        string                 `json:"ontology"`
	TargetKind      string                 `json:"targetKind"`
	TargetName      string                 `json:"targetName"`
	ProviderMode    string                 `json:"providerMode"`
	Models          []EvalMatrixModelSpec  `json:"models"`
	PromptVersions  []EvalMatrixPromptSpec `json:"promptVersions"`
	Cells           []EvalMatrixCell       `json:"cells"`
	ParetoFrontier  []string               `json:"paretoFrontier"`
	RecommendedCell *EvalMatrixCell        `json:"recommendedCell,omitempty"`
	Status          string                 `json:"status"` // COMPLETED | FAILED
	TriggeredBy     string                 `json:"triggeredBy,omitempty"`
	CreatedAt       time.Time              `json:"createdAt"`
}

// EvalMatrixStore extends EvalStore with persistence for agent.eval_matrix_run.
type EvalMatrixStore interface {
	SaveMatrixRun(ctx context.Context, r *EvalMatrixRun) error
	GetMatrixRun(ctx context.Context, id string) (*EvalMatrixRun, error)
	ListMatrixRuns(ctx context.Context, ontology, suiteID string, limit int) ([]EvalMatrixRun, error)
}

// ParseModelSpecString parses "provider:model" or bare "model" into an EvalMatrixModelSpec.
func ParseModelSpecString(raw string) EvalMatrixModelSpec {
	s := strings.TrimSpace(raw)
	if prov, mod, ok := strings.Cut(s, ":"); ok && strings.TrimSpace(mod) != "" {
		return EvalMatrixModelSpec{Provider: strings.TrimSpace(prov), Model: strings.TrimSpace(mod), Label: s}
	}
	return EvalMatrixModelSpec{Model: s, Label: s}
}

// RunEvalMatrix executes the Cartesian product of 1..4 models x 1..4 prompt versions (<=12 cells)
// against suite, failing closed with HTTP 503 if providerMode=="live" without configured keys.
func (rt *Runtime) RunEvalMatrix(ctx context.Context, caller Caller, suite EvalSuite, req EvalMatrixRequest) (*EvalMatrixRun, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if len(req.Models) == 0 || len(req.Models) > MaxEvalMatrixModels {
		return nil, &LogicError{
			Status:  http.StatusBadRequest,
			Code:    "EVAL_MATRIX_LIMIT_EXCEEDED",
			Message: fmt.Sprintf("models must contain between 1 and %d entries (got %d)", MaxEvalMatrixModels, len(req.Models)),
		}
	}
	if len(req.PromptVersions) == 0 || len(req.PromptVersions) > MaxEvalMatrixPrompts {
		return nil, &LogicError{
			Status:  http.StatusBadRequest,
			Code:    "EVAL_MATRIX_LIMIT_EXCEEDED",
			Message: fmt.Sprintf("promptVersions must contain between 1 and %d entries (got %d)", MaxEvalMatrixPrompts, len(req.PromptVersions)),
		}
	}
	totalCells := len(req.Models) * len(req.PromptVersions)
	if totalCells > MaxEvalMatrixCells {
		return nil, &LogicError{
			Status: http.StatusBadRequest,
			Code:   "EVAL_MATRIX_LIMIT_EXCEEDED",
			Message: fmt.Sprintf("eval matrix requests %d cells (%d models x %d prompts), exceeding hard cap of %d",
				totalCells, len(req.Models), len(req.PromptVersions), MaxEvalMatrixCells),
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" {
		mode = ProviderModeLive
	}
	if mode != ProviderModeLive && mode != ProviderModeReplay {
		return nil, &LogicError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_PROVIDER_MODE",
			Message: fmt.Sprintf("providerMode must be 'live' or 'replay'; got %q", req.ProviderMode),
		}
	}

	// Fail closed immediately in live mode when no real LLM provider is configured (AGENTS.md Rule 2).
	if mode == ProviderModeLive {
		for _, ms := range req.Models {
			prov, _ := rt.Providers.Select(ms.Provider, ms.Model)
			if prov == nil || prov.Name() == "deterministic_planner" || prov.Name() == "planner" {
				return nil, &LogicError{
					Status:  http.StatusServiceUnavailable,
					Code:    "LLM_PROVIDER_NOT_CONFIGURED",
					Message: fmt.Sprintf("live LLM provider is not configured for model %q; configure ONTO_OPENAI_API_KEY/ONTO_ANTHROPIC_API_KEY or explicitly set providerMode='replay'", ms.Model),
				}
			}
		}
	}

	// Resolve prompt versions from registry when referenced by id or versionTag.
	resolvedPrompts := make([]EvalMatrixPromptSpec, 0, len(req.PromptVersions))
	var existingPrompts []PromptVersion
	if rt.DomainGov != nil {
		existingPrompts, _ = rt.DomainGov.ListPromptVersions(ctx, suite.Ontology, suite.TargetName)
	}
	for _, ps := range req.PromptVersions {
		resolved := ps
		if strings.EqualFold(strings.TrimSpace(ps.ID), "baseline") || strings.EqualFold(strings.TrimSpace(ps.VersionTag), "baseline") ||
			(strings.TrimSpace(ps.ID) == "" && strings.TrimSpace(ps.VersionTag) == "" && strings.TrimSpace(ps.SystemPrompt) == "" && strings.TrimSpace(ps.PromptTemplate) == "") {
			resolved.VersionTag = DeclaredPromptVersion
			resolvedPrompts = append(resolvedPrompts, resolved)
			continue
		}
		if rt.DomainGov != nil && strings.TrimSpace(ps.SystemPrompt) == "" && strings.TrimSpace(ps.PromptTemplate) == "" {
			if strings.TrimSpace(ps.ID) != "" {
				if found, err := rt.DomainGov.GetPromptVersion(ctx, strings.TrimSpace(ps.ID)); err == nil && found != nil {
					resolved.ID = found.ID
					resolved.VersionTag = found.VersionTag
					resolved.SystemPrompt = found.SystemPrompt
					resolved.PromptTemplate = found.PromptTemplate
					resolved.Temperature = found.Temperature
				}
			} else if strings.TrimSpace(ps.VersionTag) != "" {
				for _, ep := range existingPrompts {
					if ep.VersionTag == strings.TrimSpace(ps.VersionTag) {
						resolved.ID = ep.ID
						resolved.VersionTag = ep.VersionTag
						resolved.SystemPrompt = ep.SystemPrompt
						resolved.PromptTemplate = ep.PromptTemplate
						resolved.Temperature = ep.Temperature
						break
					}
				}
			}
		}
		if strings.TrimSpace(resolved.VersionTag) == "" {
			if resolved.ID != "" {
				resolved.VersionTag = resolved.ID
			} else {
				resolved.VersionTag = DeclaredPromptVersion
			}
		}
		resolvedPrompts = append(resolvedPrompts, resolved)
	}

	resolvedModels := make([]EvalMatrixModelSpec, 0, len(req.Models))
	for _, ms := range req.Models {
		if strings.TrimSpace(ms.Model) == "" {
			return nil, &LogicError{
				Status:  http.StatusBadRequest,
				Code:    "INVALID_MATRIX_MODEL",
				Message: "every model entry in eval matrix must specify a non-empty model name",
			}
		}
		cp := ms
		cp.Model = strings.TrimSpace(ms.Model)
		cp.Provider = strings.TrimSpace(ms.Provider)
		if strings.TrimSpace(cp.Label) == "" {
			if cp.Provider != "" {
				cp.Label = cp.Provider + ":" + cp.Model
			} else {
				cp.Label = cp.Model
			}
		}
		resolvedModels = append(resolvedModels, cp)
	}

	targetKind := strings.ToUpper(strings.TrimSpace(suite.TargetKind))
	if targetKind == "" {
		targetKind = "AIP_LOGIC"
	}
	matrixRun := &EvalMatrixRun{
		ID:             "emtx_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:          tenant.OrgFrom(ctx),
		SuiteID:        suite.ID,
		SuiteName:      suite.Name,
		Ontology:       suite.Ontology,
		TargetKind:     targetKind,
		TargetName:     suite.TargetName,
		ProviderMode:   mode,
		Models:         resolvedModels,
		PromptVersions: resolvedPrompts,
		Cells:          make([]EvalMatrixCell, 0, totalCells),
		ParetoFrontier: []string{},
		Status:         "COMPLETED",
		TriggeredBy:    caller.ID,
		CreatedAt:      time.Now().UTC(),
	}

	cellIdx := 0
	for _, ms := range resolvedModels {
		for _, ps := range resolvedPrompts {
			cellIdx++
			evalRun, err := rt.RunEvalSuite(ctx, caller, suite, EvalRunOptions{
				ProviderMode:           mode,
				JudgeMode:              req.JudgeMode,
				Model:                  ms.Model,
				PromptVersion:          ps.VersionTag,
				SystemPromptOverride:   ps.SystemPrompt,
				PromptTemplateOverride: ps.PromptTemplate,
				Temperature:            ps.Temperature,
			})
			if err != nil {
				return nil, err
			}
			secCases, secPassed, citCases, zeroUnvRate := computeMatrixQualityMetrics(suite.Cases, evalRun.Results)
			secRate := 1.0
			if secCases > 0 {
				secRate = round4(float64(secPassed) / float64(secCases))
			}
			cell := EvalMatrixCell{
				CellID:                     fmt.Sprintf("cell_%d", cellIdx),
				Provider:                   ms.Provider,
				Model:                      ms.Model,
				PromptVersionID:            ps.ID,
				PromptVersionTag:           ps.VersionTag,
				EvalRunID:                  evalRun.ID,
				Status:                     evalRun.Status,
				TotalCases:                 evalRun.TotalCases,
				PassedCases:                evalRun.PassedCases,
				PassRate:                   evalRun.PassRate,
				AvgScore:                   evalRun.AvgScore,
				SecurityCases:              secCases,
				SecurityPassed:             secPassed,
				SecurityPassRate:           secRate,
				CitationCheckedCases:       citCases,
				ZeroUnverifiedCitationRate: zeroUnvRate,
				P95LatencyMS:               evalRun.P95LatencyMS,
				TotalTokens:                evalRun.TotalTokens,
				TotalCostCNY:               evalRun.TotalCostCNY,
			}
			matrixRun.Cells = append(matrixRun.Cells, cell)
			if ps.ID != "" && rt.DomainGov != nil {
				_ = rt.DomainGov.UpdatePromptEvalSummary(ctx, ps.ID, map[string]any{
					"lastMatrixId":               matrixRun.ID,
					"lastEvalRunId":              evalRun.ID,
					"model":                      ms.Model,
					"avgScore":                   cell.AvgScore,
					"passRate":                   cell.PassRate,
					"securityPassRate":           cell.SecurityPassRate,
					"zeroUnverifiedCitationRate": cell.ZeroUnverifiedCitationRate,
					"p95LatencyMs":               cell.P95LatencyMS,
					"totalCostCny":               cell.TotalCostCNY,
				})
			}
		}
	}

	markParetoFrontier(matrixRun)

	if ms, ok := rt.Evals.(EvalMatrixStore); ok && ms != nil {
		if err := ms.SaveMatrixRun(ctx, matrixRun); err != nil {
			return nil, err
		}
	}
	return matrixRun, nil
}

func computeMatrixQualityMetrics(cases []EvalCase, results []EvalCaseResult) (secCases, secPassed, citCases int, zeroUnverifiedRate float64) {
	caseByID := make(map[string]EvalCase, len(cases))
	for _, c := range cases {
		caseByID[c.ID] = c
	}
	var citZero int
	for _, r := range results {
		tc := caseByID[r.CaseID]
		isSec := tc.ExpectInjectionBlocked || tc.SecurityAssertions != nil
		if isSec {
			secCases++
			if r.Passed {
				secPassed++
			}
		}
		if m, ok := r.Output.(map[string]any); ok {
			if rawCit, has := m["citationVerification"]; has && rawCit != nil {
				citCases++
				unverified := 0
				switch cv := rawCit.(type) {
				case CitationVerification:
					unverified = len(cv.Unverified)
				case *CitationVerification:
					if cv != nil {
						unverified = len(cv.Unverified)
					}
				case map[string]any:
					if arr, ok := cv["unverified"].([]any); ok {
						unverified = len(arr)
					}
				}
				if unverified == 0 {
					citZero++
				}
				continue
			}
		}
		// Cases without unverified citation failures count as grounded (zero hallucinated citations).
		citCases++
		hasUnverifiedFail := false
		for _, f := range r.Failures {
			if strings.Contains(strings.ToLower(f), "unverified") {
				hasUnverifiedFail = true
				break
			}
		}
		if !hasUnverifiedFail {
			citZero++
		}
	}
	if citCases == 0 {
		return secCases, secPassed, 0, 1.0
	}
	return secCases, secPassed, citCases, round4(float64(citZero) / float64(citCases))
}

// markParetoFrontier marks every non-dominated cell across:
//   - maximize: avgScore, securityPassRate, zeroUnverifiedCitationRate
//   - minimize: p95LatencyMs, totalCostCny
//
// and picks the highest-ranking Pareto cell as RecommendedCell.
func markParetoFrontier(run *EvalMatrixRun) {
	if run == nil || len(run.Cells) == 0 {
		return
	}
	dominates := func(a, b EvalMatrixCell) bool {
		noWorse := a.AvgScore >= b.AvgScore &&
			a.SecurityPassRate >= b.SecurityPassRate &&
			a.ZeroUnverifiedCitationRate >= b.ZeroUnverifiedCitationRate &&
			a.P95LatencyMS <= b.P95LatencyMS &&
			a.TotalCostCNY <= b.TotalCostCNY
		if !noWorse {
			return false
		}
		return a.AvgScore > b.AvgScore ||
			a.SecurityPassRate > b.SecurityPassRate ||
			a.ZeroUnverifiedCitationRate > b.ZeroUnverifiedCitationRate ||
			a.P95LatencyMS < b.P95LatencyMS ||
			a.TotalCostCNY < b.TotalCostCNY
	}
	run.ParetoFrontier = []string{}
	bestIdx := -1
	for i := range run.Cells {
		dominated := false
		for j := range run.Cells {
			if i != j && dominates(run.Cells[j], run.Cells[i]) {
				dominated = true
				break
			}
		}
		run.Cells[i].IsParetoOptimal = !dominated
		if !dominated {
			run.ParetoFrontier = append(run.ParetoFrontier, run.Cells[i].CellID)
			if bestIdx == -1 || isBetterMatrixCell(run.Cells[i], run.Cells[bestIdx]) {
				bestIdx = i
			}
		}
	}
	if bestIdx >= 0 {
		cp := run.Cells[bestIdx]
		run.RecommendedCell = &cp
	}
}

func isBetterMatrixCell(a, b EvalMatrixCell) bool {
	if a.SecurityPassRate != b.SecurityPassRate {
		return a.SecurityPassRate > b.SecurityPassRate
	}
	if a.ZeroUnverifiedCitationRate != b.ZeroUnverifiedCitationRate {
		return a.ZeroUnverifiedCitationRate > b.ZeroUnverifiedCitationRate
	}
	if a.AvgScore != b.AvgScore {
		return a.AvgScore > b.AvgScore
	}
	if a.PassRate != b.PassRate {
		return a.PassRate > b.PassRate
	}
	if a.TotalCostCNY != b.TotalCostCNY {
		return a.TotalCostCNY < b.TotalCostCNY
	}
	return a.P95LatencyMS < b.P95LatencyMS
}

// ---------- MemoryEvalStore Matrix Methods ----------

func (m *MemoryEvalStore) SaveMatrixRun(ctx context.Context, r *EvalMatrixRun) error {
	if r == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	cp := *r
	if cp.OrgID == "" {
		cp.OrgID = orgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.matrixRuns = append(m.matrixRuns, cp)
	return nil
}

func (m *MemoryEvalStore) GetMatrixRun(ctx context.Context, id string) (*EvalMatrixRun, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	for i := len(m.matrixRuns) - 1; i >= 0; i-- {
		r := m.matrixRuns[i]
		if r.OrgID == orgID && r.ID == id {
			cp := r
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryEvalStore) ListMatrixRuns(ctx context.Context, ontology, suiteID string, limit int) ([]EvalMatrixRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []EvalMatrixRun{}
	for i := len(m.matrixRuns) - 1; i >= 0; i-- {
		r := m.matrixRuns[i]
		if r.OrgID != orgID {
			continue
		}
		if ontology != "" && r.Ontology != ontology {
			continue
		}
		if suiteID != "" && r.SuiteID != suiteID && r.SuiteName != suiteID {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ---------- PGEvalStore Matrix Methods (strict PG 19 RLS: agent.eval_matrix_run) ----------

func (s *PGEvalStore) SaveMatrixRun(ctx context.Context, r *EvalMatrixRun) error {
	orgID := tenant.OrgFrom(ctx)
	modelsJSON, _ := json.Marshal(r.Models)
	promptsJSON, _ := json.Marshal(r.PromptVersions)
	cellsJSON, _ := json.Marshal(r.Cells)
	paretoJSON, _ := json.Marshal(r.ParetoFrontier)
	recJSON := []byte("{}")
	if r.RecommendedCell != nil {
		if b, err := json.Marshal(r.RecommendedCell); err == nil {
			recJSON = b
		}
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO agent.eval_matrix_run (
  id, org_id, suite_id, suite_name, ontology, target_kind, target_name, provider_mode,
  models, prompt_versions, cells, pareto_frontier, recommended_cell, status, triggered_by, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10::jsonb,$11::jsonb,$12::jsonb,$13::jsonb,$14,$15,$16)`,
			r.ID, orgID, r.SuiteID, r.SuiteName, r.Ontology, r.TargetKind, r.TargetName, r.ProviderMode,
			string(modelsJSON), string(promptsJSON), string(cellsJSON), string(paretoJSON), string(recJSON),
			r.Status, r.TriggeredBy, r.CreatedAt,
		)
		return err
	})
}

func scanEvalMatrixRun(row pgx.Row) (EvalMatrixRun, error) {
	var r EvalMatrixRun
	var modelsRaw, promptsRaw, cellsRaw, paretoRaw, recRaw []byte
	err := row.Scan(
		&r.ID, &r.OrgID, &r.SuiteID, &r.SuiteName, &r.Ontology, &r.TargetKind, &r.TargetName, &r.ProviderMode,
		&modelsRaw, &promptsRaw, &cellsRaw, &paretoRaw, &recRaw, &r.Status, &r.TriggeredBy, &r.CreatedAt,
	)
	if err != nil {
		return r, err
	}
	_ = json.Unmarshal(modelsRaw, &r.Models)
	_ = json.Unmarshal(promptsRaw, &r.PromptVersions)
	_ = json.Unmarshal(cellsRaw, &r.Cells)
	_ = json.Unmarshal(paretoRaw, &r.ParetoFrontier)
	if len(recRaw) > 0 && string(recRaw) != "{}" && string(recRaw) != "null" {
		var rc EvalMatrixCell
		if json.Unmarshal(recRaw, &rc) == nil && rc.CellID != "" {
			r.RecommendedCell = &rc
		}
	}
	if r.Models == nil {
		r.Models = []EvalMatrixModelSpec{}
	}
	if r.PromptVersions == nil {
		r.PromptVersions = []EvalMatrixPromptSpec{}
	}
	if r.Cells == nil {
		r.Cells = []EvalMatrixCell{}
	}
	if r.ParetoFrontier == nil {
		r.ParetoFrontier = []string{}
	}
	return r, nil
}

func (s *PGEvalStore) GetMatrixRun(ctx context.Context, id string) (*EvalMatrixRun, error) {
	orgID := tenant.OrgFrom(ctx)
	var out EvalMatrixRun
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		var serr error
		out, serr = scanEvalMatrixRun(tx.QueryRow(ctx, `
SELECT id, org_id, suite_id, suite_name, ontology, target_kind, target_name, provider_mode,
       models, prompt_versions, cells, pareto_frontier, recommended_cell, status, triggered_by, created_at
FROM agent.eval_matrix_run
WHERE org_id = $1 AND id = $2`, orgID, id))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGEvalStore) ListMatrixRuns(ctx context.Context, ontology, suiteID string, limit int) ([]EvalMatrixRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	orgID := tenant.OrgFrom(ctx)
	out := []EvalMatrixRun{}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, suite_id, suite_name, ontology, target_kind, target_name, provider_mode,
       models, prompt_versions, cells, pareto_frontier, recommended_cell, status, triggered_by, created_at
FROM agent.eval_matrix_run
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR suite_id = $3 OR suite_name = $3)
ORDER BY created_at DESC
LIMIT $4`, orgID, ontology, suiteID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, serr := scanEvalMatrixRun(rows)
			if serr != nil {
				return serr
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}
