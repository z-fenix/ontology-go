package main

import (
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

	"github.com/acme/ontology/internal/tenant"
)

type usageConsumerDTO struct {
	ConsumerID string `json:"consumerId"`
	ReadCount  int64  `json:"readCount"`
	WriteCount int64  `json:"writeCount"`
	ErrorCount int64  `json:"errorCount"`
	TotalCalls int64  `json:"totalCalls"`
}

type usageItemDTO struct {
	AssetKind        string             `json:"assetKind"`
	AssetName        string             `json:"assetName"`
	PropertyName     string             `json:"propertyName,omitempty"`
	Status           string             `json:"status,omitempty"`
	DeprecatedReason string             `json:"deprecatedReason,omitempty"`
	ReplacedBy       string             `json:"replacedBy,omitempty"`
	SunsetAt         string             `json:"sunsetAt,omitempty"`
	ReadCount        int64              `json:"readCount"`
	WriteCount       int64              `json:"writeCount"`
	ErrorCount       int64              `json:"errorCount"`
	TotalCalls       int64              `json:"totalCalls"`
	Consumers        []usageConsumerDTO `json:"consumers"`
}

type usageResponseDTO struct {
	Ontology               string         `json:"ontology"`
	Days                   int            `json:"days"`
	SinceDate              string         `json:"sinceDate"`
	TotalReads             int64          `json:"totalReads"`
	TotalWrites            int64          `json:"totalWrites"`
	TotalErrors            int64          `json:"totalErrors"`
	ActiveConsumers        int            `json:"activeConsumers"`
	DeprecatedActiveAssets int            `json:"deprecatedActiveAssets"`
	Items                  []usageItemDTO `json:"items"`
}

func newUsageCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL         string
		ontology       string
		days           int
		kind           string
		consumer       string
		deprecatedOnly bool
		asJSON         bool
		actor          string
		orgID          string
		timeout        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "usage [ontology]",
		Short: "Inspect runtime asset usage telemetry, active consumers, and deprecation sunset readiness",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ont := strings.TrimSpace(ontology)
			if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
				ont = strings.TrimSpace(args[0])
			}
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms-url is required (or set $ONTO_OMS_URL)")
			}
			if ont == "" {
				return fmt.Errorf("ontology name is required (positional arg, --ontology, or $ONTO_ONTOLOGY)")
			}
			if days < 1 || days > 365 {
				return fmt.Errorf("--days must be between 1 and 365")
			}

			q := url.Values{}
			q.Set("days", strconv.Itoa(days))
			if strings.TrimSpace(kind) != "" {
				q.Set("assetKind", strings.TrimSpace(kind))
			}
			if strings.TrimSpace(consumer) != "" {
				q.Set("consumerId", strings.TrimSpace(consumer))
			}
			ep := strings.TrimRight(omsURL, "/") + "/api/v1/ontologies/" + url.PathEscape(ont) + "/usage?" + q.Encode()

			req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, ep, nil)
			if err != nil {
				return err
			}
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			req.Header.Set("X-Onto-Client", "ontoctl/usage")
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := (&http.Client{Timeout: timeout}).Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
			}

			var parsed usageResponseDTO
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return fmt.Errorf("decode usage response: %w", err)
			}
			if deprecatedOnly {
				filtered := make([]usageItemDTO, 0, len(parsed.Items))
				for _, it := range parsed.Items {
					if strings.EqualFold(it.Status, "DEPRECATED") {
						filtered = append(filtered, it)
					}
				}
				parsed.Items = filtered
			}
			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(parsed)
			}

			fmt.Fprintf(stdout, "Ontology: %s | Window: %dd (since %s) | Reads: %d | Writes: %d | Errors: %d | Consumers: %d | Active Deprecated: %d\n",
				parsed.Ontology, parsed.Days, parsed.SinceDate, parsed.TotalReads, parsed.TotalWrites, parsed.TotalErrors, parsed.ActiveConsumers, parsed.DeprecatedActiveAssets)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "KIND\tASSET\tSTATUS\tSUNSET\tREADS\tWRITES\tERRORS\tTOP CONSUMERS")
			for _, it := range parsed.Items {
				asset := it.AssetName
				if it.PropertyName != "" {
					asset += "." + it.PropertyName
				}
				st := it.Status
				if st == "" {
					st = "ACTIVE"
				}
				sunset := it.SunsetAt
				if sunset == "" {
					sunset = "-"
				}
				var top []string
				for i, c := range it.Consumers {
					if i >= 3 {
						break
					}
					top = append(top, fmt.Sprintf("%s(%d)", c.ConsumerID, c.TotalCalls))
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
					it.AssetKind, asset, st, sunset, it.ReadCount, it.WriteCount, it.ErrorCount, strings.Join(top, ", "))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms-url", os.Getenv("ONTO_OMS_URL"), "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology apiName (default $ONTO_ONTOLOGY)")
	cmd.Flags().IntVar(&days, "days", 14, "Lookback window in days (1..365)")
	cmd.Flags().StringVar(&kind, "kind", "", "Filter by asset kind (ObjectType|Property|InterfaceType|LinkType|ActionType|FunctionType)")
	cmd.Flags().StringVar(&consumer, "consumer", "", "Filter by X-Onto-Client consumer ID")
	cmd.Flags().BoolVar(&deprecatedOnly, "deprecated-only", false, "Only display DEPRECATED assets with telemetry")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output raw JSON")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Tenant organization ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}
