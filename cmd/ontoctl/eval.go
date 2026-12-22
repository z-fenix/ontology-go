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
