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
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/tenant"
)

func newActionJobCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "job",
		Short: "Submit and monitor asynchronous bulk action jobs (/actionJobs)",
	}
	cmd.AddCommand(
		newActionJobSubmitCmd(stdout, stderr),
		newActionJobListCmd(stdout, stderr),
		newActionJobStatusCmd(stdout, stderr),
		newActionJobErrorsCmd(stdout, stderr),
		newActionJobCancelCmd(stdout, stderr),
	)
	return cmd
}

func newActionJobSubmitCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		filePath  string
		itemsJSON string
		actor     string
		groups    string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "submit <ontology> <actionType>",
		Short: "Submit an asynchronous bulk action job (up to 10,000 items)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			var rawItems []byte
			switch {
			case strings.TrimSpace(filePath) != "":
				b, err := os.ReadFile(strings.TrimSpace(filePath))
				if err != nil {
					return fmt.Errorf("read --file: %w", err)
				}
				rawItems = b
			case strings.TrimSpace(itemsJSON) != "":
				rawItems = []byte(itemsJSON)
			default:
				return fmt.Errorf("either --file or --items JSON array is required")
			}
			var items []map[string]any
			if err := json.Unmarshal(rawItems, &items); err != nil {
				return fmt.Errorf("items must be a JSON array of parameter objects: %w", err)
			}
			ont, actionType := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
			payload, _ := json.Marshal(map[string]any{
				"items": items,
			})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/%s/jobs",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(actionType))
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var job action.ActionJob
			_ = json.Unmarshal(respBytes, &job)
			fmt.Fprintf(stdout, "submitted job %s (%s) status=%s total=%d\n", job.ID, job.ActionType, job.Status, job.TotalItems)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&filePath, "file", "", "path to JSON file containing an array of action parameter objects")
	cmd.Flags().StringVar(&itemsJSON, "items", "", "inline JSON array of action parameter objects")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newActionJobListCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		status    string
		limit     int
		actor     string
		groups    string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list <ontology>",
		Short: "List asynchronous bulk action jobs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			ont := strings.TrimSpace(args[0])
			q := url.Values{}
			if strings.TrimSpace(status) != "" {
				q.Set("status", strings.TrimSpace(status))
			}
			if limit > 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actionJobs",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont))
			if qs := q.Encode(); qs != "" {
				endpoint += "?" + qs
			}
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var resp struct {
				Jobs []action.ActionJob `json:"jobs"`
			}
			_ = json.Unmarshal(respBytes, &resp)
			for _, j := range resp.Jobs {
				fmt.Fprintf(stdout, "%s\t%s\t%s\t%d/%d (ok=%d fail=%d)\n",
					j.ID, j.ActionType, j.Status, j.ProcessedItems, j.TotalItems, j.SucceededItems, j.FailedItems)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&status, "status", "", "filter by status (QUEUED|RUNNING|SUCCEEDED|PARTIAL_FAILED|FAILED|CANCELLED)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum number of jobs to return")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newActionJobStatusCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		actor     string
		groups    string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "status <ontology> <jobId>",
		Short: "Inspect progress and counters of one bulk action job",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			ont, jobID := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actionJobs/%s",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(jobID))
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var j action.ActionJob
			_ = json.Unmarshal(respBytes, &j)
			fmt.Fprintf(stdout, "%s\t%s\tstatus=%s\tprocessed=%d/%d\tsucceeded=%d\tfailed=%d\tmode=%s\n",
				j.ID, j.ActionType, j.Status, j.ProcessedItems, j.TotalItems, j.SucceededItems, j.FailedItems, j.Mode)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newActionJobErrorsCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		outPath   string
		actor     string
		groups    string
		orgID     string
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "errors <ontology> <jobId>",
		Short: "Download row-level errors CSV for an async bulk action job",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			ont, jobID := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actionJobs/%s/errors.csv",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(jobID))
			raw, err := callServiceRaw(cmd.Context(), timeout, http.MethodGet, endpoint, "text/csv", actor, groups, orgID)
			if err != nil {
				return err
			}
			if strings.TrimSpace(outPath) != "" {
				if err := os.WriteFile(strings.TrimSpace(outPath), raw, 0o600); err != nil {
					return err
				}
				fmt.Fprintf(stdout, "wrote %d bytes to %s\n", len(raw), strings.TrimSpace(outPath))
				return nil
			}
			_, err = stdout.Write(raw)
			return err
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&outPath, "out", "", "optional file path to save errors.csv")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newActionJobCancelCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		actor     string
		groups    string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "cancel <ontology> <jobId>",
		Short: "Cancel a queued or running asynchronous bulk action job",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			ont, jobID := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actionJobs/%s/cancel",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(jobID))
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, []byte("{}"), actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var j action.ActionJob
			_ = json.Unmarshal(respBytes, &j)
			fmt.Fprintf(stdout, "cancelled job %s status=%s processed=%d/%d\n", j.ID, j.Status, j.ProcessedItems, j.TotalItems)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newWritebackCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "writeback",
		Short: "Reconcile external writeback drift and inspect drift reports",
	}
	cmd.AddCommand(
		newWritebackReconcileCmd(stdout, stderr),
		newWritebackDriftReportsCmd(stdout, stderr),
	)
	return cmd
}

func newWritebackReconcileCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL  string
		pksRaw  string
		limit   int
		actor   string
		groups  string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "reconcile <ontology> <sink>",
		Short: "Reconcile external writeback sink state against ontology objects",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			ont, sink := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
			body := map[string]any{}
			if strings.TrimSpace(pksRaw) != "" {
				var pks []string
				for _, p := range strings.Split(pksRaw, ",") {
					if t := strings.TrimSpace(p); t != "" {
						pks = append(pks, t)
					}
				}
				if len(pks) > 0 {
					body["pks"] = pks
				}
			}
			if limit > 0 {
				body["limit"] = limit
			}
			payload, _ := json.Marshal(body)
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/writeback/sinks/%s/reconcile",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(sink))
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var r struct {
				ID                   string `json:"id"`
				SinkName             string `json:"sinkName"`
				Status               string `json:"status"`
				CheckedCount         int    `json:"checkedCount"`
				MatchedCount         int    `json:"matchedCount"`
				DriftedCount         int    `json:"driftedCount"`
				MissingExternalCount int    `json:"missingExternalCount"`
			}
			_ = json.Unmarshal(respBytes, &r)
			fmt.Fprintf(stdout, "reconcile %s sink=%s status=%s checked=%d matched=%d drifted=%d missingExternal=%d\n",
				r.ID, r.SinkName, r.Status, r.CheckedCount, r.MatchedCount, r.DriftedCount, r.MissingExternalCount)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&pksRaw, "pks", "", "optional comma-separated list of object primary keys to reconcile")
	cmd.Flags().IntVar(&limit, "limit", 0, "maximum number of objects to scan")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "HTTP request timeout")
	return cmd
}

func newWritebackDriftReportsCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL  string
		sink    string
		limit   int
		actor   string
		groups  string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "drift-reports <ontology>",
		Short: "List historical writeback drift reconciliation reports",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			ont := strings.TrimSpace(args[0])
			q := url.Values{}
			if strings.TrimSpace(sink) != "" {
				q.Set("sink", strings.TrimSpace(sink))
			}
			if limit > 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/writeback/drift-reports",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont))
			if qs := q.Encode(); qs != "" {
				endpoint += "?" + qs
			}
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var resp struct {
				Reports []struct {
					ID                   string `json:"id"`
					SinkName             string `json:"sinkName"`
					Status               string `json:"status"`
					CheckedCount         int    `json:"checkedCount"`
					MatchedCount         int    `json:"matchedCount"`
					DriftedCount         int    `json:"driftedCount"`
					MissingExternalCount int    `json:"missingExternalCount"`
				} `json:"reports"`
			}
			_ = json.Unmarshal(respBytes, &resp)
			for _, r := range resp.Reports {
				fmt.Fprintf(stdout, "%s\t%s\t%s\tchecked=%d\tmatched=%d\tdrifted=%d\tmissingExternal=%d\n",
					r.ID, r.SinkName, r.Status, r.CheckedCount, r.MatchedCount, r.DriftedCount, r.MissingExternalCount)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&sink, "sink", "", "filter by sink name")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum number of reports to return")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func callServiceRaw(ctx context.Context, timeout time.Duration, method, endpoint, accept, actor, groups, orgID string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, method, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	if strings.TrimSpace(groups) != "" {
		req.Header.Set("X-Actor-Groups", strings.TrimSpace(groups))
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}
