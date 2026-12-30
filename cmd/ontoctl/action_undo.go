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
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/tenant"
)

func newActionCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "action",
		Short: "Operate on ontology action runs and bulk jobs (undo, job)",
	}
	cmd.AddCommand(newActionUndoCmd(stdout, stderr), newActionJobCmd(stdout, stderr))
	return cmd
}

func newActionUndoCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		actionURL     string
		reason        string
		force         bool
		skipWriteback bool
		actor         string
		groups        string
		orgID         string
		asJSON        bool
		timeout       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "undo <ontology> <actionRid>",
		Short: "Undo a committed action run with strict conflict verification",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			ont, rid := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
			payload, _ := json.Marshal(map[string]any{
				"reason":        strings.TrimSpace(reason),
				"force":         force,
				"skipWriteback": skipWriteback,
			})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actionRuns/%s/undo",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(rid))
			respBytes, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var res action.UndoResult
			_ = json.Unmarshal(respBytes, &res)
			fmt.Fprintf(stdout, "undone %s -> compensating run %s (status=%s, compensatedWritebacks=%d)\n",
				res.RevertedActionRID, res.UndoActionRID, res.Status, len(res.CompensatedWritebacks))
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&reason, "reason", "", "optional audit reason for the undo operation")
	cmd.Flags().BoolVar(&force, "force", false, "admin-only: bypass optimistic version conflict checks")
	cmd.Flags().BoolVar(&skipWriteback, "skip-writeback", false, "admin-only: skip compensating writeback when webhook has no compensate block")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func callServiceJSON(ctx context.Context, timeout time.Duration, method, endpoint string, body []byte, actor, groups, orgID string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(cctx, method, endpoint, rdr)
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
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
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}
