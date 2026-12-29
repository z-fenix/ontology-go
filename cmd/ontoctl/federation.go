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

	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/tenant"
)

func newFederationCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "federation",
		Short: "Inspect cross-ontology federation contracts, upstream providers, downstream consumers, and federated polymorphic queries",
	}
	cmd.AddCommand(newFederationDependenciesCmd(stdout))
	cmd.AddCommand(newFederationQueryInterfaceCmd(stdout))
	return cmd
}

func newFederationDependenciesCmd(stdout io.Writer) *cobra.Command {
	var serverURL, ontology, orgID, actor, format string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "dependencies",
		Short: "Show cross-ontology exports, imports, upstream providers, and downstream consumers",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ont := strings.TrimSpace(ontology)
			if ont == "" {
				return fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
			}
			srv := strings.TrimRight(strings.TrimSpace(serverURL), "/")
			if srv == "" {
				return fmt.Errorf("--server (or $ONTO_OMS_URL) is required")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/federation", srv, url.PathEscape(ont))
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
				return fmt.Errorf("fetch federation dependencies failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "json":
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			case "table", "":
				var out oms.FederationDependenciesResponse
				if err := json.Unmarshal(raw, &out); err != nil {
					return fmt.Errorf("parse federation response: %w", err)
				}
				fmt.Fprintf(stdout, "Ontology: %s (active v%d)\n", out.Ontology, out.Version)
				if out.Exports != nil && !out.Exports.IsEmpty() {
					fmt.Fprintf(stdout, "Exports:\n")
					if len(out.Exports.ObjectTypes) > 0 {
						fmt.Fprintf(stdout, "  objectTypes:      %s\n", strings.Join(out.Exports.ObjectTypes, ", "))
					}
					if len(out.Exports.InterfaceTypes) > 0 {
						fmt.Fprintf(stdout, "  interfaceTypes:   %s\n", strings.Join(out.Exports.InterfaceTypes, ", "))
					}
					if len(out.Exports.SharedProperties) > 0 {
						fmt.Fprintf(stdout, "  sharedProperties: %s\n", strings.Join(out.Exports.SharedProperties, ", "))
					}
					if len(out.Exports.ValueTypes) > 0 {
						fmt.Fprintf(stdout, "  valueTypes:       %s\n", strings.Join(out.Exports.ValueTypes, ", "))
					}
				} else {
					fmt.Fprintln(stdout, "Exports: (none)")
				}

				tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(stdout, "\nUpstream Providers:")
				if len(out.UpstreamProviders) == 0 {
					fmt.Fprintln(stdout, "  (none)")
				} else {
					fmt.Fprintln(tw, "  PROVIDER\tALIAS\tMIN_VERSION\tASSETS")
					for _, ref := range out.UpstreamProviders {
						fmt.Fprintf(tw, "  %s\t%s\t%d\t%s\n", ref.ProviderOntology, ref.Alias, ref.MinVersion, formatRefAssets(ref.ReferencedAssets))
					}
					_ = tw.Flush()
				}

				fmt.Fprintln(stdout, "\nDownstream Consumers:")
				if len(out.DownstreamConsumers) == 0 {
					fmt.Fprintln(stdout, "  (none)")
				} else {
					fmt.Fprintln(tw, "  CONSUMER\tVERSION\tALIAS\tMIN_VERSION\tASSETS")
					for _, ref := range out.DownstreamConsumers {
						fmt.Fprintf(tw, "  %s\tv%d\t%s\t%d\t%s\n", ref.ConsumerOntology, ref.ConsumerVersion, ref.Alias, ref.MinVersion, formatRefAssets(ref.ReferencedAssets))
					}
					_ = tw.Flush()
				}
				return nil
			default:
				return fmt.Errorf("unsupported format %q (want table|json)", format)
			}
		},
	}
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", ""), "Ontology apiName")
	cmd.Flags().StringVar(&serverURL, "server", envOrDefault("ONTO_OMS_URL", "http://localhost:8080"), "OMS base URL")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func formatRefAssets(a oms.ReferencedExportAssets) string {
	var parts []string
	if len(a.ObjectTypes) > 0 {
		parts = append(parts, "objects="+strings.Join(a.ObjectTypes, ","))
	}
	if len(a.InterfaceTypes) > 0 {
		parts = append(parts, "interfaces="+strings.Join(a.InterfaceTypes, ","))
	}
	if len(a.SharedProperties) > 0 {
		parts = append(parts, "sharedProps="+strings.Join(a.SharedProperties, ","))
	}
	if len(a.ValueTypes) > 0 {
		parts = append(parts, "valueTypes="+strings.Join(a.ValueTypes, ","))
	}
	if len(a.ReverseLinks) > 0 {
		revs := make([]string, 0, len(a.ReverseLinks))
		for _, rl := range a.ReverseLinks {
			revs = append(revs, fmt.Sprintf("%s.%s->%s(%s)", rl.ProviderObjectType, rl.ReverseNavName, rl.ConsumerObjectType, rl.Cardinality))
		}
		parts = append(parts, "reverseLinks="+strings.Join(revs, ","))
	}
	if len(a.InterfaceImplementations) > 0 {
		impls := make([]string, 0, len(a.InterfaceImplementations))
		for ifName, ots := range a.InterfaceImplementations {
			impls = append(impls, ifName+":"+strings.Join(ots, "+"))
		}
		parts = append(parts, "impls="+strings.Join(impls, ","))
	}
	if len(a.DerivedDependencies) > 0 {
		parts = append(parts, fmt.Sprintf("derivedDeps=%d", len(a.DerivedDependencies)))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "; ")
}

func newFederationQueryInterfaceCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, iface, orgID, actor, targetBranch, format string
	var pageSize int
	var includeFederated bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "query-interface",
		Short: "Run a polymorphic InterfaceSearch across local and federated ontologies",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ont := strings.TrimSpace(ontology)
			if ont == "" {
				return fmt.Errorf("--ontology (or $ONTO_ONTOLOGY) is required")
			}
			if strings.TrimSpace(iface) == "" {
				return fmt.Errorf("--interface is required")
			}
			srv := strings.TrimRight(strings.TrimSpace(queryURL), "/")
			if srv == "" {
				return fmt.Errorf("--query-url (or $ONTO_QUERY_URL) is required")
			}
			body, err := json.Marshal(map[string]any{
				"pageSize":         pageSize,
				"includeFederated": includeFederated,
			})
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/interfaces/%s/search", srv, url.PathEscape(ont), url.PathEscape(strings.TrimSpace(iface)))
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
			if strings.TrimSpace(targetBranch) != "" {
				req.Header.Set("X-Onto-Target-Branch", strings.TrimSpace(targetBranch))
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
				return fmt.Errorf("federated interface query failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "json":
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			case "table", "":
				var page struct {
					Data []struct {
						Ontology   string         `json:"ontology"`
						Type       string         `json:"type"`
						PK         string         `json:"pk"`
						Properties map[string]any `json:"properties"`
					} `json:"data"`
					OntologyVersion int64 `json:"ontologyVersion"`
				}
				if err := json.Unmarshal(raw, &page); err != nil {
					return fmt.Errorf("parse interface search response: %w", err)
				}
				fmt.Fprintf(stdout, "Interface: %s (ontology %s v%d, federated=%v, rows=%d)\n", iface, ont, page.OntologyVersion, includeFederated, len(page.Data))
				tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "ONTOLOGY\tTYPE\tPK")
				for _, row := range page.Data {
					oName := row.Ontology
					if oName == "" {
						oName = ont
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\n", oName, row.Type, row.PK)
				}
				return tw.Flush()
			default:
				return fmt.Errorf("unsupported format %q (want table|json)", format)
			}
		},
	}
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", ""), "Ontology apiName")
	cmd.Flags().StringVar(&iface, "interface", "", "InterfaceType apiName")
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&targetBranch, "target-branch", "", "Optional X-Onto-Target-Branch override (e.g. supply_ops=feat/v2)")
	cmd.Flags().BoolVar(&includeFederated, "include-federated", true, "Include authorized implementing types across federated ontologies")
	cmd.Flags().IntVar(&pageSize, "page-size", 50, "Max objects to return")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table|json")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}
