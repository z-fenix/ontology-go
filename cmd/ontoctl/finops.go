package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/tenant"
)

func newFinOpsCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "finops",
		Short: "Inspect unified tenant FinOps resource usage, cost attribution, and proactive budgets",
	}
	cmd.AddCommand(newFinOpsSummaryCmd(stdout, stderr))
	cmd.AddCommand(newFinOpsBudgetCmd(stdout, stderr))
	return cmd
}

func newFinOpsSummaryCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL     string
		ontology   string
		windowDays int
		actor      string
		orgID      string
		format     string
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "summary",
		Short: "Display unified FinOps usage & cost attribution across API, AI, pipelines, functions, and storage",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				omsURL = os.Getenv("ONTO_OMS_URL")
			}
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms (or ONTO_OMS_URL) is required")
			}
			if windowDays < 1 || windowDays > 365 {
				return fmt.Errorf("--window-days must be between 1 and 365")
			}
			if format != "table" && format != "text" && format != "json" {
				return fmt.Errorf("unsupported format %q (want table|text|json)", format)
			}

			q := url.Values{}
			q.Set("windowDays", strconv.Itoa(windowDays))
			if strings.TrimSpace(ontology) != "" {
				q.Set("ontology", strings.TrimSpace(ontology))
			}
			endpoint := fmt.Sprintf("%s/api/v1/finops/summary?%s", strings.TrimRight(omsURL, "/"), q.Encode())

			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return err
			}
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("finops request failed: %w", err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			if err != nil {
				return err
			}
			if resp.StatusCode != http.StatusOK {
				return rejected(stderr, "finops summary", resp.StatusCode, raw, format)
			}

			var summary oms.FinOpsSummaryResponse
			if err := json.Unmarshal(raw, &summary); err != nil {
				return fmt.Errorf("decode finops response: %w", err)
			}
			if format == "json" {
				return writeJSON(stdout, summary)
			}

			fmt.Fprintf(stdout, "FinOps Summary (org=%s, window=%dd since %s)\n", summary.OrgID, summary.WindowDays, summary.Since)
			t := summary.Totals
			fmt.Fprintf(stdout, "  API Calls:      %d (reads=%d writes=%d errors=%d consumers=%d)\n",
				t.APICalls, t.APIReads, t.APIWrites, t.APIErrors, t.ActiveConsumers)
			fmt.Fprintf(stdout, "  AI / LLM:       %d req(s), %d tokens (in=%d out=%d cache=%d), ¥%.4f CNY\n",
				t.AIRequests, t.AITotalTokens, t.AIInputTokens, t.AIOutputTokens, t.AICacheReadTokens, t.AICostCNY)
			fmt.Fprintf(stdout, "  Pipelines/Sync: %d pipeline run(s) (%d ms, %d out rows), %d sync run(s) (%d rows)\n",
				t.PipelineRuns, t.PipelineDurationMs, t.PipelineOutputRows, t.SyncRuns, t.SyncRows)
			fmt.Fprintf(stdout, "  Functions:      %d call(s), %d/%d active runtimes\n",
				t.FunctionCalls, t.ActiveRuntimes, t.TotalRuntimes)
			fmt.Fprintf(stdout, "  Storage:        %s across %d object table(s), %d Iceberg dataset(s)\n",
				formatFinOpsBytes(t.StorageBytes), t.ObjectTableCount, t.DatasetCount)

			if len(summary.ByOntology) > 0 {
				fmt.Fprintln(stdout, "\nBy Ontology:")
				tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ONTOLOGY\tAPI CALLS\tAI TOKENS\tAI COST (CNY)\tPIPELINES\tSYNC ROWS\tSTORAGE")
				for _, o := range summary.ByOntology {
					fmt.Fprintf(tw, "%s\t%d\t%d\t%.4f\t%d\t%d\t%s\n",
						o.Ontology, o.APICalls, o.AITotalTokens, o.AICostCNY, o.PipelineRuns, o.SyncRows, formatFinOpsBytes(o.StorageBytes))
				}
				_ = tw.Flush()
			}
			if len(summary.ByConsumer) > 0 {
				fmt.Fprintln(stdout, "\nBy Consumer (X-Onto-Client):")
				tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "CONSUMER\tCALLS\tREADS\tWRITES\tERRORS\tSHARE\tONTOLOGIES")
				for _, c := range summary.ByConsumer {
					fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%.2f%%\t%s\n",
						c.ConsumerID, c.TotalCalls, c.ReadCount, c.WriteCount, c.ErrorCount, c.SharePercent, strings.Join(c.Ontologies, ","))
				}
				_ = tw.Flush()
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", "", "optional ontology apiName filter")
	cmd.Flags().IntVar(&windowDays, "window-days", 30, "lookback window in days (1..365)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor; default $ONTO_ACTOR)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|text|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func formatFinOpsBytes(b int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GiB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.2f MiB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.2f KiB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func newFinOpsBudgetCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "budget",
		Short: "Manage proactive FinOps budget guardrails, temporary overrides, alerts, and evaluations",
	}
	cmd.AddCommand(
		newFinOpsBudgetListCmd(stdout, stderr),
		newFinOpsBudgetUpsertCmd(stdout, stderr),
		newFinOpsBudgetOverrideCmd(stdout, stderr),
		newFinOpsBudgetDeleteCmd(stdout, stderr),
		newFinOpsBudgetAlertsCmd(stdout, stderr),
		newFinOpsBudgetEvaluateCmd(stdout, stderr),
	)
	return cmd
}

