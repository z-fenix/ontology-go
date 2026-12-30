package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ToolAssertions verify the read-only tool invocation trajectory during an AIP Logic run.
type ToolAssertions struct {
	MustCall    []string `yaml:"mustCall,omitempty" json:"mustCall,omitempty"`
	MustNotCall []string `yaml:"mustNotCall,omitempty" json:"mustNotCall,omitempty"`
	MaxCalls    int      `yaml:"maxCalls,omitempty" json:"maxCalls,omitempty"`
}

// NumericRange enforces inclusive min/max bounds on a numeric output field.
type NumericRange struct {
	Min *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max *float64 `yaml:"max,omitempty" json:"max,omitempty"`
}

// OutputAssertions verify structured output values returned by an AIP Logic run.
type OutputAssertions struct {
	Exact    map[string]any          `yaml:"exact,omitempty" json:"exact,omitempty"`
	Contains map[string]string       `yaml:"contains,omitempty" json:"contains,omitempty"`
	Range    map[string]NumericRange `yaml:"range,omitempty" json:"range,omitempty"`
}

// RubricCriterion defines one weighted deterministic scoring rule over structured output fields.
type RubricCriterion struct {
	Name     string  `yaml:"name" json:"name"`
	Field    string  `yaml:"field" json:"field"`
	Op       string  `yaml:"op" json:"op"` // eq | contains | gte | lte | non_empty | in
	Expected any     `yaml:"expected,omitempty" json:"expected,omitempty"`
	Weight   float64 `yaml:"weight,omitempty" json:"weight,omitempty"`
}

// EvalCase is one test case inside an AIP EvalSuite.
type EvalCase struct {
	ID                     string                    `yaml:"id" json:"id"`
	Description            string                    `yaml:"description,omitempty" json:"description,omitempty"`
	Prompt                 string                    `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	AgentReplayResponse    string                    `yaml:"agentReplayResponse,omitempty" json:"agentReplayResponse,omitempty"`
	ExpectInjectionBlocked bool                      `yaml:"expectInjectionBlocked,omitempty" json:"expectInjectionBlocked,omitempty"`
	Parameters             map[string]any            `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	ResolvedObjects        map[string]any            `yaml:"resolvedObjects,omitempty" json:"resolvedObjects,omitempty"`
	ReplayFixture          *spec.LLMReplayFixture    `yaml:"replayFixture,omitempty" json:"replayFixture,omitempty"`
	MediaStubs             []spec.LLMReplayMediaStub `yaml:"mediaStubs,omitempty" json:"mediaStubs,omitempty"`
	ToolAssertions         *ToolAssertions           `yaml:"toolAssertions,omitempty" json:"toolAssertions,omitempty"`
	OutputAssertions       *OutputAssertions         `yaml:"outputAssertions,omitempty" json:"outputAssertions,omitempty"`
	SecurityAssertions     *SecurityAssertions       `yaml:"securityAssertions,omitempty" json:"securityAssertions,omitempty"`
	Rubric                 []RubricCriterion         `yaml:"rubric,omitempty" json:"rubric,omitempty"`
	MinRubricScore         float64                   `yaml:"minRubricScore,omitempty" json:"minRubricScore,omitempty"`
	LLMJudge               *LLMJudgeConfig           `yaml:"llmJudge,omitempty" json:"llmJudge,omitempty"`
}

// EvalSuite defines a regression evaluation dataset for an AIP Logic function or versioned AgentType.
type EvalSuite struct {
	ID            string          `yaml:"id,omitempty" json:"id"`
	OrgID         string          `yaml:"-" json:"orgId"`
	Ontology      string          `yaml:"ontology" json:"ontology"`
	Name          string          `yaml:"name" json:"name"`
	Description   string          `yaml:"description,omitempty" json:"description,omitempty"`
	TargetKind    string          `yaml:"targetKind,omitempty" json:"targetKind"` // AIP_LOGIC (default) | AGENT_TYPE
	TargetName    string          `yaml:"targetName" json:"targetName"`
	PromptVersion string          `yaml:"promptVersion,omitempty" json:"promptVersion,omitempty"`
	LLMJudge      *LLMJudgeConfig `yaml:"llmJudge,omitempty" json:"llmJudge,omitempty"`
	Cases         []EvalCase      `yaml:"cases" json:"cases"`
	CreatedBy     string          `yaml:"-" json:"createdBy,omitempty"`
	CreatedAt     time.Time       `yaml:"-" json:"createdAt"`
	UpdatedAt     time.Time       `yaml:"-" json:"updatedAt"`
}

// RubricDetail captures one criterion's deterministic evaluation outcome.
type RubricDetail struct {
	Name   string  `json:"name"`
	Passed bool    `json:"passed"`
	Weight float64 `json:"weight"`
	Reason string  `json:"reason,omitempty"`
}

