package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/query"
)

func newReportCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Manage scheduled watermarked Live Report subscriptions and personal PDF snapshots",
	}
	cmd.AddCommand(
		newReportSubscriptionCmd(stdout, stderr),
		newReportSnapshotCmd(stdout, stderr),
	)
	return cmd
}

func newReportSubscriptionCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "subscription",
		Short: "Create, list, trigger, and delete scheduled Live Report subscriptions",
	}
	cmd.AddCommand(
		newReportSubListCmd(stdout),
		newReportSubCreateCmd(stdout),
		newReportSubRunCmd(stdout),
		newReportSubDeleteCmd(stdout),
	)
	_ = stderr
	return cmd
}

func newReportSubListCmd(stdout io.Writer) *cobra.Command {
	var queryURL, actor, groups, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list <ontology> <reportId>",
		Short: "List scheduled subscriptions for a Live Report",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/%s/subscriptions",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(raw, '\n'))
				return err
			}
			var out struct {
				Data []query.LiveReportSubscription `json:"data"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tCRON\tTZ\tENABLED\tDIRECT_PDF\tNEXT_RUN")
			for _, sub := range out.Data {
				next := "-"
				if sub.NextRunAt != nil {
					next = sub.NextRunAt.Format(time.RFC3339)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%v\t%s\n",
					sub.ID, sub.Name, sub.CronExpr, sub.Timezone, sub.Enabled, sub.AttachPDFOnDirectEmail, next)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "query-service base URL (default $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "dev actor header")
	cmd.Flags().StringVar(&groups, "groups", os.Getenv("ONTO_GROUPS"), "dev groups header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newReportSubCreateCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL, actor, groups, orgID string
		name, cronExpr, timezone       string
		usersCSV, groupsCSV, chCSV     string
		attachPDF                      bool
		ttlHours                       int
		asJSON                         bool
		timeout                        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create <ontology> <reportId>",
		Short: "Create a scheduled per-recipient watermarked Live Report subscription",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			req := query.CreateLiveReportSubscriptionRequest{
				Name:                   name,
				CronExpr:               cronExpr,
				Timezone:               timezone,
				RecipientUsers:         splitCSVTrim(usersCSV),
				RecipientGroups:        splitCSVTrim(groupsCSV),
				ChannelIDs:             splitCSVTrim(chCSV),
				AttachPDFOnDirectEmail: attachPDF,
				SnapshotTTLHours:       ttlHours,
			}
			bodyBytes, err := json.Marshal(req)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/%s/subscriptions",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, bodyBytes, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(raw, '\n'))
				return err
			}
			var sub query.LiveReportSubscription
			if err := json.Unmarshal(raw, &sub); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "created subscription %s (%s · %s %s)\n", sub.ID, sub.Name, sub.CronExpr, sub.Timezone)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "query-service base URL (default $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&name, "name", "", "subscription name")
	cmd.Flags().StringVar(&cronExpr, "cron", "0 8 * * 1", "5-field standard cron expression")
	cmd.Flags().StringVar(&timezone, "timezone", "UTC", "IANA timezone")
	cmd.Flags().StringVar(&usersCSV, "users", "", "comma-separated recipient usernames")
	cmd.Flags().StringVar(&groupsCSV, "recipient-groups", "", "comma-separated recipient IAM group names")
	cmd.Flags().StringVar(&chCSV, "channels", "", "comma-separated notification channel IDs")
	cmd.Flags().BoolVar(&attachPDF, "attach-pdf-on-direct-email", false, "attach personal watermarked PDF on 1-to-1 SMTP emails")
	cmd.Flags().IntVar(&ttlHours, "ttl-hours", 168, "snapshot retention TTL in hours")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "dev actor header")
	cmd.Flags().StringVar(&groups, "groups", os.Getenv("ONTO_GROUPS"), "dev groups header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newReportSubRunCmd(stdout io.Writer) *cobra.Command {
	var queryURL, actor, groups, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "run <ontology> <reportId> <subscriptionId>",
		Short: "Manually trigger immediate per-recipient watermarked snapshot dispatch",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/%s/subscriptions/%s/run",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]), url.PathEscape(args[2]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, []byte("{}"), actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(raw, '\n'))
				return err
			}
			var res query.ReportSubscriptionRunResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "dispatched %s: recipients=%d snapshots=%d skippedUnauthorized=%d groupNotices=%d\n",
				res.SubscriptionID, res.RecipientsResolved, res.SnapshotsCreated, res.SkippedUnauthorized, res.GroupNoticesQueued)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "query-service base URL (default $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "dev actor header")
	cmd.Flags().StringVar(&groups, "groups", os.Getenv("ONTO_GROUPS"), "dev groups header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "request timeout")
	return cmd
}

func newReportSubDeleteCmd(stdout io.Writer) *cobra.Command {
	var queryURL, actor, groups, orgID string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "delete <ontology> <reportId> <subscriptionId>",
		Short: "Delete a scheduled Live Report subscription",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/%s/subscriptions/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]), url.PathEscape(args[2]))
			if _, err := callServiceJSON(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, groups, orgID); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "deleted subscription %s\n", args[2])
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "query-service base URL (default $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "dev actor header")
	cmd.Flags().StringVar(&groups, "groups", os.Getenv("ONTO_GROUPS"), "dev groups header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newReportSnapshotCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "List and download recipient-bound watermarked Live Report PDF snapshots",
	}
	cmd.AddCommand(
		newReportSnapListCmd(stdout),
		newReportSnapDownloadCmd(stdout),
	)
	_ = stderr
	return cmd
}

func newReportSnapListCmd(stdout io.Writer) *cobra.Command {
	var queryURL, actor, groups, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list <ontology> <reportId>",
		Short: "List unexpired personal watermarked PDF snapshots for a Live Report",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/%s/snapshots",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(raw, '\n'))
				return err
			}
			var out struct {
				Data []query.LiveReportSnapshot `json:"data"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SNAPSHOT_ID\tRECIPIENT\tBYTES\tRENDERED_AT\tEXPIRES_AT\tSHA256")
			for _, sn := range out.Data {
				shaShort := sn.SHA256
				if len(shaShort) > 12 {
					shaShort = shaShort[:12]
				}
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n",
					sn.ID, sn.RecipientID, sn.SizeBytes, sn.RenderedAt.Format(time.RFC3339), sn.ExpiresAt.Format(time.RFC3339), shaShort)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "query-service base URL (default $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "dev actor header")
	cmd.Flags().StringVar(&groups, "groups", os.Getenv("ONTO_GROUPS"), "dev groups header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func newReportSnapDownloadCmd(stdout io.Writer) *cobra.Command {
	var queryURL, outFile, actor, groups, orgID string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "download <ontology> <snapshotId>",
		Short: "Download a recipient-bound watermarked PDF snapshot",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/snapshots/%s/download",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, endpoint, nil)
			if err != nil {
				return err
			}
			if tok := strings.TrimSpace(os.Getenv("ONTO_TOKEN")); tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			if actor != "" {
				req.Header.Set("X-Actor", actor)
			}
			if groups != "" {
				req.Header.Set("X-Actor-Groups", groups)
			}
			if orgID != "" {
				req.Header.Set("X-Org-ID", orgID)
			}
			cli := &http.Client{Timeout: timeout}
			resp, err := cli.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			if resp.StatusCode >= 300 {
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			if outFile == "" {
				outFile = args[1] + ".pdf"
			}
			if err := os.WriteFile(outFile, body, 0o600); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "downloaded %s (%d bytes · sha256=%s)\n", outFile, len(body), resp.Header.Get(query.HeaderReportSHA256))
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "query-service base URL (default $ONTO_QUERY_URL)")
	cmd.Flags().StringVarP(&outFile, "out", "o", "", "output PDF file path")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "dev actor header")
	cmd.Flags().StringVar(&groups, "groups", os.Getenv("ONTO_GROUPS"), "dev groups header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func splitCSVTrim(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}
