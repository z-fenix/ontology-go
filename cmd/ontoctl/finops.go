package main

import (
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
		Short: "Inspect unified tenant FinOps resource usage and cost attribution",
	}
	cmd.AddCommand(newFinOpsSummaryCmd(stdout, stderr))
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
