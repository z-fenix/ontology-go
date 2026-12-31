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

	"github.com/acme/ontology/internal/eventsub"
	"github.com/acme/ontology/internal/tenant"
)

func newEventsCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "events",
		Short: "Inspect governed event subscriptions and manage dead-letter queues",
	}
	cmd.AddCommand(
		newEventsListCmd(stdout),
		newEventsSchemaCmd(stdout),
		newEventsDLQCmd(stdout),
		newEventsReplayCmd(stdout),
		newEventsDiscardCmd(stdout),
	)
	return cmd
}

func newEventsListCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List governed event subscriptions, cursor lag, and delivery counters",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/event-subscriptions", srv, url.PathEscape(ont))
			raw, err := doEventsOMSRequest(cmd.Context(), timeout, http.MethodGet, endpoint, orgID, actor, nil)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Ontology      string                        `json:"ontology"`
				Subscriptions []eventsub.SubscriptionStatus `json:"subscriptions"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse event-subscriptions response: %w", err)
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SUBSCRIPTION\tOBJECT_TYPE\tPRINCIPAL\tTARGET\tEVENTS\tLAG\tDELIVERED\tDROPPED\tDLQ")
			for _, s := range resp.Subscriptions {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s:%s\t%s\t%d\t%d\t%d\t%d\n",
					s.APIName, s.ObjectType, s.PrincipalID, s.TargetKind, s.TargetRef,
					strings.Join(s.Events, ","), s.Lag, s.DeliveredCount, s.DroppedCount, s.PendingDLQ)
			}
			return tw.Flush()
		},
	}
	addEventCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &asJSON, &timeout)
	return cmd
}

func newEventsSchemaCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor string
	var asJSON, schemaOnly bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "schema <subscription>",
		Short: "Export the security-trimmed JSON Schema (native or CloudEvents 1.0) for an event subscription",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			subName := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/event-subscriptions/%s/schema",
				srv, url.PathEscape(ont), url.PathEscape(subName))
			raw, err := doEventsOMSRequest(cmd.Context(), timeout, http.MethodGet, endpoint, orgID, actor, nil)
			if err != nil {
				return err
			}
			if schemaOnly {
				var parsed eventsub.SubscriptionSchemaResult
				if err := json.Unmarshal(raw, &parsed); err != nil {
					return fmt.Errorf("parse event subscription schema response: %w", err)
				}
				enc, err := json.MarshalIndent(parsed.JSONSchema, "", "  ")
				if err != nil {
					return err
				}
				_, err = stdout.Write(append(enc, '\n'))
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var parsed eventsub.SubscriptionSchemaResult
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return fmt.Errorf("parse event subscription schema response: %w", err)
			}
			enc, err := json.MarshalIndent(parsed, "", "  ")
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(enc, '\n'))
			return err
		},
	}
	addEventCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &asJSON, &timeout)
	cmd.Flags().BoolVar(&schemaOnly, "schema-only", false, "output only the raw Draft 2020-12 JSON Schema object")
	return cmd
}

func newEventsDLQCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor, status string
	var limit int
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "dlq",
		Short: "List dead-letter entries for governed event subscriptions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			q := url.Values{}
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
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/event-subscriptions/dlq%s", srv, url.PathEscape(ont), qs)
			raw, err := doEventsOMSRequest(cmd.Context(), timeout, http.MethodGet, endpoint, orgID, actor, nil)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Entries []eventsub.DLQEntry `json:"entries"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse event-subscriptions dlq response: %w", err)
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSUBSCRIPTION\tOBJECT\tPRINCIPAL\tSTATUS\tATTEMPTS\tERROR")
			for _, e := range resp.Entries {
				fmt.Fprintf(tw, "%d\t%s\t%s/%s\t%s\t%s\t%d\t%s\n",
					e.ID, e.SubscriptionName, e.ObjectType, e.PK, e.PrincipalID, e.Status, e.Attempts, e.LastError)
			}
			return tw.Flush()
		},
	}
	addEventCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &asJSON, &timeout)
	cmd.Flags().StringVar(&status, "status", "", "filter by DLQ status (PENDING, REPLAYED, DROPPED_UNAUTHORIZED, DISCARDED)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum DLQ entries to return")
	return cmd
}

func newEventsReplayCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "replay <dlq-id>",
		Short: "Replay one event subscription dead-letter entry with live service-principal re-authorization",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/event-subscriptions/dlq/%s/replay",
				srv, url.PathEscape(ont), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := doEventsOMSRequest(cmd.Context(), timeout, http.MethodPost, endpoint, orgID, actor, []byte(`{}`))
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Status string            `json:"status"`
				Entry  eventsub.DLQEntry `json:"entry"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse replay response: %w", err)
			}
			fmt.Fprintf(stdout, "DLQ #%d (%s %s/%s): status=%s\n",
				resp.Entry.ID, resp.Entry.SubscriptionName, resp.Entry.ObjectType, resp.Entry.PK, resp.Status)
			if resp.Entry.LastError != "" {
				fmt.Fprintf(stdout, "detail: %s\n", resp.Entry.LastError)
			}
			return nil
		},
	}
	addEventCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &asJSON, &timeout)
	return cmd
}

func newEventsDiscardCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "discard <dlq-id>",
		Short: "Discard one event subscription dead-letter entry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ont, srv, err := requireOntAndServer(ontology, serverURL)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/event-subscriptions/dlq/%s/discard",
				srv, url.PathEscape(ont), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := doEventsOMSRequest(cmd.Context(), timeout, http.MethodPost, endpoint, orgID, actor, []byte(`{}`))
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var resp struct {
				Status string            `json:"status"`
				Entry  eventsub.DLQEntry `json:"entry"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return fmt.Errorf("parse discard response: %w", err)
			}
			fmt.Fprintf(stdout, "DLQ #%d discarded (status=%s)\n", resp.Entry.ID, resp.Status)
			return nil
		},
	}
	addEventCommonFlags(cmd, &serverURL, &ontology, &orgID, &actor, &asJSON, &timeout)
	return cmd
}

func eventEnvOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func addEventCommonFlags(cmd *cobra.Command, serverURL, ontology, orgID, actor *string, asJSON *bool, timeout *time.Duration) {
	cmd.Flags().StringVar(serverURL, "server", eventEnvOr("ONTO_OMS_URL", "http://127.0.0.1:8080"), "OMS base URL")
	cmd.Flags().StringVar(ontology, "ontology", eventEnvOr("ONTO_ONTOLOGY", ""), "ontology apiName")
	cmd.Flags().StringVar(orgID, "org", eventEnvOr("ONTO_ORG_ID", ""), "organization ID header")
	cmd.Flags().StringVar(actor, "actor", eventEnvOr("ONTO_ACTOR", ""), "actor header for dev mode")
	cmd.Flags().BoolVar(asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(timeout, "timeout", 15*time.Second, "HTTP request timeout")
}

func requireOntAndServer(ontology, serverURL string) (string, string, error) {
	ont := strings.TrimSpace(ontology)
	if ont == "" {
		return "", "", fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
	}
	srv := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if srv == "" {
		return "", "", fmt.Errorf("--server (or $ONTO_OMS_URL) is required")
	}
	return ont, srv, nil
}

func doEventsOMSRequest(parent context.Context, timeout time.Duration, method, endpoint, orgID, actor string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s failed (%s): %s", method, endpoint, resp.Status, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}