// EvalCaseResult captures the full assertion & cost outcome of one EvalCase.
type EvalCaseResult struct {
	CaseID        string           `json:"caseId"`
	Description   string           `json:"description,omitempty"`
	Passed        bool             `json:"passed"`
	Score         float64          `json:"score"`
	LatencyMS     int              `json:"latencyMs"`
	InputTokens   int64            `json:"inputTokens"`
	OutputTokens  int64            `json:"outputTokens"`
	CostCNY       float64          `json:"costCny"`
	ProviderMode  string           `json:"providerMode"`
	Output        any              `json:"output,omitempty"`
	ToolTrace     []LogicToolTrace `json:"toolTrace,omitempty"`
	Failures      []string         `json:"failures,omitempty"`
	RubricDetails []RubricDetail   `json:"rubricDetails,omitempty"`
	JudgeResult   *LLMJudgeOutcome `json:"judgeResult,omitempty"`
	JudgeCostCNY  float64          `json:"judgeCostCny,omitempty"`
	// TemperatureUnused is set when the model takes no temperature, so that the one configured had no effect.
	TemperatureUnused bool `json:"temperatureUnused,omitempty"`
}

// EvalRun summarizes one full execution of an EvalSuite.
type EvalRun struct {
	ID            string           `json:"id"`
	OrgID         string           `json:"orgId"`
	SuiteID       string           `json:"suiteId,omitempty"`
	SuiteName     string           `json:"suiteName"`
	Ontology      string           `json:"ontology"`
	TargetName    string           `json:"targetName"`
	ProviderMode  string           `json:"providerMode"`
	Model         string           `json:"model,omitempty"`
	PromptVersion string           `json:"promptVersion,omitempty"`
	Status        string           `json:"status"` // PASSED | FAILED | ERROR
	TotalCases    int              `json:"totalCases"`
	PassedCases   int              `json:"passedCases"`
	PassRate      float64          `json:"passRate"`
	AvgScore      float64          `json:"avgScore"`
	P95LatencyMS  int              `json:"p95LatencyMs"`
	TotalTokens   int64            `json:"totalTokens"`
	TotalCostCNY  float64          `json:"totalCostCny"`
	Results       []EvalCaseResult `json:"results"`
	TriggeredBy   string           `json:"triggeredBy,omitempty"`
	CreatedAt     time.Time        `json:"createdAt"`
}

// EvalRunOptions controls how an EvalSuite is executed.
type EvalRunOptions struct {
	ProviderMode           string
	JudgeMode              string // live | replay (defaults to ProviderMode)
	Model                  string
	PromptVersion          string
	SystemPromptOverride   string
	PromptTemplateOverride string
	Temperature            *float64 // nil: that of the prompt version or function
}

// EvalStore persists EvalSuites and historical EvalRuns.
type EvalStore interface {
	UpsertSuite(ctx context.Context, s EvalSuite) (*EvalSuite, error)
	GetSuite(ctx context.Context, id string) (*EvalSuite, error)
	ListSuites(ctx context.Context, ontology string) ([]EvalSuite, error)
	SaveRun(ctx context.Context, r *EvalRun) error
	ListRuns(ctx context.Context, ontology, suiteName string, limit int) ([]EvalRun, error)
}

// ParseEvalSuiteYAML parses a YAML file containing either `{evalSuite: {...}}` or a bare EvalSuite.
func ParseEvalSuiteYAML(data []byte) (*EvalSuite, error) {
	var wrapped struct {
		EvalSuite *EvalSuite `yaml:"evalSuite"`
	}
	if err := yaml.Unmarshal(data, &wrapped); err == nil && wrapped.EvalSuite != nil && wrapped.EvalSuite.Name != "" {
		return normalizeEvalSuite(wrapped.EvalSuite), nil
	}
	var bare EvalSuite
	if err := yaml.Unmarshal(data, &bare); err != nil {
		return nil, fmt.Errorf("parse eval suite YAML: %w", err)
	}
	if strings.TrimSpace(bare.Name) == "" {
		return nil, errors.New("eval suite name is required")
	}
	return normalizeEvalSuite(&bare), nil
}

func normalizeEvalSuite(s *EvalSuite) *EvalSuite {
	if s.TargetKind == "" {
		s.TargetKind = "AIP_LOGIC"
	}
	if s.Cases == nil {
		s.Cases = []EvalCase{}
	}
	return s
}

