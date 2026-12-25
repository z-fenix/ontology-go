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

func newHealthCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "health",
		Short: "Inspect Data Health checks, trigger sweeps, and grant emergency circuit-breaker overrides",
	}
	cmd.AddCommand(
		newHealthStatusCmd(stdout, stderr),
		newHealthRunCmd(stdout, stderr),
		newHealthCircuitOverrideCmd(stdout, stderr),
	)
	return cmd
}

func callOMSHealth(ctx context.Context, timeout time.Duration, method, endpoint string, body []byte, justification, actor, orgID string) ([]byte, error) {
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
		req.Header.Set(audit.HeaderJustification, strings.TrimSpace(justification))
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

func newHealthStatusCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL   string
		ontology string
		actor    string
		orgID    string
		asJSON   bool
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show latest Data Health status, open circuit breakers, and active single-use overrides",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms-url is required (or set $ONTO_OMS_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			ep := strings.TrimRight(omsURL, "/") + "/api/v1/ontologies/" + url.PathEscape(ontology) + "/health"
			raw, err := callOMSHealth(cmd.Context(), timeout, http.MethodGet, ep, nil, "", actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = fmt.Fprintln(stdout, string(raw))
				return err
			}
			var rep struct {
				Ontology       string `json:"ontology"`
				OverallStatus  string `json:"overallStatus"`
				CircuitOpen    bool   `json:"circuitOpen"`
				HealthyCount   int    `json:"healthyCount"`
				WarningCount   int    `json:"warningCount"`
				UnhealthyCount int    `json:"unhealthyCount"`
				Objects        []struct {
					ObjectType  string `json:"objectType"`
					Status      string `json:"status"`
					CircuitOpen bool   `json:"circuitOpen"`
					Checks      []struct {
						CheckName   string `json:"checkName"`
						CheckKind   string `json:"checkKind"`
						Status      string `json:"status"`
						OnFailure   string `json:"onFailure"`
						CircuitOpen bool   `json:"circuitOpen"`
					} `json:"checks"`
				} `json:"objects"`
			}
			if err := json.Unmarshal(raw, &rep); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Ontology: %s  Status: %s  CircuitOpen: %t  (healthy=%d warning=%d unhealthy=%d)\n",
				rep.Ontology, rep.OverallStatus, rep.CircuitOpen, rep.HealthyCount, rep.WarningCount, rep.UnhealthyCount)
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "OBJECT_TYPE\tCHECK\tKIND\tSTATUS\tON_FAILURE\tCIRCUIT_OPEN")
			for _, obj := range rep.Objects {
				for _, chk := range obj.Checks {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%t\n",
						obj.ObjectType, chk.CheckName, chk.CheckKind, chk.Status, chk.OnFailure, chk.CircuitOpen)
				}
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms-url", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology API name")
	cmd.Flags().StringVar(&actor, "actor", "", "dev actor header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP timeout")
	return cmd
}

func newHealthRunCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL     string
		ontology   string
		objectType string
		actor      string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Execute declarative Data Health checks immediately",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms-url is required (or set $ONTO_OMS_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			ep := strings.TrimRight(omsURL, "/") + "/api/v1/ontologies/" + url.PathEscape(ontology) + "/health/run"
			if strings.TrimSpace(objectType) != "" {
				ep += "?objectType=" + url.QueryEscape(strings.TrimSpace(objectType))
			}
			raw, err := callOMSHealth(cmd.Context(), timeout, http.MethodPost, ep, nil, "", actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = fmt.Fprintln(stdout, string(raw))
				return err
			}
			var rep struct {
				OverallStatus string `json:"overallStatus"`
				CircuitOpen   bool   `json:"circuitOpen"`
				TotalChecks   int    `json:"totalChecks"`
			}
			_ = json.Unmarshal(raw, &rep)
			_, err = fmt.Fprintf(stdout, "Health run finished: status=%s totalChecks=%d circuitOpen=%t\n",
				rep.OverallStatus, rep.TotalChecks, rep.CircuitOpen)
			return err
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms-url", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology API name")
	cmd.Flags().StringVar(&objectType, "object-type", "", "optional single ObjectType to evaluate")
	cmd.Flags().StringVar(&actor, "actor", "", "dev actor header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newHealthCircuitOverrideCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		omsURL           string
		ontology         string
		objectType       string
		checkName        string
		targetKind       string
		targetID         string
		justification    string
		expiresInMinutes int
		actor            string
		orgID            string
		asJSON           bool
		timeout          time.Duration
	)
	cmd := &cobra.Command{
		Use:   "circuit-override",
		Short: "Grant a single-use emergency bypass for an open Data Health BLOCK_DOWNSTREAM circuit breaker",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms-url is required (or set $ONTO_OMS_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			if strings.TrimSpace(objectType) == "" {
				return fmt.Errorf("--object-type is required")
			}
			payload := map[string]any{
				"objectType":       strings.TrimSpace(objectType),
				"checkName":        strings.TrimSpace(checkName),
				"targetKind":       strings.ToUpper(strings.TrimSpace(targetKind)),
				"targetId":         strings.TrimSpace(targetID),
				"justification":    strings.TrimSpace(justification),
				"expiresInMinutes": expiresInMinutes,
			}
			body, _ := json.Marshal(payload)
			ep := strings.TrimRight(omsURL, "/") + "/api/v1/ontologies/" + url.PathEscape(ontology) + "/health/circuit-override"
			raw, err := callOMSHealth(cmd.Context(), timeout, http.MethodPost, ep, body, justification, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = fmt.Fprintln(stdout, string(raw))
				return err
			}
			var res struct {
				Override struct {
					ID         string `json:"id"`
					ObjectType string `json:"objectType"`
					ExpiresAt  string `json:"expiresAt"`
				} `json:"override"`
				CheckpointID   string `json:"checkpointId"`
				ReopenedEvents int64  `json:"reopenedEvents"`
			}
			_ = json.Unmarshal(raw, &res)
			_, err = fmt.Fprintf(stdout, "Granted single-use circuit override %s for %s (checkpoint=%s, reopenedEvents=%d, expiresAt=%s)\n",
				res.Override.ID, res.Override.ObjectType, res.CheckpointID, res.ReopenedEvents, res.Override.ExpiresAt)
			return err
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms-url", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology API name")
	cmd.Flags().StringVar(&objectType, "object-type", "", "ObjectType with open circuit breaker")
	cmd.Flags().StringVar(&checkName, "check", "", "optional specific checkName to override")
	cmd.Flags().StringVar(&targetKind, "target-kind", "", "optional target kind (PIPELINE or MATERIALIZATION)")
	cmd.Flags().StringVar(&targetID, "target-id", "", "optional specific pipeline/materialization ID")
	cmd.Flags().StringVar(&justification, "justification", "", "mandatory Checkpoints justification (>=10 chars)")
	cmd.Flags().IntVar(&expiresInMinutes, "expires-in-minutes", 60, "override expiry window in minutes (1..1440)")
	cmd.Flags().StringVar(&actor, "actor", "", "dev actor header")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP timeout")
	return cmd
}
