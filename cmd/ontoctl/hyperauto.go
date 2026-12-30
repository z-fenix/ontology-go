package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/tenant"
)

func newHyperAutoCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hyperauto",
		Short: "Discover source connector metadata and bootstrap draft branches without hand-writing YAML",
	}
	cmd.AddCommand(
		newHyperAutoDiscoverCmd(stdout),
		newHyperAutoBootstrapCmd(stdout),
	)
	return cmd
}

func newHyperAutoDiscoverCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, connectorName, branch, schema, prefix, orgID, actor, format string
	var maxTables int
	var inferHeuristicLinks bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "discover",
		Short: "Zero-row metadata discovery for a declared ontology connector",
		RunE: func(cmd *cobra.Command, args []string) error {
			ont := strings.TrimSpace(ontology)
			conn := strings.TrimSpace(connectorName)
			if len(args) >= 1 && ont == "" {
				ont = strings.TrimSpace(args[0])
			}
			if len(args) >= 2 && conn == "" {
				conn = strings.TrimSpace(args[1])
			}
			if ont == "" {
				return fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
			}
			if conn == "" {
				return fmt.Errorf("--connector is required")
			}
			srv := strings.TrimRight(strings.TrimSpace(serverURL), "/")
			if srv == "" {
				return fmt.Errorf("--server (or $ONTO_OMS_URL) is required")
			}
			payload, err := json.Marshal(oms.HyperAutoDiscoverRequest{
				Branch:              strings.TrimSpace(branch),
				Schema:              strings.TrimSpace(schema),
				Prefix:              strings.TrimSpace(prefix),
				MaxTables:           maxTables,
				InferHeuristicLinks: inferHeuristicLinks,
			})
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/connectors/%s/discover", srv, url.PathEscape(ont), url.PathEscape(conn))
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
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
				return fmt.Errorf("hyperauto discover failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "json":
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			case "table", "":
				var rep indexer.DiscoveryReport
				if err := json.Unmarshal(raw, &rep); err != nil {
					return fmt.Errorf("parse discovery response: %w", err)
				}
				fmt.Fprintf(stdout, "Connector: %s (%s)  Tables: %d  Truncated: %v\n",
					rep.Connector, rep.ConnectorKind, len(rep.Tables), rep.Truncated)
				tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "TABLE\tSTATUS\tOBJECT_TYPE\tEXISTING\tPRIMARY_KEY\tWATERMARK\tCOLS")
				for _, tbl := range rep.Tables {
					pk := strings.Join(tbl.PrimaryKeyColumns, ",")
					if pk == "" {
						pk = "-"
					}
					existing := tbl.ExistingObjectType
					if existing == "" {
						existing = "-"
					}
					wm := tbl.SuggestedTimestampColumn
					if wm == "" {
						wm = "-"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\n",
						tbl.Table, tbl.Status, tbl.SuggestedObjectType, existing, pk, wm, len(tbl.Columns))
				}
				_ = tw.Flush()
				if len(rep.SuggestedLinks) > 0 {
					fmt.Fprintln(stdout, "\nSuggested Links:")
					ltw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
					fmt.Fprintln(ltw, "LINK\tFROM\tTO\tFK_COLUMN\tSOURCE\tCONFIDENCE")
					for _, lk := range rep.SuggestedLinks {
						src := lk.InferenceSource
						if src == "" {
							src = "DECLARED_FK"
						}
						fmt.Fprintf(ltw, "%s\t%s.%s\t%s.%s\t%s\t%s\t%.2f\n",
							lk.APIName, lk.FromObjectType, lk.FromAPIName, lk.ToObjectType, lk.ToAPIName, lk.ForeignKeyColumn, src, lk.Confidence)
					}
					_ = ltw.Flush()
				}
				return nil
			default:
				return fmt.Errorf("unsupported format %q (want table|json)", format)
			}
		},
	}
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", ""), "Ontology apiName")
	cmd.Flags().StringVar(&connectorName, "connector", "", "Connector apiName declared in ontology.yaml")
	cmd.Flags().StringVar(&branch, "branch", "", "Optional draft branch name to resolve connectors from")
	cmd.Flags().StringVar(&schema, "schema", "", "Optional SQL schema / database filter")
	cmd.Flags().StringVar(&prefix, "prefix", "", "Optional S3 Parquet key prefix filter")
	cmd.Flags().IntVar(&maxTables, "max-tables", indexer.DefaultDiscoverMaxTables, "Max tables to inspect (cap 200)")
	cmd.Flags().BoolVar(&inferHeuristicLinks, "infer-heuristic-links", false, "Infer HEURISTIC_NAMING candidate links by column name and PK type matching")
	cmd.Flags().StringVar(&serverURL, "server", envOrDefault("ONTO_OMS_URL", "http://localhost:8080"), "OMS base URL")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "Request timeout")
	return cmd
}

func newHyperAutoBootstrapCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, connectorName, branch, schema, prefix, orgID, actor, format, providerMode string
	var maxTables int
	var selectPKs, skipTables, includeTables []string
	var noLinks, inferHeuristicLinks, dryRun, polishLabels bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "bootstrap",
		Short: "Losslessly merge discovered tables and foreign keys into an OPEN draft branch",
		RunE: func(cmd *cobra.Command, args []string) error {
			ont := strings.TrimSpace(ontology)
			conn := strings.TrimSpace(connectorName)
			if len(args) >= 1 && ont == "" {
				ont = strings.TrimSpace(args[0])
			}
			if len(args) >= 2 && conn == "" {
				conn = strings.TrimSpace(args[1])
			}
			if ont == "" {
				return fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
			}
			if conn == "" {
				return fmt.Errorf("--connector is required")
			}
			br := strings.TrimSpace(branch)
			if br == "" {
				return fmt.Errorf("--branch is required (main is forbidden)")
			}
			srv := strings.TrimRight(strings.TrimSpace(serverURL), "/")
			if srv == "" {
				return fmt.Errorf("--server (or $ONTO_OMS_URL) is required")
			}

			selMap := map[string]*oms.HyperAutoTableSelection{}
			var selOrder []string
			ensureSel := func(table string) *oms.HyperAutoTableSelection {
				table = strings.TrimSpace(table)
				if s, ok := selMap[table]; ok {
					return s
				}
				s := &oms.HyperAutoTableSelection{Table: table}
				selMap[table] = s
				selOrder = append(selOrder, table)
				return s
			}
			for _, tbl := range includeTables {
				if strings.TrimSpace(tbl) != "" {
					ensureSel(tbl)
				}
			}
			for _, item := range selectPKs {
				tbl, col, ok := strings.Cut(item, "=")
				if !ok || strings.TrimSpace(tbl) == "" || strings.TrimSpace(col) == "" {
					return fmt.Errorf("invalid --select-pk %q (expected <table>=<column>)", item)
				}
				ensureSel(tbl).SelectedPrimaryKey = strings.TrimSpace(col)
			}
			for _, tbl := range skipTables {
				if strings.TrimSpace(tbl) != "" {
					ensureSel(tbl).Skip = true
				}
			}
			tables := make([]oms.HyperAutoTableSelection, 0, len(selOrder))
			for _, tbl := range selOrder {
				tables = append(tables, *selMap[tbl])
			}
			includeLinks := !noLinks
			payload, err := json.Marshal(oms.HyperAutoBootstrapRequest{
				Connector:           conn,
				Schema:              strings.TrimSpace(schema),
				Prefix:              strings.TrimSpace(prefix),
				MaxTables:           maxTables,
				Tables:              tables,
				IncludeLinks:        &includeLinks,
				InferHeuristicLinks: inferHeuristicLinks,
				DryRun:              dryRun,
				PolishLabels:        polishLabels,
				ProviderMode:        strings.TrimSpace(providerMode),
			})
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/branches/%s/hyperauto/bootstrap",
				srv, url.PathEscape(ont), escapeBranchPath(br))
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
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
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("hyperauto bootstrap failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "json":
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			case "diff":
				var out oms.HyperAutoBootstrapResponse
				if err := json.Unmarshal(raw, &out); err != nil {
					return fmt.Errorf("parse bootstrap response: %w", err)
				}
				fmt.Fprint(stdout, out.UnifiedDiff)
				return nil
			case "table", "":
				var out oms.HyperAutoBootstrapResponse
				if err := json.Unmarshal(raw, &out); err != nil {
					return fmt.Errorf("parse bootstrap response: %w", err)
				}
				fmt.Fprintf(stdout, "Ontology: %s  Branch: %s  Connector: %s (%s)  DryRun: %v  Valid: %v\n",
					out.Ontology, out.Branch, out.Connector, out.ConnectorKind, out.DryRun, out.Valid)
				if out.SavedVersion > 0 {
					fmt.Fprintf(stdout, "Saved Branch Version: v%d\n", out.SavedVersion)
				}
				fmt.Fprintf(stdout, "Added ObjectTypes (%d):   %s\n", len(out.AddedObjectTypes), joinOrDash(out.AddedObjectTypes))
				fmt.Fprintf(stdout, "Updated ObjectTypes (%d): %s\n", len(out.UpdatedObjectTypes), joinOrDash(out.UpdatedObjectTypes))
				fmt.Fprintf(stdout, "Added Properties (%d)\n", len(out.AddedProperties))
				fmt.Fprintf(stdout, "Added LinkTypes (%d):     %s\n", len(out.AddedLinkTypes), joinOrDash(out.AddedLinkTypes))
				fmt.Fprintf(stdout, "Changed Files (%d):       %s\n", len(out.ChangedFiles), joinOrDash(out.ChangedFiles))
				return nil
			default:
				return fmt.Errorf("unsupported format %q (want table|json|diff)", format)
			}
		},
	}
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", ""), "Ontology apiName")
	cmd.Flags().StringVar(&connectorName, "connector", "", "Connector apiName declared in ontology.yaml")
	cmd.Flags().StringVar(&branch, "branch", "", "Target OPEN draft branch name (main is forbidden)")
	cmd.Flags().StringVar(&schema, "schema", "", "Optional SQL schema / database filter")
	cmd.Flags().StringVar(&prefix, "prefix", "", "Optional S3 Parquet key prefix filter")
	cmd.Flags().IntVar(&maxTables, "max-tables", indexer.DefaultDiscoverMaxTables, "Max tables to inspect (cap 200)")
	cmd.Flags().BoolVar(&inferHeuristicLinks, "infer-heuristic-links", false, "Infer HEURISTIC_NAMING candidate links by column name and PK type matching")
	cmd.Flags().StringArrayVar(&includeTables, "table", nil, "Explicit source table to include (repeatable; default all)")
	cmd.Flags().StringArrayVar(&selectPKs, "select-pk", nil, "Explicit single-column primary key for composite/no-PK table: <table>=<column> (repeatable)")
	cmd.Flags().StringArrayVar(&skipTables, "skip-table", nil, "Source table to skip (repeatable)")
	cmd.Flags().BoolVar(&noLinks, "no-links", false, "Skip automatic foreign-key LinkType generation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview diff and validation without saving to the draft branch")
	cmd.Flags().BoolVar(&polishLabels, "polish-labels", false, "Polish bilingual displayName/description via configured LLM")
	cmd.Flags().StringVar(&providerMode, "provider-mode", "", "Optional LLM provider mode (live|replay) when --polish-labels is set")
	cmd.Flags().StringVar(&serverURL, "server", envOrDefault("ONTO_OMS_URL", "http://localhost:8080"), "OMS base URL")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table|json|diff")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Request timeout")
	return cmd
}

func escapeBranchPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func joinOrDash(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ", ")
}