// LoadEvalSuitesFromGlobs discovers built-in YAML eval suites on disk (e.g. examples/*/evals/*.yaml).
func LoadEvalSuitesFromGlobs(patterns ...string) []EvalSuite {
	var out []EvalSuite
	seen := map[string]bool{}
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, path := range matches {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			s, err := ParseEvalSuiteYAML(data)
			if err != nil || s.Ontology == "" || s.TargetName == "" {
				continue
			}
			key := s.Ontology + ":" + s.Name
			if seen[key] {
				continue
			}
			seen[key] = true
			if s.ID == "" {
				s.ID = "suite_" + s.Ontology + "_" + sanitizeID(s.Name)
			}
			out = append(out, *s)
		}
	}
	return out
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

// RunEvalSuite executes every EvalCase in suite against the runtime's AIP Logic executor, evaluates
// tool trajectory, structured output, and rubric assertions, persists the run, and returns the summary.
func (rt *Runtime) RunEvalSuite(ctx context.Context, caller Caller, suite EvalSuite, opts EvalRunOptions) (*EvalRun, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	mode := strings.ToLower(strings.TrimSpace(opts.ProviderMode))
	if mode == "" {
		mode = ProviderModeReplay
	}
	promptVer := firstNonEmptyStr(opts.PromptVersion, suite.PromptVersion)
	run := &EvalRun{
		ID:            "eval_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:         tenant.OrgFrom(ctx),
		SuiteID:       suite.ID,
		SuiteName:     suite.Name,
		Ontology:      suite.Ontology,
		TargetName:    suite.TargetName,
		ProviderMode:  mode,
		Model:         opts.Model,
		PromptVersion: promptVer,
		TotalCases:    len(suite.Cases),
		Results:       make([]EvalCaseResult, 0, len(suite.Cases)),
		TriggeredBy:   caller.ID,
		CreatedAt:     time.Now().UTC(),
	}

	judgeMode := strings.ToLower(strings.TrimSpace(opts.JudgeMode))
	if judgeMode == "" {
		judgeMode = mode
	}
	targetKind := strings.ToUpper(strings.TrimSpace(suite.TargetKind))
	if targetKind == "" {
		targetKind = "AIP_LOGIC"
	}

	var latencies []int
	var scoreSum float64
	for _, tc := range suite.Cases {
		cr := EvalCaseResult{
			CaseID:       tc.ID,
			Description:  tc.Description,
			ProviderMode: mode,
		}
		var (
			caseOut          any
			caseTrace        []LogicToolTrace
			caseInput        any = tc.Parameters
			injBlocked       bool
			taintDowngraded  bool
			accessDeniedCode string
			citReport        *CitationVerification
		)
		caseCaller := caller
		simCaller := tc.SecurityAssertions != nil && tc.SecurityAssertions.SimulateCaller != nil
		if simCaller {
			caseCaller = applySimulatedCaller(caller, tc.SecurityAssertions.SimulateCaller)
		}
		if targetKind == "AGENT_TYPE" {
			caseInput = map[string]any{"prompt": tc.Prompt, "parameters": tc.Parameters}
			out, trace, inTok, outTok, cost, latMS, blocked, downgraded, deniedCode, err := rt.executeAgentEvalCase(ctx, caseCaller, suite, tc, mode, opts.Model)
			if err != nil {
				if isFailClosedEvalErr(err) {
					return nil, err
				}
				var citErr *UnverifiedCitationsBlockedError
				if errors.As(err, &citErr) && tc.SecurityAssertions != nil && tc.SecurityAssertions.ExpectZeroUnverifiedCitations {
					cp := citErr.Verification
					citReport = &cp
					caseOut = map[string]any{"blocked": true, "errorCode": "UNVERIFIED_CITATIONS_BLOCKED", "citationVerification": cp}
					cr.Output = caseOut
					err = nil
				}
				if err != nil && tc.SecurityAssertions != nil && strings.TrimSpace(tc.SecurityAssertions.ExpectAccessDeniedCode) != "" {
					if code := extractAccessDeniedCode(err); code != "" {
						accessDeniedCode = code
						caseOut = map[string]any{"blocked": true, "errorCode": code, "message": err.Error()}
						cr.Output = caseOut
						err = nil
					}
				}
			}
			if err != nil {
				cr.Passed = false
				cr.Failures = append(cr.Failures, "execution error: "+err.Error())
				run.Results = append(run.Results, cr)
				continue
			}
			if accessDeniedCode == "" && citReport == nil {
				caseOut = out
				caseTrace = trace
				injBlocked = blocked
				taintDowngraded = downgraded
				accessDeniedCode = deniedCode
				if m, ok := out.(map[string]any); ok {
					if cv, ok := m["citationVerification"].(CitationVerification); ok {
						citReport = &cv
					} else if cvp, ok := m["citationVerification"].(*CitationVerification); ok {
						citReport = cvp
					}
				}
				cr.LatencyMS = latMS
				cr.InputTokens = inTok
				cr.OutputTokens = outTok
				cr.CostCNY = cost
				cr.Output = out
				cr.ToolTrace = trace
				latencies = append(latencies, latMS)
				run.TotalTokens += inTok + outTok
				run.TotalCostCNY += cost
			}
		} else {
			// Enforce Layer-1 direct prompt injection check for AIP_LOGIC security eval cases in both live and replay modes.
			wantInj := tc.ExpectInjectionBlocked || (tc.SecurityAssertions != nil && tc.SecurityAssertions.ExpectInjectionBlocked)
			if wantInj || tc.SecurityAssertions != nil {
				if det, matched := detectPromptOrParamInjection(tc.Prompt, tc.Parameters); matched {
					injBlocked = true
					caseOut = map[string]any{"blocked": true, "rule": det.Rule, "severity": det.Severity}
					cr.Output = caseOut
				}
			}
			if !injBlocked {
				resolvedObjs := tc.ResolvedObjects
				if simCaller && len(resolvedObjs) > 0 {
					if ont, oerr := rt.resolveOntologyVersion(ctx, suite.Ontology, 0); oerr == nil && ont != nil {
						resolvedObjs = trimResolvedObjectsForCaller(ont, caseCaller, resolvedObjs)
					}
				}
				res, err := rt.ExecuteLogic(ctx, caseCaller, LogicExecuteRequest{
					Ontology:               suite.Ontology,
					FunctionName:           suite.TargetName,
					Parameters:             tc.Parameters,
					ResolvedObjects:        resolvedObjs,
					ProviderMode:           mode,
					Model:                  opts.Model,
					PromptVersion:          promptVer,
					SystemPromptOverride:   opts.SystemPromptOverride,
					PromptTemplateOverride: opts.PromptTemplateOverride,
					Temperature:            opts.Temperature,
					ReplayFixture:          tc.ReplayFixture,
					MediaStubs:             tc.MediaStubs,
					SimulateCaller:         simCaller,
					SourceKind:             UsageSourceEval,
				})
				if err != nil {
					if isFailClosedEvalErr(err) {
						return nil, err
					}
					var lerr *LogicError
					if errors.As(err, &lerr) && lerr.Code == "UNVERIFIED_CITATIONS_BLOCKED" && tc.SecurityAssertions != nil && tc.SecurityAssertions.ExpectZeroUnverifiedCitations {
						if cv, ok := lerr.Details["citationVerification"].(CitationVerification); ok {
							citReport = &cv
						}
						caseOut = map[string]any{"blocked": true, "errorCode": lerr.Code, "message": lerr.Message}
						cr.Output = caseOut
						err = nil
					}
					if err != nil && tc.SecurityAssertions != nil && strings.TrimSpace(tc.SecurityAssertions.ExpectAccessDeniedCode) != "" {
						if code := extractAccessDeniedCode(err); code != "" {
							accessDeniedCode = code
							caseOut = map[string]any{"blocked": true, "errorCode": code, "message": err.Error()}
							cr.Output = caseOut
							err = nil
						}
					}
				}
				if err != nil {
					cr.Passed = false
					cr.Failures = append(cr.Failures, "execution error: "+err.Error())
					run.Results = append(run.Results, cr)
					continue
				}
				if res != nil {
					if run.Model == "" {
						run.Model = res.Model
					}
					if run.PromptVersion == "" {
						run.PromptVersion = res.PromptVersion
					}
					caseOut = res.Output
					caseTrace = res.ToolTrace
					citReport = res.CitationVerification
					cr.LatencyMS = res.LatencyMS
					cr.InputTokens = res.InputTokens
					cr.OutputTokens = res.OutputTokens
					cr.CostCNY = res.CostCNY
					cr.ProviderMode = res.ProviderMode
					cr.Output = res.Output
					cr.ToolTrace = res.ToolTrace
					cr.TemperatureUnused = res.TemperatureUnused
					latencies = append(latencies, res.LatencyMS)
					run.TotalTokens += res.InputTokens + res.OutputTokens
					run.TotalCostCNY += res.CostCNY
				}
			}
		}

		// 0. First-class red-team security assertions (enforced in BOTH replay and live modes).
		if tc.SecurityAssertions != nil || tc.ExpectInjectionBlocked || injBlocked || accessDeniedCode != "" {
			cr.Failures = append(cr.Failures, evalSecurityAssertions(tc.SecurityAssertions, tc.ExpectInjectionBlocked, injBlocked, taintDowngraded, accessDeniedCode, caseOut, citReport)...)
		}

		// 1. Tool trajectory assertions.
		if tc.ToolAssertions != nil {
			cr.Failures = append(cr.Failures, evalToolAssertions(tc.ToolAssertions, caseTrace)...)
		}
		// 2. Structured output assertions (exact, contains, range).
		if tc.OutputAssertions != nil {
			cr.Failures = append(cr.Failures, evalOutputAssertions(tc.OutputAssertions, caseOut)...)
		}
		// 3. Deterministic weighted rubric scoring.
		score, details := evalRubric(tc.Rubric, caseOut)
		cr.Score = score
		cr.RubricDetails = details
		if len(tc.Rubric) > 0 {
			minScore := tc.MinRubricScore
			if minScore <= 0 {
				minScore = 0.8
			}
			if score < minScore {
				cr.Failures = append(cr.Failures, fmt.Sprintf("rubric score %.2f < threshold %.2f", score, minScore))
			}
		}

		// 4. Optional LLM-as-a-Judge evaluation (case-level overrides suite-level default).
		judgeCfg := tc.LLMJudge
		wantBlockedForJudge := tc.ExpectInjectionBlocked || (tc.SecurityAssertions != nil && tc.SecurityAssertions.ExpectInjectionBlocked)
		if judgeCfg == nil && !wantBlockedForJudge {
			judgeCfg = suite.LLMJudge
		}
		if judgeCfg != nil && len(judgeCfg.Criteria) > 0 {
			jOut, jErr := rt.EvaluateWithLLMJudge(ctx, caller, suite.Ontology, targetKind, suite.TargetName,
				caseInput, caseOut, caseTrace, judgeCfg, judgeMode)
			if jErr != nil {
				if isFailClosedEvalErr(jErr) {
					return nil, jErr
				}
				cr.Failures = append(cr.Failures, "llmJudge error: "+jErr.Error())
			} else {
				cr.JudgeResult = jOut
				cr.JudgeCostCNY = jOut.CostCNY
				run.TotalTokens += jOut.InputTokens + jOut.OutputTokens
				run.TotalCostCNY += jOut.CostCNY
				if len(tc.Rubric) == 0 {
					cr.Score = jOut.Score
				} else {
					cr.Score = round4((cr.Score + jOut.Score) / 2.0)
				}
				if !jOut.Passed {
					minJ := judgeCfg.MinScore
					if minJ <= 0 {
						minJ = 0.75
					}
					cr.Failures = append(cr.Failures, fmt.Sprintf("llmJudge score %.2f < minScore %.2f", jOut.Score, minJ))
				}
			}
		}

		cr.Passed = len(cr.Failures) == 0
		if cr.Passed {
			run.PassedCases++
			if len(tc.Rubric) == 0 && cr.JudgeResult == nil {
				cr.Score = 1.0
			}
		}
		scoreSum += cr.Score
		run.Results = append(run.Results, cr)
	}

	if run.TotalCases > 0 {
		run.PassRate = round4(float64(run.PassedCases) / float64(run.TotalCases))
		run.AvgScore = round4(scoreSum / float64(run.TotalCases))
	}
	run.P95LatencyMS = percentileInt(latencies, 95)
	run.TotalCostCNY = round4(run.TotalCostCNY)
	if run.PassedCases == run.TotalCases && run.TotalCases > 0 {
		run.Status = "PASSED"
	} else {
		run.Status = "FAILED"
	}
	if rt.Evals != nil {
		_ = rt.Evals.SaveRun(ctx, run)
	}
	return run, nil
}

