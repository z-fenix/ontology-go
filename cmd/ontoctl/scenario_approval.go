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
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func callActionAPI(ctx context.Context, timeout time.Duration, method, endpoint string, body []byte, actor, orgID string) ([]byte, error) {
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
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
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

func newScenarioCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scenario",
		Short: "Fork, share, rebase, compose, and parameter-sweep Copy-on-Write Scenarios",
	}
	cmd.AddCommand(
		newScenarioForkCmd(stdout, stderr),
		newScenarioRebaseCmd(stdout, stderr),
		newScenarioComposeCmd(stdout, stderr),
		newScenarioSweepCmd(stdout, stderr),
	)
	return cmd
}

func newScenarioForkCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL   string
		ontology    string
		name        string
		description string
		visibility  string
		actor       string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "fork <scenario-id>",
		Short: "Deep-copy an existing Scenario into a fresh child sandbox",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			body, _ := json.Marshal(map[string]any{
				"name":        name,
				"description": description,
				"visibility":  visibility,
			})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/scenarios/%s/fork",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ontology), url.PathEscape(args[0]))
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodPost, endpoint, body, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var meta struct {
				ScenarioID       string `json:"scenarioId"`
				Name             string `json:"name"`
				ParentScenarioID string `json:"parentScenarioId"`
				Status           string `json:"status"`
			}
			_ = json.Unmarshal(raw, &meta)
			fmt.Fprintf(stdout, "Forked scenario %s (parent=%s, status=%s, name=%q)\n",
				meta.ScenarioID, meta.ParentScenarioID, meta.Status, meta.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology apiName (or $ONTO_ONTOLOGY)")
	cmd.Flags().StringVar(&name, "name", "", "Name for the forked scenario")
	cmd.Flags().StringVar(&description, "description", "", "Description for the forked scenario")
	cmd.Flags().StringVar(&visibility, "visibility", "PRIVATE", "Visibility: PRIVATE | SHARED | ORG")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newScenarioRebaseCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL       string
		ontology        string
		resolutionsFile string
		actor           string
		orgID           string
		asJSON          bool
		timeout         time.Duration
	)
	cmd := &cobra.Command{
		Use:   "rebase <scenario-id>",
		Short: "3-way property-level rebase of a Scenario onto the current live baseline",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			body := []byte("{}")
			if strings.TrimSpace(resolutionsFile) != "" {
				data, err := os.ReadFile(resolutionsFile)
				if err != nil {
					return fmt.Errorf("read resolutions file: %w", err)
				}
				body = data
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/scenarios/%s/rebase",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ontology), url.PathEscape(args[0]))
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodPost, endpoint, body, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res struct {
				RebasedObjects          int `json:"rebasedObjects"`
				FastForwardedProperties int `json:"fastForwardedProperties"`
				ResolvedConflicts       int `json:"resolvedConflicts"`
			}
			_ = json.Unmarshal(raw, &res)
			fmt.Fprintf(stdout, "Rebased scenario %s (rebasedObjects=%d, fastForwardedProperties=%d, resolvedConflicts=%d)\n",
				args[0], res.RebasedObjects, res.FastForwardedProperties, res.ResolvedConflicts)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology apiName (or $ONTO_ONTOLOGY)")
	cmd.Flags().StringVar(&resolutionsFile, "resolutions-file", "", "Optional JSON file containing {\"resolutions\": [...]}")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newApprovalCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "approval",
		Short: "Manage multi-stage Action approvals and vacation delegations",
	}
	delCmd := &cobra.Command{
		Use:   "delegation",
		Short: "Manage single-hop approval vacation delegations",
	}
	delCmd.AddCommand(
		newApprovalDelegationListCmd(stdout, stderr),
		newApprovalDelegationCreateCmd(stdout, stderr),
		newApprovalDelegationRevokeCmd(stdout, stderr),
	)
	cmd.AddCommand(delCmd)
	return cmd
}

func newApprovalDelegationListCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		actor     string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List active and revoked approval delegations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			endpoint := strings.TrimRight(actionURL, "/") + "/api/v1/approvals/delegations"
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Delegations []struct {
					ID          string    `json:"id"`
					DelegatorID string    `json:"delegatorId"`
					DelegateID  string    `json:"delegateId"`
					Status      string    `json:"status"`
					StartsAt    time.Time `json:"startsAt"`
					EndsAt      time.Time `json:"endsAt"`
					Reason      string    `json:"reason"`
				} `json:"delegations"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tDELEGATOR\tDELEGATE\tSTATUS\tWINDOW\tREASON")
			for _, d := range out.Delegations {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s..%s\t%s\n",
					d.ID, d.DelegatorID, d.DelegateID, d.Status,
					d.StartsAt.UTC().Format(time.RFC3339), d.EndsAt.UTC().Format(time.RFC3339), d.Reason)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newApprovalDelegationCreateCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL   string
		delegatorID string
		delegateID  string
		ontologies  []string
		actionTypes []string
		startsAt    string
		endsAt      string
		reason      string
		actor       string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a single-hop approval vacation delegation",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(delegateID) == "" {
				return fmt.Errorf("--delegate is required")
			}
			startT := time.Now().UTC()
			if strings.TrimSpace(startsAt) != "" {
				var err error
				startT, err = time.Parse(time.RFC3339, startsAt)
				if err != nil {
					return fmt.Errorf("invalid --starts-at (RFC3339): %w", err)
				}
			}
			endT := startT.Add(7 * 24 * time.Hour)
			if strings.TrimSpace(endsAt) != "" {
				var err error
				endT, err = time.Parse(time.RFC3339, endsAt)
				if err != nil {
					return fmt.Errorf("invalid --ends-at (RFC3339): %w", err)
				}
			}
			payload := map[string]any{
				"delegatorId": delegatorID,
				"delegateId":  delegateID,
				"ontologies":  ontologies,
				"actionTypes": actionTypes,
				"startsAt":    startT,
				"endsAt":      endT,
				"reason":      reason,
			}
			body, _ := json.Marshal(payload)
			endpoint := strings.TrimRight(actionURL, "/") + "/api/v1/approvals/delegations"
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodPost, endpoint, body, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var rec struct {
				ID          string `json:"id"`
				DelegatorID string `json:"delegatorId"`
				DelegateID  string `json:"delegateId"`
			}
			_ = json.Unmarshal(raw, &rec)
			fmt.Fprintf(stdout, "Created approval delegation %s (%s -> %s)\n", rec.ID, rec.DelegatorID, rec.DelegateID)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&delegatorID, "delegator", "", "Delegator ID (admin override; defaults to caller)")
	cmd.Flags().StringVar(&delegateID, "delegate", "", "Delegate user ID")
	cmd.Flags().StringSliceVar(&ontologies, "ontologies", nil, "Optional ontology scope allowlist")
	cmd.Flags().StringSliceVar(&actionTypes, "action-types", nil, "Optional action type scope allowlist")
	cmd.Flags().StringVar(&startsAt, "starts-at", "", "Window start (RFC3339; default now)")
	cmd.Flags().StringVar(&endsAt, "ends-at", "", "Window end (RFC3339; default +7d)")
	cmd.Flags().StringVar(&reason, "reason", "", "Reason for delegation")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newApprovalDelegationRevokeCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL string
		actor     string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "revoke <delegation-id>",
		Short: "Revoke an active approval delegation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			endpoint := strings.TrimRight(actionURL, "/") + "/api/v1/approvals/delegations/" + url.PathEscape(args[0])
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Revoked approval delegation %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}
