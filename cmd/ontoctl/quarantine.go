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

func newQuarantineCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quarantine",
		Short: "Inspect, patch-replay, and discard quarantined dirty rows across indexer and pipeline",
	}
	cmd.AddCommand(
		newQuarantineListCmd(stdout),
		newQuarantineReplayCmd(stdout),
		newQuarantineDiscardCmd(stdout),
	)
	return cmd
}

func newQuarantineListCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor, purpose, source, objectType, status string
	var limit int
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List quarantined dirty rows from indexer and pipeline (security-trimmed with [REDACTED] masking)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			q := url.Values{}
			if strings.TrimSpace(source) != "" {
				q.Set("source", strings.TrimSpace(source))
			}
			if strings.TrimSpace(objectType) != "" {
				q.Set("objectType", strings.TrimSpace(objectType))
			}
			if strings.TrimSpace(status) != "" {
				q.Set("status", strings.TrimSpace(status))
			}
			if limit > 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			qs := ""
			if enc := q.Encode(); enc != "" {
				qs = "?" + enc
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quarantine%s", srv, url.PathEscape(ont), qs)
			raw, err := doQuarantineOMSRequest(cmd.Context(), timeout, http.MethodGet, endpoint, orgID, actor, purpose, nil)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Ontology string                     `json:"ontology"`
				Items    []oms.QuarantineTriageItem `json:"items"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse quarantine list response: %w", err)
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSOURCE\tOBJECT_TYPE\tPK\tSTATUS\tREDACTED\tREASON")
			for _, it := range resp.Items {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					it.ID, it.Source, it.ObjectType, it.RowPK, it.Status,
					strings.Join(it.RedactedFields, ","), it.FailureReason)
			}
			return tw.Flush()
		},
	}
	addQuarantineCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &purpose, &asJSON, &timeout)
	cmd.Flags().StringVar(&source, "source", "all", "quarantine source filter (all, indexer, pipeline)")
	cmd.Flags().StringVar(&objectType, "object-type", "", "filter by target ObjectType apiName")
	cmd.Flags().StringVar(&status, "status", "QUARANTINED", "filter by status (QUARANTINED, REPLAYED, DISCARDED)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum records to return")
	return cmd
}

func newQuarantineReplayCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor, purpose, source, patchJSON, reason string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "replay <quarantine-id>",
		Short: "Patch and replay one quarantined row through full schema, stateMachine, and healthCheck validation",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			patch := map[string]any{}
			if strings.TrimSpace(patchJSON) != "" {
				if err := json.Unmarshal([]byte(patchJSON), &patch); err != nil {
					return fmt.Errorf("invalid --patch JSON object: %w", err)
				}
			}
			body, err := json.Marshal(map[string]any{
				"source": strings.TrimSpace(source),
				"patch":  patch,
				"reason": strings.TrimSpace(reason),
			})
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quarantine/%s/replay",
				srv, url.PathEscape(ont), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := doQuarantineOMSRequest(cmd.Context(), timeout, http.MethodPost, endpoint, orgID, actor, purpose, body)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Item oms.QuarantineTriageItem `json:"item"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse quarantine replay response: %w", err)
			}
			ver := int64(0)
			if resp.Item.ReplayedVersion != nil {
				ver = *resp.Item.ReplayedVersion
			}
			fmt.Fprintf(stdout, "Replayed %s (%s %s/%s): status=%s version=%d\n",
				resp.Item.ID, resp.Item.Source, resp.Item.ObjectType, resp.Item.RowPK, resp.Item.Status, ver)
			return nil
		},
	}
	addQuarantineCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &purpose, &asJSON, &timeout)
	cmd.Flags().StringVar(&source, "source", "", "quarantine source hint (indexer or pipeline)")
	cmd.Flags().StringVar(&patchJSON, "patch", "{}", "JSON object of property patches to merge before re-validation")
	cmd.Flags().StringVar(&reason, "reason", "", "optional steward remediation note")
	return cmd
}

func newQuarantineDiscardCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor, purpose, source, reason string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "discard <quarantine-id>",
		Short: "Archive/discard one quarantined row with a mandatory >=8-character audit justification",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			body, err := json.Marshal(map[string]any{
				"source": strings.TrimSpace(source),
				"reason": strings.TrimSpace(reason),
			})
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quarantine/%s/discard",
				srv, url.PathEscape(ont), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := doQuarantineOMSRequest(cmd.Context(), timeout, http.MethodPost, endpoint, orgID, actor, purpose, body)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Item oms.QuarantineTriageItem `json:"item"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse quarantine discard response: %w", err)
			}
			fmt.Fprintf(stdout, "Discarded %s (%s %s/%s): status=%s\n",
				resp.Item.ID, resp.Item.Source, resp.Item.ObjectType, resp.Item.RowPK, resp.Item.Status)
			return nil
		},
	}
	addQuarantineCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &purpose, &asJSON, &timeout)
	cmd.Flags().StringVar(&source, "source", "", "quarantine source hint (indexer or pipeline)")
	cmd.Flags().StringVar(&reason, "reason", "", "mandatory >=8-character steward justification for discarding the quarantined record")
	return cmd
}

func addQuarantineCommonFlags(cmd *cobra.Command, serverURL, ontology, orgID, actor, purpose *string, asJSON *bool, timeout *time.Duration) {
	cmd.Flags().StringVar(serverURL, "server", eventEnvOr("ONTO_OMS_URL", "http://127.0.0.1:8080"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(ontology, "ontology", eventEnvOr("ONTO_ONTOLOGY", ""), "target ontology apiName (or $ONTO_ONTOLOGY)")
	cmd.Flags().StringVar(orgID, "org", eventEnvOr("ONTO_ORG_ID", ""), "organization id header (optional)")
	cmd.Flags().StringVar(actor, "actor", eventEnvOr("ONTO_ACTOR", ""), "dev-mode actor id (X-Onto-Actor)")
	cmd.Flags().StringVar(purpose, "purpose", "", "PBAC compliance purpose code (X-Onto-Purpose)")
	cmd.Flags().BoolVar(asJSON, "json", false, "output raw JSON response")
	cmd.Flags().DurationVar(timeout, "timeout", 30*time.Second, "HTTP request timeout")
}

func doQuarantineOMSRequest(ctx context.Context, timeout time.Duration, method, endpoint, orgID, actor, purpose string, body []byte) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, endpoint, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
	}
	if strings.TrimSpace(purpose) != "" {
		req.Header.Set("X-Onto-Purpose", strings.TrimSpace(purpose))
	}
	if tok := strings.TrimSpace(os.Getenv("ONTO_AUTH_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else if err := authorize(req, actor); err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OMS %s %s returned %d: %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}