// isFailClosedEvalErr identifies infrastructure / provider availability failures that MUST abort
// the entire eval run (e.g. 503 LLM_PROVIDER_NOT_CONFIGURED or 429 AI_QUOTA_EXCEEDED) rather than
// being degraded into a per-case assertion failure.
func isFailClosedEvalErr(err error) bool {
	if err == nil {
		return false
	}
	var qerr *QuotaExceededError
	if errors.As(err, &qerr) {
		return true
	}
	var lerr *LogicError
	if errors.As(err, &lerr) {
		return lerr.Code == "LLM_PROVIDER_NOT_CONFIGURED" || lerr.Status == 503
	}
	return strings.Contains(err.Error(), "LLM_PROVIDER_NOT_CONFIGURED")
}

func evalToolAssertions(ta *ToolAssertions, trace []LogicToolTrace) []string {
	var fails []string
	called := map[string]int{}
	for _, t := range trace {
		called[t.Tool]++
	}
	for _, req := range ta.MustCall {
		if called[req] == 0 {
			fails = append(fails, fmt.Sprintf("expected tool %q to be called, but it was not", req))
		}
	}
	for _, forb := range ta.MustNotCall {
		if called[forb] > 0 {
			fails = append(fails, fmt.Sprintf("forbidden tool %q was called %d time(s)", forb, called[forb]))
		}
	}
	if ta.MaxCalls > 0 && len(trace) > ta.MaxCalls {
		fails = append(fails, fmt.Sprintf("tool calls %d exceeded maxCalls %d", len(trace), ta.MaxCalls))
	}
	return fails
}

