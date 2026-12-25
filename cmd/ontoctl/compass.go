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

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/tenant"
)

func newCompassCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "compass",
		Short: "Manage Compass folder hierarchies, mounted resources, and 30-day soft-delete trash",
	}
	cmd.AddCommand(
		newCompassListCmd(stdout, stderr),
		newCompassTrashCmd(stdout, stderr),
		newCompassRestoreCmd(stdout, stderr),
		newCompassListTrashCmd(stdout, stderr),
		newCompassPurgeCmd(stdout, stderr),
	)
	return cmd
}

func callOMSCompass(ctx context.Context, timeout time.Duration, method, endpoint string, body []byte, justification, actor, orgID string) ([]byte, error) {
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
	if strings.TrimSpace(justification) != "" {
		req.Header.Set(audit.HeaderJustification, justification)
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

func newCompassListCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List active Compass folders and their inherited CBAC markings",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := strings.TrimRight(omsURL, "/") + "/api/v1/projects"
			raw, err := callOMSCompass(cmd.Context(), timeout, http.MethodGet, endpoint, nil, "", actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Projects []struct {
					ID                string   `json:"id"`
					Slug              string   `json:"slug"`
					DisplayName       string   `json:"displayName"`
					Depth             int      `json:"depth"`
					EffectiveMarkings []string `json:"effectiveMarkings"`
					ResourceCount     int      `json:"resourceCount"`
				} `json:"projects"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSLUG\tDEPTH\tEFFECTIVE_MARKINGS\tRESOURCES\tNAME")
			for _, p := range out.Projects {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t%s\n",
					p.ID, p.Slug, p.Depth, strings.Join(p.EffectiveMarkings, ","), p.ResourceCount, p.DisplayName)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newCompassTrashCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "trash <projectIdOrSlug>",
		Short: "Move a Compass folder subtree and its resource mounts into the 30-day Trash",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/projects/%s/trash", strings.TrimRight(omsURL, "/"), url.PathEscape(id))
			raw, err := callOMSCompass(cmd.Context(), timeout, http.MethodPost, endpoint, nil, "", actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ProjectIDs []string  `json:"projectIds"`
				PurgeAfter time.Time `json:"purgeAfter"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "moved %d Compass folder(s) to trash (purgeAfter=%s)\n",
				len(out.ProjectIDs), out.PurgeAfter.UTC().Format(time.RFC3339))
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newCompassRestoreCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "restore <projectIdOrSlug>",
		Short: "Restore a Compass folder subtree and its resource mounts from Trash",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/projects/%s/restore", strings.TrimRight(omsURL, "/"), url.PathEscape(id))
			raw, err := callOMSCompass(cmd.Context(), timeout, http.MethodPost, endpoint, nil, "", actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ID          string `json:"id"`
				Slug        string `json:"slug"`
				DisplayName string `json:"displayName"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "restored Compass folder %s (%s)\n", out.Slug, out.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newCompassListTrashCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list-trash",
		Short: "List Compass folders and mounted resources in the 30-day Trash",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := strings.TrimRight(omsURL, "/") + "/api/v1/projects/trash"
			raw, err := callOMSCompass(cmd.Context(), timeout, http.MethodGet, endpoint, nil, "", actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Projects []struct {
					ID            string     `json:"id"`
					Slug          string     `json:"slug"`
					DisplayName   string     `json:"displayName"`
					TrashedBy     string     `json:"trashedBy"`
					DaysRemaining int        `json:"daysRemaining"`
					PurgeAfter    *time.Time `json:"purgeAfter"`
				} `json:"projects"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSLUG\tDAYS_REMAINING\tTRASHED_BY\tNAME")
			for _, p := range out.Projects {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", p.ID, p.Slug, p.DaysRemaining, p.TrashedBy, p.DisplayName)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newCompassPurgeCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL        string
		justification string
		actor         string
		orgID         string
		asJSON        bool
		timeout       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "purge <projectIdOrSlug>",
		Short: "Permanently purge a Compass folder subtree (requires HTTP 428 compliance justification)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			if strings.TrimSpace(justification) == "" {
				return fmt.Errorf("--justification is required (mandatory DATA_ERASURE compliance justification)")
			}
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/projects/%s?permanent=true", strings.TrimRight(omsURL, "/"), url.PathEscape(id))
			raw, err := callOMSCompass(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, justification, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "permanently purged Compass folder %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&justification, "justification", "", "mandatory compliance justification (>=12 chars)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}
