package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticCompiledSource struct{ ont *spec.CompiledOntology }

func (s staticCompiledSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func newEvalCmd(stdout, stderr io.Writer) *cobra.Command {
	evalCmd := &cobra.Command{
		Use:   "eval",
		Short: "Run declarative AIP Logic evaluation suites (CI regression gate)",
	}
	evalCmd.AddCommand(newEvalRunCmd(stdout, stderr))
	evalCmd.AddCommand(newEvalMatrixCmd(stdout, stderr))
	return evalCmd
}

func newEvalRunCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		ontologyDir string
		agentURL    string
		mode        string
		judgeMode   string
		model       string
		minPassRate float64
		asJSON      bool
		actor       string
		orgID       string
	)
	cmd := &cobra.Command{
		Use:   "run <suite.yaml | evals-dir>",
		Short: "Execute one or more AIP Eval YAML suites and enforce pass-rate gate",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := collectEvalFiles(args[0])
			if err != nil {
				return err
			}
			if len(paths) == 0 {
				return fmt.Errorf("no eval YAML files found at %q", args[0])
			}

			var localRT *agent.Runtime
			if strings.TrimSpace(agentURL) == "" {
				if ontologyDir == "" {
					// Infer ontology root as parent of evals/ when omitted.
					base := args[0]
					if info, statErr := os.Stat(base); statErr == nil && !info.IsDir() {
						base = filepath.Dir(base)
					}
					if filepath.Base(base) == "evals" {
						ontologyDir = filepath.Dir(base)
					} else {
						ontologyDir = "."
					}
				}
				ont, diags := compileDir(ontologyDir)
				if diags.HasErrors(false) {
					fmt.Fprintf(stderr, "ontology compile failed for %s: %v\n", ontologyDir, diags)
					return errFailed
				}
				localRT = agent.NewRuntime(
					agent.NewMemoryStore(),
					staticCompiledSource{ont: ont},
					agent.NewProviderRouterFromEnv(),
					agent.RuntimeConfig{},
				)
			}

			var runs []*agent.EvalRun
			failedGate := false
			ctx := tenant.WithOrg(cmd.Context(), orgID)
			caller := agent.Caller{ID: actor, OrgID: orgID, Kind: "SERVICE"}

			for _, p := range paths {
				raw, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				suite, err := agent.ParseEvalSuiteYAML(raw)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				var run *agent.EvalRun
				if strings.TrimSpace(agentURL) != "" {
					run, err = runRemoteEval(ctx, agentURL, actor, orgID, string(raw), mode, judgeMode, model)
				} else {
					run, err = localRT.RunEvalSuite(ctx, caller, *suite, agent.EvalRunOptions{
						ProviderMode: mode,
						JudgeMode:    judgeMode,
						Model:        model,
					})
				}
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				runs = append(runs, run)
				if run.PassRate < minPassRate {
					failedGate = true
				}
			}

			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(runs)
			} else {
				for _, r := range runs {
					fmt.Fprintf(stdout, "[%s] %s (%s/%s) mode=%s pass=%d/%d (%.1f%%) avgScore=%.2f p95=%dms tokens=%d cost=%.4f CNY\n",
						r.Status, r.SuiteName, r.Ontology, r.TargetName, r.ProviderMode,
						r.PassedCases, r.TotalCases, r.PassRate*100, r.AvgScore, r.P95LatencyMS, r.TotalTokens, r.TotalCostCNY)
					for _, cr := range r.Results {
						mark := "PASS"
						if !cr.Passed {
							mark = "FAIL"
						}
						fmt.Fprintf(stdout, "  - [%s] %s (score=%.2f, %dms)\n", mark, cr.CaseID, cr.Score, cr.LatencyMS)
						if cr.JudgeResult != nil {
							fmt.Fprintf(stdout, "      judge=%s/%s score=%.2f passed=%v (%s)\n",
								cr.JudgeResult.Provider, cr.JudgeResult.Model, cr.JudgeResult.Score, cr.JudgeResult.Passed, cr.JudgeResult.Rationale)
						}
						for _, f := range cr.Failures {
							fmt.Fprintf(stdout, "      * %s\n", f)
						}
					}
				}
			}

			if failedGate {
				fmt.Fprintf(stderr, "eval gate failed: pass rate below minimum threshold %.2f\n", minPassRate)
				return errFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&ontologyDir, "ontology-dir", "", "local ontology directory for standalone offline eval execution")
	cmd.Flags().StringVar(&agentURL, "agent-url", "", "optional remote agent-service URL (e.g. http://127.0.0.1:8086)")
	cmd.Flags().StringVar(&mode, "mode", agent.ProviderModeReplay, "provider execution mode: replay (deterministic CI) or live")
	cmd.Flags().StringVar(&judgeMode, "judge-mode", "", "LLM-as-a-Judge execution mode: replay or live (defaults to --mode)")
	cmd.Flags().StringVar(&model, "model", "", "optional model override")
	cmd.Flags().Float64Var(&minPassRate, "min-pass-rate", 1.0, "minimum pass rate in [0,1] required for exit code 0")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output structured JSON report")
	cmd.Flags().StringVar(&actor, "actor", "ci-eval-runner", "actor identifier recorded on eval runs")
	cmd.Flags().StringVar(&orgID, "org", "default", "tenant organization ID")
	return cmd
}