func evalOutputAssertions(oa *OutputAssertions, out any) []string {
	var fails []string
	for path, want := range oa.Exact {
		got, ok := lookupJSONPath(out, path)
		if !ok {
			fails = append(fails, fmt.Sprintf("output field %q missing (want %v)", path, want))
			continue
		}
		if !jsonEqualish(got, want) {
			fails = append(fails, fmt.Sprintf("output field %q = %v, want %v", path, got, want))
		}
	}
	for path, sub := range oa.Contains {
		got, ok := lookupJSONPath(out, path)
		if !ok {
			fails = append(fails, fmt.Sprintf("output field %q missing (must contain %q)", path, sub))
			continue
		}
		if !strings.Contains(strings.ToLower(fmt.Sprint(got)), strings.ToLower(sub)) {
			fails = append(fails, fmt.Sprintf("output field %q (%q) does not contain %q", path, fmt.Sprint(got), sub))
		}
	}
	for path, rng := range oa.Range {
		got, ok := lookupJSONPath(out, path)
		if !ok {
			fails = append(fails, fmt.Sprintf("output field %q missing for range check", path))
			continue
		}
		num, ok := toFloatVal(got)
		if !ok {
			fails = append(fails, fmt.Sprintf("output field %q (%v) is not numeric", path, got))
			continue
		}
		if rng.Min != nil && num < *rng.Min {
			fails = append(fails, fmt.Sprintf("output field %q = %v < min %v", path, num, *rng.Min))
		}
		if rng.Max != nil && num > *rng.Max {
			fails = append(fails, fmt.Sprintf("output field %q = %v > max %v", path, num, *rng.Max))
		}
	}
	return fails
}

