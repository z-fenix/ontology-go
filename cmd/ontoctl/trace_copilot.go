package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func attachAgentTraceCommands(agentCmd *cobra.Command, stdout, stderr io.Writer, ontology *string, asJSON *bool, callAgent func(method, path string, body any) ([]byte, error)) {
	tracesCmd := &cobra.Command{
		Use:   "traces",
		Short: "Inspect AIP execution waterfall traces and replay with candidate prompts or models",
	}

	var kind, sessionID, statusFilter string
	var limit int
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List AIP execution traces for an ontology",
		RunE: func(_ *cobra.Command, _ []string) error {
			q := url.Values{}
			if strings.TrimSpace(kind) != "" {
				q.Set("kind", strings.TrimSpace(kind))
			}
			if strings.TrimSpace(sessionID) != "" {
				q.Set("sessionId", strings.TrimSpace(sessionID))
			}
			if strings.TrimSpace(statusFilter) != "" {
				q.Set("status", strings.TrimSpace(statusFilter))
			}
			if limit > 0 {
				q.Set("limit", fmt.Sprintf("%d", limit))
			}
			p := "/api/v1/ontologies/" + url.PathEscape(*ontology) + "/traces"
			if enc := q.Encode(); enc != "" {
				p += "?" + enc
			}
			raw, err := callAgent(http.MethodGet, p, nil)
			if err != nil {
				return err
			}
			if *asJSON {
				_, _ = stdout.Write(raw)
				return nil
			}
			var resp struct {
				Ontology string `json:"ontology"`
				Traces   []struct {
					ID              string  `json:"id"`
					Kind            string  `json:"kind"`
					FunctionName    string  `json:"functionName"`
					AgentType       string  `json:"agentType"`
					Model           string  `json:"model"`
					Status          string  `json:"status"`
					TotalDurationMS int64   `json:"totalDurationMs"`
					InputTokens     int64   `json:"inputTokens"`
					OutputTokens    int64   `json:"outputTokens"`
					CostCNY         float64 `json:"costCny"`
				} `json:"traces"`
			}
			_ = json.Unmarshal(raw, &resp)
			fmt.Fprintf(stdout, "Ontology %s — %d Execution Trace(s)\n", resp.Ontology, len(resp.Traces))
			for _, tr := range resp.Traces {
				target := tr.FunctionName
				if target == "" {
					target = tr.AgentType
				}
				fmt.Fprintf(stdout, "  %-22s %-14s %-22s %-18s %-10s %dms tok=%d/%d ¥%.4f\n",
					tr.ID, tr.Kind, target, tr.Model, tr.Status, tr.TotalDurationMS, tr.InputTokens, tr.OutputTokens, tr.CostCNY)
			}
			return nil
		},
	}
	listCmd.Flags().StringVar(&kind, "kind", "", "filter kind: AGENT_TURN|AIP_LOGIC|WORKFLOW_STEP")
	listCmd.Flags().StringVar(&sessionID, "session", "", "filter by session or workflow run ID")
	listCmd.Flags().StringVar(&statusFilter, "status", "", "filter status: SUCCEEDED|FAILED|ABORTED")
	listCmd.Flags().IntVar(&limit, "limit", 30, "maximum traces to list")
	tracesCmd.AddCommand(listCmd)

	tracesCmd.AddCommand(&cobra.Command{
		Use:   "get <traceId>",
		Short: "Inspect one execution trace and its ordered waterfall spans",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			p := "/api/v1/ontologies/" + url.PathEscape(*ontology) + "/traces/" + url.PathEscape(args[0])
			raw, err := callAgent(http.MethodGet, p, nil)
			if err != nil {
				return err
			}
			if *asJSON {
				_, _ = stdout.Write(raw)
				return nil
			}
			var detail struct {
				Trace struct {
					ID              string  `json:"id"`
					Kind            string  `json:"kind"`
					Model           string  `json:"model"`
					PromptVersion   string  `json:"promptVersion"`
					Status          string  `json:"status"`
					TotalDurationMS int64   `json:"totalDurationMs"`
					CostCNY         float64 `json:"costCny"`
				} `json:"trace"`
				Spans []struct {
					Seq          int    `json:"seq"`
					SpanKind     string `json:"spanKind"`
					Name         string `json:"name"`
					Status       string `json:"status"`
					DurationMS   int64  `json:"durationMs"`
					InputTokens  int64  `json:"inputTokens"`
					OutputTokens int64  `json:"outputTokens"`
				} `json:"spans"`
			}
			_ = json.Unmarshal(raw, &detail)
			fmt.Fprintf(stdout, "Trace %s (%s) status=%s model=%s prompt=%s duration=%dms cost=¥%.4f\n",
				detail.Trace.ID, detail.Trace.Kind, detail.Trace.Status, detail.Trace.Model, detail.Trace.PromptVersion, detail.Trace.TotalDurationMS, detail.Trace.CostCNY)
			for _, sp := range detail.Spans {
				fmt.Fprintf(stdout, "  #%02d %-18s %-28s %-10s %dms tok=%d/%d\n",
					sp.Seq, sp.SpanKind, sp.Name, sp.Status, sp.DurationMS, sp.InputTokens, sp.OutputTokens)
			}
			return nil
		},
	})

	var promptVerID, model, providerMode string
	replayCmd := &cobra.Command{
		Use:   "replay <traceId>",
		Short: "Replay an execution trace in read-only sandbox mode with a candidate prompt version or model",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			body := map[string]any{
				"promptVersionId": strings.TrimSpace(promptVerID),
				"model":           strings.TrimSpace(model),
				"providerMode":    strings.TrimSpace(providerMode),
			}
			p := "/api/v1/ontologies/" + url.PathEscape(*ontology) + "/traces/" + url.PathEscape(args[0]) + "/replay"
			raw, err := callAgent(http.MethodPost, p, body)
			if err != nil {
				return err
			}
			if *asJSON {
				_, _ = stdout.Write(raw)
				return nil
			}
			var res struct {
				TraceID              string  `json:"traceId"`
				BaselineModel        string  `json:"baselineModel"`
				CandidateModel       string  `json:"candidateModel"`
				TotalTokenDelta      int64   `json:"totalTokenDelta"`
				TotalDurationDeltaMS int64   `json:"totalDurationDeltaMs"`
				TotalCostDeltaCNY    float64 `json:"totalCostDeltaCny"`
				OutputUnifiedDiff    string  `json:"outputUnifiedDiff"`
			}
			_ = json.Unmarshal(raw, &res)
			fmt.Fprintf(stdout, "Replay %s (%s -> %s) tokenDelta=%+d durationDelta=%+dms costDelta=%+.4f CNY\n",
				res.TraceID, res.BaselineModel, res.CandidateModel, res.TotalTokenDelta, res.TotalDurationDeltaMS, res.TotalCostDeltaCNY)
			if strings.TrimSpace(res.OutputUnifiedDiff) != "" {
				fmt.Fprintln(stdout, res.OutputUnifiedDiff)
			}
			return nil
		},
	}
	replayCmd.Flags().StringVar(&promptVerID, "prompt-version", "", "optional candidate promptVersionId")
	replayCmd.Flags().StringVar(&model, "model", "", "optional candidate model name")
	replayCmd.Flags().StringVar(&providerMode, "provider-mode", "live", "execution mode: live (default) or replay")
	tracesCmd.AddCommand(replayCmd)

	_ = stderr
	agentCmd.AddCommand(tracesCmd)
}

func newBranchCopilotCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var promptText, providerMode, model, outPatch string
	cmd := &cobra.Command{
		Use:   "copilot <branch>",
		Short: "Propose compiled, self-repaired YAML patches on a draft branch (never auto-saves or targets main)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			if strings.TrimSpace(promptText) == "" {
				fmt.Fprintln(stderr, "--prompt is required")
				return errFailed
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.url(args[0], "copilot", "propose"), map[string]any{
				"prompt":       strings.TrimSpace(promptText),
				"providerMode": strings.TrimSpace(providerMode),
				"model":        strings.TrimSpace(model),
			})
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "copilot", status, raw, c.format)
			}
			if outPatch != "" {
				var parsed struct {
					UnifiedDiff string `json:"unifiedDiff"`
				}
				_ = json.Unmarshal(raw, &parsed)
				if err := os.WriteFile(outPatch, []byte(parsed.UnifiedDiff), 0o600); err != nil {
					return err
				}
			}
			if c.format == "json" {
				var pretty bytes.Buffer
				if json.Indent(&pretty, raw, "", "  ") == nil {
					_, _ = stdout.Write(pretty.Bytes())
					_, _ = stdout.Write([]byte("\n"))
					return nil
				}
				_, _ = stdout.Write(raw)
				return nil
			}
			var res struct {
				Branch       string   `json:"branch"`
				Valid        bool     `json:"valid"`
				Attempts     int      `json:"attempts"`
				Model        string   `json:"model"`
				Summary      string   `json:"summary"`
				ChangedFiles []string `json:"changedFiles"`
				UnifiedDiff  string   `json:"unifiedDiff"`
			}
			_ = json.Unmarshal(raw, &res)
			fmt.Fprintf(stdout, "Copilot proposal for draft branch %s: valid=%v attempts=%d model=%s changed=%d file(s)\n",
				res.Branch, res.Valid, res.Attempts, res.Model, len(res.ChangedFiles))
			if res.Summary != "" {
				fmt.Fprintf(stdout, "  summary: %s\n", res.Summary)
			}
			if strings.TrimSpace(res.UnifiedDiff) != "" {
				fmt.Fprintln(stdout, res.UnifiedDiff)
			}
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&promptText, "prompt", "", "natural language modeling intent")
	cmd.Flags().StringVar(&providerMode, "provider-mode", "live", "execution mode: live (default) or replay")
	cmd.Flags().StringVar(&model, "model", "", "optional target LLM model")
	cmd.Flags().StringVar(&outPatch, "out-patch", "", "optional file path to write the unified diff patch")
	return cmd
}