func collectEvalFiles(target string) ([]string, error) {
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []string{target}, nil
	}
	var out []string
	err = filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".yaml" || ext == ".yml" {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func runRemoteEval(ctx context.Context, baseURL, actor, orgID, suiteYAML, mode, judgeMode, model string) (*agent.EvalRun, error) {
	payload, _ := json.Marshal(map[string]any{
		"suiteYaml":    suiteYAML,
		"providerMode": mode,
		"judgeMode":    judgeMode,
		"model":        model,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/v1/agent/evals/run", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("ONTO_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else {
		setDevIdentity(req, actor)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if mode != "" {
		req.Header.Set(agent.HeaderProviderMode, mode)
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("agent-service %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var run agent.EvalRun
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

func newEvalMatrixCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		ontologyDir   string
		agentURL      string
		suiteID       string
		modelsCSV     string
		promptsCSV    string
		mode          string
		judgeMode     string
		promoteWinner bool
		asJSON        bool
		actor         string
		orgID         string
	)
	cmd := &cobra.Command{
		Use:   "matrix <suite.yaml | suite-id>",
		Short: "Run a Multi-Model x Multi-Prompt A/B evaluation matrix with Pareto frontier analysis",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			models := parseMatrixModelsFlag(modelsCSV)
			prompts := parseMatrixPromptsFlag(promptsCSV)
			if len(models) == 0 {
				return fmt.Errorf("--models requires at least one model spec (e.g. deterministic_planner:ontology-planner-v1)")
			}
			if len(prompts) == 0 {
				return fmt.Errorf("--prompts requires at least one prompt variant (e.g. v1=Concise,v2=Detailed)")
			}
			ctx := tenant.WithOrg(cmd.Context(), orgID)
			caller := agent.Caller{ID: actor, OrgID: orgID, Kind: "SERVICE"}

			var (
				matrixRun *agent.EvalMatrixRun
				err       error
			)
			if strings.TrimSpace(agentURL) != "" {
				targetSuiteID := strings.TrimSpace(suiteID)
				var suiteYAML string
				if info, statErr := os.Stat(args[0]); statErr == nil && !info.IsDir() {
					raw, readErr := os.ReadFile(args[0])
					if readErr != nil {
						return readErr
					}
					suiteYAML = string(raw)
					if targetSuiteID == "" {
						if parsed, pErr := agent.ParseEvalSuiteYAML(raw); pErr == nil && parsed.ID != "" {
							targetSuiteID = parsed.ID
						} else {
							targetSuiteID = strings.TrimSuffix(filepath.Base(args[0]), filepath.Ext(args[0]))
						}
					}
				} else if targetSuiteID == "" {
					targetSuiteID = strings.TrimSpace(args[0])
				}
				matrixRun, err = runRemoteEvalMatrix(ctx, agentURL, actor, orgID, targetSuiteID, suiteYAML, models, prompts, mode, judgeMode)
			} else {
				raw, readErr := os.ReadFile(args[0])
				if readErr != nil {
					return readErr
				}
				suite, pErr := agent.ParseEvalSuiteYAML(raw)
				if pErr != nil {
					return fmt.Errorf("%s: %w", args[0], pErr)
				}
				if ontologyDir == "" {
					base := filepath.Dir(args[0])
					if filepath.Base(base) == "evals" {
						ontologyDir = filepath.Dir(base)
					} else {
						ontologyDir = "."
					}
				}
				ont, diags := compileDir(ontologyDir)
				if diags.HasErrors(false) {
					fmt.Fprintf(stderr, "ontology compile failed for %s: %v\n", ontologyDir, diags)
					return errFailed
				}
				localRT := agent.NewRuntime(
					agent.NewMemoryStore(),
					staticCompiledSource{ont: ont},
					agent.NewProviderRouterFromEnv(),
					agent.RuntimeConfig{},
				)
				matrixRun, err = localRT.RunEvalMatrix(ctx, caller, *suite, agent.EvalMatrixRequest{
					Models:         models,
					PromptVersions: prompts,
					ProviderMode:   mode,
					JudgeMode:      judgeMode,
				})
			}
			if err != nil {
				return err
			}

			var promotedPromptID string
			if promoteWinner && strings.TrimSpace(agentURL) != "" && matrixRun.RecommendedCell != nil {
				if pid := strings.TrimSpace(matrixRun.RecommendedCell.PromptVersionID); pid != "" {
					if pErr := activateRemotePrompt(ctx, agentURL, actor, orgID, pid); pErr != nil {
						return fmt.Errorf("promote winner prompt %s: %w", pid, pErr)
					}
					promotedPromptID = pid
				}
			}

			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				if promotedPromptID != "" {
					_ = enc.Encode(map[string]any{"matrixRun": matrixRun, "promotedPromptId": promotedPromptID})
				} else {
					_ = enc.Encode(matrixRun)
				}
				return nil
			}

			fmt.Fprintf(stdout, "Eval Matrix %s (%s/%s) mode=%s cells=%d\n",
				matrixRun.ID, matrixRun.Ontology, matrixRun.SuiteName, matrixRun.ProviderMode, len(matrixRun.Cells))
			fmt.Fprintf(stdout, "%-28s %-18s %9s %9s %8s %10s %s\n", "MODEL", "PROMPT", "PASS RATE", "AVG SCORE", "P95 MS", "COST CNY", "PARETO")
			for _, cell := range matrixRun.Cells {
				tag := ""
				if cell.IsParetoOptimal {
					tag = "PARETO"
				}
				if matrixRun.RecommendedCell != nil && cell.CellID == matrixRun.RecommendedCell.CellID {
					tag = "RECOMMENDED"
				}
				modelDisplay := cell.Model
				if cell.Provider != "" {
					modelDisplay = cell.Provider + ":" + cell.Model
				}
				fmt.Fprintf(stdout, "%-28s %-18s %8.1f%% %9.2f %8d %10.4f %s\n",
					modelDisplay, cell.PromptVersionTag, cell.PassRate*100, cell.AvgScore, cell.P95LatencyMS, cell.TotalCostCNY, tag)
			}
			if promotedPromptID != "" {
				fmt.Fprintf(stdout, "Promoted winning prompt version: %s\n", promotedPromptID)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&ontologyDir, "ontology-dir", "", "local ontology directory for standalone offline eval matrix execution")
	cmd.Flags().StringVar(&agentURL, "agent-url", "", "optional remote agent-service URL (e.g. http://127.0.0.1:8086)")
	cmd.Flags().StringVar(&suiteID, "suite-id", "", "optional remote EvalSuite ID when passing a YAML file with --agent-url")
	cmd.Flags().StringVar(&modelsCSV, "models", "deterministic_planner:ontology-planner-v1", "comma-separated models (provider:model or model)")
	cmd.Flags().StringVar(&promptsCSV, "prompts", "baseline=Default concise grounded prompt", "comma-separated prompt variants (tag=systemPrompt or promptVersionId)")
	cmd.Flags().StringVar(&mode, "mode", agent.ProviderModeReplay, "provider execution mode: replay or live")
	cmd.Flags().StringVar(&judgeMode, "judge-mode", "", "LLM-as-a-Judge execution mode: replay or live")
	cmd.Flags().BoolVar(&promoteWinner, "promote-winner", false, "activate the Pareto-recommended promptVersionId on --agent-url")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output structured JSON report")
	cmd.Flags().StringVar(&actor, "actor", "ci-eval-runner", "actor identifier recorded on matrix runs")
	cmd.Flags().StringVar(&orgID, "org", "default", "tenant organization ID")
	return cmd
}

func parseMatrixModelsFlag(raw string) []agent.EvalMatrixModelSpec {
	var out []agent.EvalMatrixModelSpec
	for _, tok := range strings.Split(raw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		out = append(out, agent.ParseModelSpecString(tok))
	}
	return out
}

func parseMatrixPromptsFlag(raw string) []agent.EvalMatrixPromptSpec {
	var out []agent.EvalMatrixPromptSpec
	for _, tok := range strings.Split(raw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if tag, text, ok := strings.Cut(tok, "="); ok {
			out = append(out, agent.EvalMatrixPromptSpec{
				VersionTag:   strings.TrimSpace(tag),
				SystemPrompt: strings.TrimSpace(text),
			})
		} else {
			out = append(out, agent.EvalMatrixPromptSpec{
				ID:         tok,
				VersionTag: tok,
			})
		}
	}
	return out
}

func runRemoteEvalMatrix(ctx context.Context, baseURL, actor, orgID, suiteID, suiteYAML string, models []agent.EvalMatrixModelSpec, prompts []agent.EvalMatrixPromptSpec, mode, judgeMode string) (*agent.EvalMatrixRun, error) {
	body := map[string]any{
		"models":         models,
		"promptVersions": prompts,
		"providerMode":   mode,
		"judgeMode":      judgeMode,
	}
	if strings.TrimSpace(suiteYAML) != "" {
		body["suiteYaml"] = suiteYAML
	}
	payload, _ := json.Marshal(body)
	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/agent/evals/suites/" + suiteID + "/matrix"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("ONTO_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else {
		setDevIdentity(req, actor)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if mode != "" {
		req.Header.Set(agent.HeaderProviderMode, mode)
	}
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("agent-service %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var run agent.EvalMatrixRun
	if err := json.Unmarshal(raw, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

func activateRemotePrompt(ctx context.Context, baseURL, actor, orgID, promptID string) error {
	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/agent/prompts/" + promptID + "/activate"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	if tok := strings.TrimSpace(os.Getenv("ONTO_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else {
		setDevIdentity(req, actor)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return fmt.Errorf("agent-service %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}