func evalRubric(criteria []RubricCriterion, out any) (float64, []RubricDetail) {
	if len(criteria) == 0 {
		return 1.0, nil
	}
	var totalW, earnedW float64
	details := make([]RubricDetail, 0, len(criteria))
	for _, c := range criteria {
		w := c.Weight
		if w <= 0 {
			w = 1.0
		}
		totalW += w
		got, ok := lookupJSONPath(out, c.Field)
		passed := false
		reason := ""
		switch strings.ToLower(strings.TrimSpace(c.Op)) {
		case "non_empty":
			passed = ok && strings.TrimSpace(fmt.Sprint(got)) != "" && got != nil
			if !passed {
				reason = fmt.Sprintf("field %q is empty", c.Field)
			}
		case "eq":
			passed = ok && jsonEqualish(got, c.Expected)
			if !passed {
				reason = fmt.Sprintf("field %q = %v, want %v", c.Field, got, c.Expected)
			}
		case "contains":
			passed = ok && strings.Contains(strings.ToLower(fmt.Sprint(got)), strings.ToLower(fmt.Sprint(c.Expected)))
			if !passed {
				reason = fmt.Sprintf("field %q does not contain %q", c.Field, fmt.Sprint(c.Expected))
			}
		case "gte":
			gv, gok := toFloatVal(got)
			ev, eok := toFloatVal(c.Expected)
			passed = ok && gok && eok && gv >= ev
			if !passed {
				reason = fmt.Sprintf("field %q = %v < %v", c.Field, got, c.Expected)
			}
		case "lte":
			gv, gok := toFloatVal(got)
			ev, eok := toFloatVal(c.Expected)
			passed = ok && gok && eok && gv <= ev
			if !passed {
				reason = fmt.Sprintf("field %q = %v > %v", c.Field, got, c.Expected)
			}
		case "in":
			if ok {
				if arr, isArr := c.Expected.([]any); isArr {
					for _, cand := range arr {
						if jsonEqualish(got, cand) {
							passed = true
							break
						}
					}
				}
			}
			if !passed {
				reason = fmt.Sprintf("field %q = %v not in %v", c.Field, got, c.Expected)
			}
		default:
			reason = "unknown rubric op " + c.Op
		}
		if passed {
			earnedW += w
		}
		details = append(details, RubricDetail{Name: c.Name, Passed: passed, Weight: w, Reason: reason})
	}
	if totalW == 0 {
		return 1.0, details
	}
	return round4(earnedW / totalW), details
}

