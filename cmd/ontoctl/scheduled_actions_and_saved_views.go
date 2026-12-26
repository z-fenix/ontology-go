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
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func newScheduledActionsCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scheduled-actions",
		Short: "Inspect and cancel deferred scheduled actions",
	}
	cmd.AddCommand(
		newScheduledActionsListCmd(stdout),
		newScheduledActionsCancelCmd(stdout, stderr),
	)
	return cmd
}

func newScheduledActionsListCmd(stdout io.Writer) *cobra.Command {
	var actionURL, ontology, status, actor, orgID string
	var limit int
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List deferred scheduled actions for an ontology",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(actionURL) == "" || strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--action-url and --ontology are required")
			}
			q := url.Values{}
			if strings.TrimSpace(status) != "" {
				q.Set("status", strings.TrimSpace(status))
			}
			if limit > 0 {
				q.Set("limit", fmt.Sprintf("%d", limit))
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/scheduled-actions", strings.TrimRight(actionURL, "/"), url.PathEscape(ontology))
			if encoded := q.Encode(); encoded != "" {
				endpoint += "?" + encoded
			}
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
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("list scheduled-actions failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ScheduledActions []struct {
					ID          string `json:"id"`
					ActionType  string `json:"actionType"`
					Status      string `json:"status"`
					ScheduledAt string `json:"scheduledAt"`
					ActorID     string `json:"actorId"`
				} `json:"scheduledActions"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return fmt.Errorf("list scheduled-actions: unreadable answer: %w", err)
			}
			for _, it := range out.ScheduledActions {
				fmt.Fprintf(stdout, "%-24s %-22s %-18s %-26s actor=%s\n",
					it.ID, it.ActionType, it.Status, it.ScheduledAt, it.ActorID)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", envOr("ONTO_ACTION_URL", "http://127.0.0.1:8081"), "action-service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&status, "status", "", "optional status filter (PENDING_APPROVAL|SCHEDULED|EXECUTING|COMMITTED|CANCELLED|FAILED_CONFLICT|FAILED)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows to return")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newScheduledActionsCancelCmd(stdout, _ io.Writer) *cobra.Command {
	var actionURL, ontology, reason, actor, orgID string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "cancel <scheduledActionId>",
		Short: "Cancel a pending or scheduled deferred action before execution",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" || strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--action-url and --ontology are required")
			}
			id := strings.TrimSpace(args[0])
			body, _ := json.Marshal(map[string]any{"reason": strings.TrimSpace(reason)})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/scheduled-actions/%s/cancel",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ontology), url.PathEscape(id))
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("cancel scheduled-action failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", envOr("ONTO_ACTION_URL", "http://127.0.0.1:8081"), "action-service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&reason, "reason", "", "cancellation reason recorded in audit log")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newSavedViewsCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "saved-views",
		Short: "List and export zero-cache Workshop saved views",
	}
	cmd.AddCommand(
		newSavedViewsListCmd(stdout),
		newSavedViewsExportCmd(stdout, stderr),
	)
	return cmd
}

func newSavedViewsListCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, appName, pageID, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List zero-cache Workshop saved views visible to the caller",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(queryURL) == "" || strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--query-url and --ontology are required")
			}
			q := url.Values{}
			if strings.TrimSpace(appName) != "" {
				q.Set("appName", strings.TrimSpace(appName))
			}
			if strings.TrimSpace(pageID) != "" {
				q.Set("pageId", strings.TrimSpace(pageID))
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/workshopSavedViews", strings.TrimRight(queryURL, "/"), url.PathEscape(ontology))
			if encoded := q.Encode(); encoded != "" {
				endpoint += "?" + encoded
			}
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
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("list saved-views failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Data []struct {
					ViewID     string `json:"viewId"`
					AppName    string `json:"appName"`
					PageID     string `json:"pageId"`
					Name       string `json:"name"`
					Visibility string `json:"visibility"`
					IsDefault  bool   `json:"isDefault"`
				} `json:"data"`
			}
			_ = json.Unmarshal(raw, &out)
			for _, v := range out.Data {
				defMark := ""
				if v.IsDefault {
					defMark = " [default]"
				}
				fmt.Fprintf(stdout, "%-28s %-20s %-12s %-8s %s%s\n",
					v.ViewID, v.AppName, v.PageID, v.Visibility, v.Name, defMark)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOr("ONTO_QUERY_URL", "http://127.0.0.1:8082"), "query-service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&appName, "app", "", "optional WorkshopApp apiName filter")
	cmd.Flags().StringVar(&pageID, "page", "", "optional WorkshopPage id filter")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newSavedViewsExportCmd(stdout, stderr io.Writer) *cobra.Command {
	var queryURL, ontology, outPath, actor, orgID string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "export <viewId>",
		Short: "Export a declarative zero-cache Workshop saved view definition as JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" || strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--query-url and --ontology are required")
			}
			viewID := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/workshopSavedViews/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(ontology), url.PathEscape(viewID))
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
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("export saved-view failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, raw, "", "  "); err != nil {
				pretty.Write(bytes.TrimSpace(raw))
			}
			pretty.WriteByte('\n')
			if outPath == "" || outPath == "-" {
				_, err = stdout.Write(pretty.Bytes())
				return err
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(outPath, pretty.Bytes(), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(stderr, "exported saved view %s to %s\n", viewID, outPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOr("ONTO_QUERY_URL", "http://127.0.0.1:8082"), "query-service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "output JSON file (default stdout)")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}
