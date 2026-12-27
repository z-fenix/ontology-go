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
		Short: "Inspect cross-ontology federation contracts, upstream providers, and downstream consumers",
	}
	cmd.AddCommand(newFederationDependenciesCmd(stdout))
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
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "; ")
}