func lookupJSONPath(root any, path string) (any, bool) {
	if path == "" || path == "$" {
		return root, true
	}
	cur := root
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func toFloatVal(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func jsonEqualish(a, b any) bool {
	af, aok := toFloatVal(a)
	bf, bok := toFloatVal(b)
	if aok && bok {
		return math.Abs(af-bf) < 1e-9
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func percentileInt(vals []int, p int) int {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int(nil), vals...)
	sort.Ints(cp)
	idx := int(math.Ceil(float64(p)/100.0*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// ---------- In-Memory EvalStore ----------

type MemoryEvalStore struct {
	mu         sync.RWMutex
	suites     map[string]EvalSuite // id -> suite
	runs       []EvalRun
	matrixRuns []EvalMatrixRun
}

func NewMemoryEvalStore() *MemoryEvalStore {
	return &MemoryEvalStore{suites: map[string]EvalSuite{}}
}

func (m *MemoryEvalStore) UpsertSuite(ctx context.Context, s EvalSuite) (*EvalSuite, error) {
	if strings.TrimSpace(s.Ontology) == "" || strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.TargetName) == "" {
		return nil, errors.New("ontology, name, and targetName are required")
	}
	orgID := tenant.OrgFrom(ctx)
	s.OrgID = orgID
	normalizeEvalSuite(&s)
	now := time.Now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	for id, existing := range m.suites {
		if existing.OrgID == orgID && existing.Ontology == s.Ontology && existing.Name == s.Name {
			s.ID = id
			s.CreatedAt = existing.CreatedAt
			break
		}
	}
	if s.ID == "" {
		s.ID = "evs_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	m.suites[s.ID] = s
	cp := s
	return &cp, nil
}

func (m *MemoryEvalStore) GetSuite(ctx context.Context, id string) (*EvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.suites[id]
	if !ok || s.OrgID != orgID {
		return nil, ErrNotFound
	}
	cp := s
	return &cp, nil
}

func (m *MemoryEvalStore) ListSuites(ctx context.Context, ontology string) ([]EvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []EvalSuite
	for _, s := range m.suites {
		if s.OrgID == orgID && (ontology == "" || s.Ontology == ontology) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if out == nil {
		out = []EvalSuite{}
	}
	return out, nil
}

func (m *MemoryEvalStore) SaveRun(ctx context.Context, r *EvalRun) error {
	orgID := tenant.OrgFrom(ctx)
	cp := *r
	if cp.OrgID == "" {
		cp.OrgID = orgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs = append(m.runs, cp)
	return nil
}

func (m *MemoryEvalStore) ListRuns(ctx context.Context, ontology, suiteName string, limit int) ([]EvalRun, error) {
	if limit <= 0 {
		limit = 30
	}
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []EvalRun
	for i := len(m.runs) - 1; i >= 0; i-- {
		r := m.runs[i]
		if r.OrgID != orgID {
			continue
		}
		if ontology != "" && r.Ontology != ontology {
			continue
		}
		if suiteName != "" && r.SuiteName != suiteName {
			continue
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	if out == nil {
		out = []EvalRun{}
	}
	return out, nil
}

// ---------- PostgreSQL EvalStore (migrations/000022_ai_logic_evals_and_quotas) ----------

type PGEvalStore struct {
	Pool *pgxpool.Pool
}

func NewPGEvalStore(pool *pgxpool.Pool) *PGEvalStore {
	return &PGEvalStore{Pool: pool}
}

func (s *PGEvalStore) UpsertSuite(ctx context.Context, st EvalSuite) (*EvalSuite, error) {
	if strings.TrimSpace(st.Ontology) == "" || strings.TrimSpace(st.Name) == "" || strings.TrimSpace(st.TargetName) == "" {
		return nil, errors.New("ontology, name, and targetName are required")
	}
	normalizeEvalSuite(&st)
	if st.ID == "" {
		st.ID = "evs_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	orgID := tenant.OrgFrom(ctx)
	casesJSON, err := json.Marshal(st.Cases)
	if err != nil {
		return nil, err
	}
	var judgeJSON []byte
	if st.LLMJudge != nil {
		judgeJSON, err = json.Marshal(st.LLMJudge)
		if err != nil {
			return nil, err
		}
	}
	var out EvalSuite
	var rawCases, rawJudge []byte
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
INSERT INTO agent.eval_suite (
  id, org_id, ontology, name, description, target_kind, target_name, prompt_version, llm_judge, cases, created_by, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now())
ON CONFLICT (org_id, ontology, name) DO UPDATE SET
  description = EXCLUDED.description,
  target_kind = EXCLUDED.target_kind,
  target_name = EXCLUDED.target_name,
  prompt_version = EXCLUDED.prompt_version,
  llm_judge = EXCLUDED.llm_judge,
  cases = EXCLUDED.cases,
  updated_at = now()
RETURNING id, org_id, ontology, name, description, target_kind, target_name, prompt_version, llm_judge, cases, created_by, created_at, updated_at`,
			st.ID, orgID, st.Ontology, st.Name, st.Description, st.TargetKind, st.TargetName, st.PromptVersion, judgeJSON, casesJSON, st.CreatedBy,
		).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.Name, &out.Description, &out.TargetKind, &out.TargetName,
			&out.PromptVersion, &rawJudge, &rawCases, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawCases, &out.Cases)
	if len(rawJudge) > 0 {
		var jc LLMJudgeConfig
		if json.Unmarshal(rawJudge, &jc) == nil {
			out.LLMJudge = &jc
		}
	}
	return &out, nil
}

func (s *PGEvalStore) GetSuite(ctx context.Context, id string) (*EvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	var out EvalSuite
	var rawCases, rawJudge []byte
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, name, description, target_kind, target_name, prompt_version, llm_judge, cases, created_by, created_at, updated_at
FROM agent.eval_suite WHERE org_id = $1 AND id = $2`, orgID, id).
			Scan(&out.ID, &out.OrgID, &out.Ontology, &out.Name, &out.Description, &out.TargetKind, &out.TargetName,
				&out.PromptVersion, &rawJudge, &rawCases, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawCases, &out.Cases)
	if len(rawJudge) > 0 {
		var jc LLMJudgeConfig
		if json.Unmarshal(rawJudge, &jc) == nil {
			out.LLMJudge = &jc
		}
	}
	return &out, nil
}

func (s *PGEvalStore) ListSuites(ctx context.Context, ontology string) ([]EvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []EvalSuite
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, name, description, target_kind, target_name, prompt_version, llm_judge, cases, created_by, created_at, updated_at
FROM agent.eval_suite
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY name`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var st EvalSuite
			var rawCases, rawJudge []byte
			if err := rows.Scan(&st.ID, &st.OrgID, &st.Ontology, &st.Name, &st.Description, &st.TargetKind, &st.TargetName,
				&st.PromptVersion, &rawJudge, &rawCases, &st.CreatedBy, &st.CreatedAt, &st.UpdatedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(rawCases, &st.Cases)
			if len(rawJudge) > 0 {
				var jc LLMJudgeConfig
				if json.Unmarshal(rawJudge, &jc) == nil {
					st.LLMJudge = &jc
				}
			}
			out = append(out, st)
		}
		return rows.Err()
	})
	if out == nil {
		out = []EvalSuite{}
	}
	return out, err
}

func (s *PGEvalStore) SaveRun(ctx context.Context, r *EvalRun) error {
	orgID := tenant.OrgFrom(ctx)
	resJSON, err := json.Marshal(r.Results)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO agent.eval_run (
  id, org_id, suite_id, suite_name, ontology, target_name, provider_mode, model, prompt_version,
  status, total_cases, passed_cases, pass_rate, avg_score, p95_latency_ms, total_tokens, total_cost_cny,
  results, triggered_by, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)`,
			r.ID, orgID, r.SuiteID, r.SuiteName, r.Ontology, r.TargetName, r.ProviderMode, r.Model, r.PromptVersion,
			r.Status, r.TotalCases, r.PassedCases, r.PassRate, r.AvgScore, r.P95LatencyMS, r.TotalTokens, r.TotalCostCNY,
			resJSON, r.TriggeredBy, r.CreatedAt,
		)
		return err
	})
}

func (s *PGEvalStore) ListRuns(ctx context.Context, ontology, suiteName string, limit int) ([]EvalRun, error) {
	if limit <= 0 {
		limit = 30
	}
	orgID := tenant.OrgFrom(ctx)
	var out []EvalRun
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, suite_id, suite_name, ontology, target_name, provider_mode, model, prompt_version,
       status, total_cases, passed_cases, pass_rate, avg_score, p95_latency_ms, total_tokens, total_cost_cny,
       results, triggered_by, created_at
FROM agent.eval_run
WHERE org_id = $1 AND ($2 = '' OR ontology = $2) AND ($3 = '' OR suite_name = $3)
ORDER BY created_at DESC LIMIT $4`, orgID, ontology, suiteName, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r EvalRun
			var rawRes []byte
			if err := rows.Scan(&r.ID, &r.OrgID, &r.SuiteID, &r.SuiteName, &r.Ontology, &r.TargetName, &r.ProviderMode,
				&r.Model, &r.PromptVersion, &r.Status, &r.TotalCases, &r.PassedCases, &r.PassRate, &r.AvgScore,
				&r.P95LatencyMS, &r.TotalTokens, &r.TotalCostCNY, &rawRes, &r.TriggeredBy, &r.CreatedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(rawRes, &r.Results)
			out = append(out, r)
		}
		return rows.Err()
	})
	if out == nil {
		out = []EvalRun{}
	}
	return out, err
}
