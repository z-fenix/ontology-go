package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/tenant"
)

func newStorageCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "storage",
		Short: "Inspect, reconcile, and reclaim physical storage for ontology obj.* tables",
	}
	cmd.AddCommand(newStorageReclaimCmd(stdout))
	cmd.AddCommand(newStorageReconcileCmd(stdout))
	return cmd
}

func newStorageReclaimCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, objectType, justification, orgID, actor, format string
	var retainVersions, lockTimeoutMs int
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "reclaim",
		Short: "Preview or physically reclaim soft-deleted columns in obj.* tables (defaults to --dry-run=true)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ont := strings.TrimSpace(ontology)
			if len(args) >= 1 && ont == "" {
				ont = strings.TrimSpace(args[0])
			}
			if ont == "" {
				return fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
			}
			srv := strings.TrimRight(strings.TrimSpace(serverURL), "/")
			if srv == "" {
				return fmt.Errorf("--server (or $ONTO_OMS_URL) is required")
			}
			reqBody := oms.StorageReclaimRequest{
				ObjectType:     strings.TrimSpace(objectType),
				RetainVersions: &retainVersions,
				DryRun:         &dryRun,
				LockTimeoutMs:  lockTimeoutMs,
				Justification:  strings.TrimSpace(justification),
			}
			payload, err := json.Marshal(reqBody)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/storage/reclaim-columns", srv, url.PathEscape(ont))
			req, err := http.NewRequestWithContext(cmd.Context(), http.MethodPost, endpoint, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if strings.TrimSpace(justification) != "" {
				req.Header.Set("X-Justification", strings.TrimSpace(justification))
			}
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("storage reclaim failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if strings.EqualFold(strings.TrimSpace(format), "json") {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out oms.StorageReclaimResponse
			if err := json.Unmarshal(raw, &out); err != nil {
				return fmt.Errorf("parse storage reclaim response: %w", err)
			}
			fmt.Fprintf(stdout, "Ontology: %s (v%d)  DryRun: %v  RetainVersions: %d  Reclaimed: %d  Blocked: %d\n",
				out.Ontology, out.ActiveVersion, out.DryRun, out.RetainVersions, out.ReclaimedCount, out.BlockedCount)
			if out.CheckpointID != "" {
				fmt.Fprintf(stdout, "Checkpoint: %s\n", out.CheckpointID)
			}
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "OBJECT_TYPE\tTABLE\tCOLUMN\tTYPE\tDROPPED_VER\tSTATUS\tREASON")
			for _, c := range out.Candidates {
				reason := c.Reason
				if reason == "" {
					reason = "-"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
					c.ObjectType, c.TableName, c.ColumnName, c.DataType, c.DroppedAtVersion, c.Status, reason)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", ""), "Ontology apiName")
	cmd.Flags().StringVar(&objectType, "object-type", "", "Optional single ObjectType filter")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "Preview reclaimable columns without dropping them (default true)")
	cmd.Flags().IntVar(&retainVersions, "retain-versions", 5, "Number of historical published versions to protect from column reclamation")
	cmd.Flags().IntVar(&lockTimeoutMs, "lock-timeout-ms", 2000, "PostgreSQL lock_timeout in milliseconds per DROP COLUMN")
	cmd.Flags().StringVar(&justification, "justification", "", "Mandatory compliance justification (>=10 chars) when --dry-run=false")
	cmd.Flags().StringVar(&serverURL, "server", envOrDefault("ONTO_OMS_URL", "http://localhost:8080"), "OMS base URL")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table|json")
	return cmd
}

func newStorageReconcileCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, objectType, orgID, actor, format string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "reconcile",
		Short: "Idempotently reconcile missing physical columns and indexes in obj.* tables against the active compiled ontology",
		RunE: func(cmd *cobra.Command, args []string) error {
			ont := strings.TrimSpace(ontology)
			if len(args) >= 1 && ont == "" {
				ont = strings.TrimSpace(args[0])
			}
			if ont == "" {
				return fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
			}
			srv := strings.TrimRight(strings.TrimSpace(serverURL), "/")
			if srv == "" {
				return fmt.Errorf("--server (or $ONTO_OMS_URL) is required")
			}
			reqBody := oms.StorageReconcileRequest{
				ObjectType: strings.TrimSpace(objectType),
				DryRun:     dryRun,
			}
			payload, err := json.Marshal(reqBody)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/storage/reconcile-schema", srv, url.PathEscape(ont))
			req, err := http.NewRequestWithContext(cmd.Context(), http.MethodPost, endpoint, bytes.NewReader(payload))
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
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("storage reconcile failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if strings.EqualFold(strings.TrimSpace(format), "json") {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out oms.StorageReconcileResponse
			if err := json.Unmarshal(raw, &out); err != nil {
				return fmt.Errorf("parse storage reconcile response: %w", err)
			}
			fmt.Fprintf(stdout, "Ontology: %s (v%d)  DryRun: %v  CheckedTables: %d  MissingTables: %d  MissingColumns: %d  MissingIndexes: %d  Applied: %d\n",
				out.Ontology, out.ActiveVersion, out.DryRun, out.CheckedTables, out.MissingTables, out.MissingColumns, out.MissingIndexes, out.AppliedCount)
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "KIND\tTARGET\tTABLE\tCOLUMN/INDEX\tTYPE\tSTATUS")
			for _, a := range out.Actions {
				target := a.ObjectType
				if target == "" {
					target = a.LinkType
				}
				item := a.ColumnName
				if item == "" {
					item = a.IndexName
				}
				if item == "" {
					item = "-"
				}
				typ := a.ExpectedType
				if typ == "" {
					typ = "-"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", a.Kind, target, a.TableName, item, typ, a.Status)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", ""), "Ontology apiName")
	cmd.Flags().StringVar(&objectType, "object-type", "", "Optional single ObjectType filter")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview additive column/index repairs without modifying PostgreSQL")
	cmd.Flags().StringVar(&serverURL, "server", envOrDefault("ONTO_OMS_URL", "http://localhost:8080"), "OMS base URL")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table|json")
	return cmd
}