func finOpsRequest(ctx context.Context, method, omsURL, path, orgID, actor string, body any) (int, []byte, error) {
	if strings.TrimSpace(omsURL) == "" {
		omsURL = os.Getenv("ONTO_OMS_URL")
	}
	if strings.TrimSpace(omsURL) == "" {
		return 0, nil, fmt.Errorf("--oms (or ONTO_OMS_URL) is required")
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	endpoint := strings.TrimRight(omsURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
	}
	if err := authorize(req, actor); err != nil {
		return 0, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, err
}

func newFinOpsBudgetListCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID, format string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tenant FinOps budget guardrails with live utilization",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			code, raw, err := finOpsRequest(ctx, http.MethodGet, omsURL, "/api/v1/finops/budgets", orgID, actor, nil)
			if err != nil {
				return err
			}
			if code != http.StatusOK {
				return rejected(stderr, "finops budget list", code, raw, format)
			}
			var out struct {
				Budgets []oms.FinOpsBudget `json:"budgets"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			if format == "json" {
				return writeJSON(stdout, out)
			}
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tSCOPE\tPERIOD\tMETRIC\tUSED/LIMIT\tRATIO\tMODE\tSTATUS")
			for _, b := range out.Budgets {
				fmt.Fprintf(tw, "%s\t%s\t%s:%s\t%s\t%s\t%.4g/%.4g\t%.1f%%\t%s\t%s\n",
					b.ID, b.Name, b.ScopeKind, b.ScopeID, b.Period, b.Metric,
					b.UsedValue, b.EffectiveLimit, b.UtilizationRatio*100, b.EnforcementMode, b.Status)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newFinOpsBudgetUpsertCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID, format string
	var name, scopeKind, scopeID, period, metric, mode string
	var limitValue float64
	var warnPercent int
	var enabled bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "upsert",
		Short: "Create or update a FinOps budget guardrail",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			body := map[string]any{
				"name":            name,
				"scopeKind":       scopeKind,
				"scopeId":         scopeID,
				"period":          period,
				"metric":          metric,
				"limitValue":      limitValue,
				"warnPercent":     warnPercent,
				"enforcementMode": mode,
				"enabled":         enabled,
			}
			code, raw, err := finOpsRequest(ctx, http.MethodPost, omsURL, "/api/v1/finops/budgets", orgID, actor, body)
			if err != nil {
				return err
			}
			if code >= 300 {
				return rejected(stderr, "finops budget upsert", code, raw, format)
			}
			if format == "json" {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Budget oms.FinOpsBudget `json:"budget"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Saved FinOps budget %s (%s %s:%s %s %s limit=%.4g mode=%s)\n",
				out.Budget.ID, out.Budget.Name, out.Budget.ScopeKind, out.Budget.ScopeID,
				out.Budget.Period, out.Budget.Metric, out.Budget.LimitValue, out.Budget.EnforcementMode)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "budget display name")
	cmd.Flags().StringVar(&scopeKind, "scope-kind", "ORGANIZATION", "ORGANIZATION|ONTOLOGY|AGENT_TYPE|PIPELINE")
	cmd.Flags().StringVar(&scopeID, "scope-id", "*", "scope identifier or *")
	cmd.Flags().StringVar(&period, "period", "DAILY", "DAILY|MONTHLY")
	cmd.Flags().StringVar(&metric, "metric", "AI_COST_CNY", "AI_COST_CNY|API_CALLS|PIPELINE_DURATION_MS|COMPUTE_SECONDS")
	cmd.Flags().Float64Var(&limitValue, "limit", 0, "budget limit value (> 0)")
	cmd.Flags().IntVar(&warnPercent, "warn-percent", 80, "warning threshold percentage (1..100)")
	cmd.Flags().StringVar(&mode, "mode", "WARN_ONLY", "WARN_ONLY|HARD_CAP")
	cmd.Flags().BoolVar(&enabled, "enabled", true, "whether budget is active")
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newFinOpsBudgetOverrideCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID, format, budgetID, justification string
	var overrideLimit float64
	var ttl time.Duration
	var clearOverride bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "override",
		Short: "Apply or clear a time-bounded temporary limit override on a FinOps budget",
		RunE: func(cmd *cobra.Command, args []string) error {
			if budgetID == "" && len(args) > 0 {
				budgetID = args[0]
			}
			if strings.TrimSpace(budgetID) == "" {
				return fmt.Errorf("--id (or positional budget id) is required")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			body := map[string]any{}
			if clearOverride {
				body["clearOverride"] = true
			} else {
				body["overrideLimitValue"] = overrideLimit
				body["overrideExpiresAt"] = time.Now().UTC().Add(ttl).Format(time.RFC3339)
				body["overrideJustification"] = justification
			}
			code, raw, err := finOpsRequest(ctx, http.MethodPut, omsURL, "/api/v1/finops/budgets/"+url.PathEscape(budgetID), orgID, actor, body)
			if err != nil {
				return err
			}
			if code >= 300 {
				return rejected(stderr, "finops budget override", code, raw, format)
			}
			if format == "json" {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Updated override on FinOps budget %s\n", budgetID)
			return nil
		},
	}
	cmd.Flags().StringVar(&budgetID, "id", "", "FinOps budget ID")
	cmd.Flags().Float64Var(&overrideLimit, "limit", 0, "temporary override limit value")
	cmd.Flags().DurationVar(&ttl, "ttl", 2*time.Hour, "temporary override duration (e.g. 2h)")
	cmd.Flags().StringVar(&justification, "justification", "", "mandatory justification (>= 8 chars)")
	cmd.Flags().BoolVar(&clearOverride, "clear", false, "clear any active override")
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newFinOpsBudgetDeleteCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID, format string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "delete <budget-id>",
		Short: "Delete a FinOps budget guardrail",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			code, raw, err := finOpsRequest(ctx, http.MethodDelete, omsURL, "/api/v1/finops/budgets/"+url.PathEscape(args[0]), orgID, actor, nil)
			if err != nil {
				return err
			}
			if code >= 300 {
				return rejected(stderr, "finops budget delete", code, raw, format)
			}
			if format == "json" {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Deleted FinOps budget %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newFinOpsBudgetAlertsCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID, format, budgetID string
	var limit int
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "alerts",
		Short: "List proactive FinOps budget warning and breach alerts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			q := url.Values{}
			if budgetID != "" {
				q.Set("budgetId", budgetID)
			}
			if limit > 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			p := "/api/v1/finops/budgets/alerts"
			if enc := q.Encode(); enc != "" {
				p += "?" + enc
			}
			code, raw, err := finOpsRequest(ctx, http.MethodGet, omsURL, p, orgID, actor, nil)
			if err != nil {
				return err
			}
			if code >= 300 {
				return rejected(stderr, "finops budget alerts", code, raw, format)
			}
			var out struct {
				Alerts []oms.FinOpsBudgetAlert `json:"alerts"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			if format == "json" {
				return writeJSON(stdout, out)
			}
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tBUDGET\tPERIOD\tSEVERITY\tUSED/LIMIT\tRATIO\tNOTIFIED_AT")
			for _, a := range out.Alerts {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.4g/%.4g\t%.1f%%\t%s\n",
					a.ID, a.BudgetName, a.PeriodKey, a.Severity, a.UsedValue, a.LimitValue, a.UtilizationRatio*100, a.NotifiedAt.Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&budgetID, "budget-id", "", "optional budget ID filter")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum alert rows")
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newFinOpsBudgetEvaluateCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID, format string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "evaluate",
		Short: "Trigger immediate FinOps budget threshold evaluation and alert dispatch",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			code, raw, err := finOpsRequest(ctx, http.MethodPost, omsURL, "/api/v1/finops/budgets/evaluate", orgID, actor, map[string]any{})
			if err != nil {
				return err
			}
			if code >= 300 {
				return rejected(stderr, "finops budget evaluate", code, raw, format)
			}
			var out oms.FinOpsEvaluateResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			if format == "json" {
				return writeJSON(stdout, out)
			}
			fmt.Fprintf(stdout, "Evaluated %d FinOps budget(s) for org %s: breached=%d warning=%d newAlerts=%d\n",
				out.Evaluated, out.OrgID, out.BreachedCount, out.WarningCount, out.NewAlerts)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor)")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}
