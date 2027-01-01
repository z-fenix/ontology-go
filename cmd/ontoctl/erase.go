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

func newEraseCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "erase",
		Short: "Physically erase ontology objects and manage anti-resync tombstones",
	}
	cmd.AddCommand(
		newEraseObjectCmd(stdout, stderr),
		newEraseTombstonesCmd(stdout, stderr),
		newEraseEpisodicMemoryCmd(stdout, stderr),
	)
	return cmd
}

func newEraseObjectCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		actionURL      string
		justification  string
		noSuppressSync bool
		actor          string
		orgID          string
		asJSON         bool
		timeout        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "object <ontology> <objectType> <pk>",
		Short: "Physically erase an object across storage, history, search, S3, and OpenFGA",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(justification) == "" {
				return fmt.Errorf("--justification is required (mandatory DATA_ERASURE compliance justification)")
			}
			ont, objType, pk := strings.TrimSpace(args[0]), strings.TrimSpace(args[1]), strings.TrimSpace(args[2])
			payload, _ := json.Marshal(map[string]any{
				"justification":  justification,
				"suppressResync": !noSuppressSync,
			})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/%s/erase",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(objType), url.PathEscape(pk))
			respBytes, err := callActionCompliance(cmd.Context(), timeout, http.MethodPost, endpoint, payload, justification, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var receipt audit.ErasureReceipt
			_ = json.Unmarshal(respBytes, &receipt)
			fmt.Fprintf(stdout, "erased %s/%s/%s (receipt=%s, sha256=%s, suppressResync=%t)\n",
				ont, objType, pk, receipt.ID, receipt.ReceiptSHA256, receipt.SuppressResync)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&justification, "justification", "", "mandatory compliance justification (>=12 chars)")
	cmd.Flags().BoolVar(&noSuppressSync, "no-suppress-resync", false, "do not write an anti-resync tombstone in edits.erased_object")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newEraseTombstonesCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		actionURL  string
		objectType string
		clearRef   string
		actor      string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "tombstones <ontology>",
		Short: "List or clear anti-resync erasure tombstones",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action is required (or set $ONTO_ACTION_URL)")
			}
			ont := strings.TrimSpace(args[0])
			if strings.TrimSpace(clearRef) != "" {
				typ, pk, ok := strings.Cut(strings.TrimSpace(clearRef), "/")
				if !ok || typ == "" || pk == "" {
					return fmt.Errorf("--clear must have format <objectType>/<pk>")
				}
				endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/erasure/tombstones/%s/%s",
					strings.TrimRight(actionURL, "/"), url.PathEscape(ont), url.PathEscape(typ), url.PathEscape(pk))
				respBytes, err := callActionCompliance(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, "", actor, orgID, stderr)
				if err != nil {
					return err
				}
				if asJSON {
					_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
					return err
				}
				fmt.Fprintf(stdout, "cleared erasure tombstone %s/%s in %s\n", typ, pk, ont)
				return nil
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/erasure/tombstones", strings.TrimRight(actionURL, "/"), url.PathEscape(ont))
			if objectType != "" {
				endpoint += "?objectType=" + url.QueryEscape(objectType)
			}
			respBytes, err := callActionCompliance(cmd.Context(), timeout, http.MethodGet, endpoint, nil, "", actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var out struct {
				Tombstones []struct {
					ObjectType string    `json:"objectType"`
					PK         string    `json:"pk"`
					ReceiptID  string    `json:"receiptId"`
					ErasedBy   string    `json:"erasedBy"`
					ErasedAt   time.Time `json:"erasedAt"`
				} `json:"tombstones"`
			}
			_ = json.Unmarshal(respBytes, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "OBJECT_TYPE\tPK\tRECEIPT_ID\tERASED_BY\tERASED_AT")
			for _, tb := range out.Tombstones {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", tb.ObjectType, tb.PK, tb.ReceiptID, tb.ErasedBy, tb.ErasedAt.UTC().Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&actionURL, "action", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&objectType, "type", "", "filter by objectType")
	cmd.Flags().StringVar(&clearRef, "clear", "", "clear one tombstone by <objectType>/<pk>")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newEraseEpisodicMemoryCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		agentURL      string
		userID        string
		ontology      string
		objectRef     string
		memoryID      string
		justification string
		actor         string
		orgID         string
		asJSON        bool
		timeout       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "episodic-memory",
		Short: "Physically erase agent episodic memories by user, anchor object, or memory ID",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(agentURL) == "" {
				return fmt.Errorf("--agent is required (or set $ONTO_AGENT_URL)")
			}
			if strings.TrimSpace(justification) == "" {
				return fmt.Errorf("--justification is required (mandatory DATA_ERASURE compliance justification)")
			}
			anchorType, anchorPK := "", ""
			if strings.TrimSpace(objectRef) != "" {
				t, pk, ok := strings.Cut(strings.TrimSpace(objectRef), "/")
				if !ok || t == "" || pk == "" {
					return fmt.Errorf("--object must have format <objectType>/<pk>")
				}
				anchorType, anchorPK = t, pk
			}
			if strings.TrimSpace(userID) == "" && strings.TrimSpace(memoryID) == "" && anchorType == "" {
				return fmt.Errorf("specify at least one of --user, --object <objectType>/<pk>, or --id")
			}
			payload, _ := json.Marshal(map[string]any{
				"id":               strings.TrimSpace(memoryID),
				"userId":           strings.TrimSpace(userID),
				"ontology":         strings.TrimSpace(ontology),
				"anchorObjectType": anchorType,
				"anchorObjectPk":   anchorPK,
				"justification":    strings.TrimSpace(justification),
			})
			endpoint := strings.TrimRight(agentURL, "/") + "/api/v1/agent/episodic-memory/erase"
			respBytes, err := callActionCompliance(cmd.Context(), timeout, http.MethodPost, endpoint, payload, justification, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var out struct {
				ReceiptID   string `json:"receiptId"`
				ErasedCount int64  `json:"erasedCount"`
			}
			_ = json.Unmarshal(respBytes, &out)
			fmt.Fprintf(stdout, "erased %d episodic memory record(s) (receipt=%s)\n", out.ErasedCount, out.ReceiptID)
			return nil
		},
	}
	cmd.Flags().StringVar(&agentURL, "agent", os.Getenv("ONTO_AGENT_URL"), "Agent Service base URL (or $ONTO_AGENT_URL)")
	cmd.Flags().StringVar(&userID, "user", "", "target user ID whose episodic memories should be erased")
	cmd.Flags().StringVar(&ontology, "ontology", "", "optional ontology filter")
	cmd.Flags().StringVar(&objectRef, "object", "", "optional anchor object ref (<objectType>/<pk>)")
	cmd.Flags().StringVar(&memoryID, "id", "", "optional specific episodic memory ID")
	cmd.Flags().StringVar(&justification, "justification", "", "mandatory compliance justification (>=12 chars)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func callActionCompliance(ctx context.Context, timeout time.Duration, method, endpoint string, body []byte, justification, actor, orgID string, stderr io.Writer) ([]byte, error) {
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
	if justification != "" {
		req.Header.Set(audit.HeaderJustification, justification)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	if actor != "" && req.Header.Get("X-Actor-Roles") == "" {
		req.Header.Set("X-Actor-Roles", "sys_admin")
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
