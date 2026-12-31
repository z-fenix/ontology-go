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
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func newSecurityCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "security",
		Short: "Diagnose object, property, and action security decisions",
	}
	cmd.AddCommand(newSecurityExplainCmd(stdout), newSecurityProvenanceCmd(stdout))
	return cmd
}

func newSecurityExplainCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, objectType, pk, userID, actionType, purposeCode, actor, orgID, scenarioID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "explain",
		Short: "Explain nine-layer access decisions for one object (Org -> Compass -> OpenFGA -> RestrictedView -> Markings -> Sensitivity/Cipher -> Actions -> CellMasking -> PurposeBinding)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(queryURL) == "" || strings.TrimSpace(ontology) == "" ||
				strings.TrimSpace(objectType) == "" || strings.TrimSpace(pk) == "" {
				return fmt.Errorf("--query-url, --ontology, --type, and --pk are required")
			}
			payload := map[string]any{
				"objectType": strings.TrimSpace(objectType),
				"pk":         strings.TrimSpace(pk),
			}
			if strings.TrimSpace(userID) != "" {
				payload["userId"] = strings.TrimSpace(userID)
			}
			if strings.TrimSpace(actionType) != "" {
				payload["actionType"] = strings.TrimSpace(actionType)
			}
			if strings.TrimSpace(purposeCode) != "" {
				payload["purpose"] = strings.TrimSpace(purposeCode)
			}
			body, _ := json.Marshal(payload)
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/security/explain",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(ontology)))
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
			if strings.TrimSpace(scenarioID) != "" {
				req.Header.Set("X-Onto-Scenario", strings.TrimSpace(scenarioID))
			}
			if strings.TrimSpace(purposeCode) != "" {
				req.Header.Set("X-Onto-Purpose", strings.TrimSpace(purposeCode))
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
				return fmt.Errorf("security explain failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Mode          string `json:"mode"`
				Ontology      string `json:"ontology"`
				SubjectUserID string `json:"subjectUserId"`
				ObjectType    string `json:"objectType"`
				PK            string `json:"pk"`
				Visible       bool   `json:"visible"`
				Layers        []struct {
					Layer       string `json:"layer"`
					Status      string `json:"status"`
					Summary     string `json:"summary"`
					Remediation string `json:"remediation"`
				} `json:"layers"`
				Properties []struct {
					Property       string `json:"property"`
					Decision       string `json:"decision"`
					MaskMode       string `json:"maskMode"`
					MaskedByPolicy string `json:"maskedByPolicy"`
					MaskBypassedBy string `json:"maskBypassedBy"`
				} `json:"properties"`
				Actions []struct {
					ActionType  string   `json:"actionType"`
					Allowed     bool     `json:"allowed"`
					Reasons     []string `json:"reasons"`
					Remediation string   `json:"remediation"`
				} `json:"actions"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Security Explain [%s] %s/%s for user=%s -> visible=%t\n",
				out.Mode, out.ObjectType, out.PK, out.SubjectUserID, out.Visible)
			for _, l := range out.Layers {
				fmt.Fprintf(stdout, "  %-30s [%-14s] %s\n", l.Layer, l.Status, l.Summary)
				if l.Remediation != "" {
					fmt.Fprintf(stdout, "    -> remediation: %s\n", l.Remediation)
				}
			}
			for _, pr := range out.Properties {
				if pr.Decision == "MASKED_ABAC" || pr.Decision == "REDACTED_PURPOSE" || pr.MaskBypassedBy != "" {
					extra := pr.MaskMode
					if pr.MaskBypassedBy != "" {
						extra = "bypass=" + pr.MaskBypassedBy
					} else if pr.MaskedByPolicy != "" {
						extra += " (" + pr.MaskedByPolicy + ")"
					}
					fmt.Fprintf(stdout, "  Property %-22s [%-16s] %s\n", pr.Property, pr.Decision, extra)
				}
			}
			for _, a := range out.Actions {
				state := "ALLOW"
				if !a.Allowed {
					state = "DENY"
				}
				fmt.Fprintf(stdout, "  Action %-24s [%-5s] %s\n", a.ActionType, state, strings.Join(a.Reasons, "; "))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().StringVar(&objectType, "type", "", "Object type apiName")
	cmd.Flags().StringVar(&pk, "pk", "", "Object primary key")
	cmd.Flags().StringVar(&userID, "user", "", "Optional target user ID (administrators only)")
	cmd.Flags().StringVar(&actionType, "action", "", "Optional ActionType apiName")
	cmd.Flags().StringVar(&purposeCode, "purpose", "", "Optional PBAC compliance purpose code (X-Onto-Purpose)")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "Optional Scenario ID header")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newSecurityProvenanceCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, objectType, pk, purposeCode, actor, orgID, scenarioID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "provenance",
		Short: "Inspect cell-level write provenance per visible property of an object",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(queryURL) == "" || strings.TrimSpace(ontology) == "" ||
				strings.TrimSpace(objectType) == "" || strings.TrimSpace(pk) == "" {
				return fmt.Errorf("--query-url, --ontology, --type, and --pk are required")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/%s/provenance",
				strings.TrimRight(queryURL, "/"),
				url.PathEscape(strings.TrimSpace(ontology)),
				url.PathEscape(strings.TrimSpace(objectType)),
				url.PathEscape(strings.TrimSpace(pk)))
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return err
			}
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if strings.TrimSpace(scenarioID) != "" {
				req.Header.Set("X-Onto-Scenario", strings.TrimSpace(scenarioID))
			}
			if strings.TrimSpace(purposeCode) != "" {
				req.Header.Set("X-Onto-Purpose", strings.TrimSpace(purposeCode))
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
				return fmt.Errorf("object provenance failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Ontology        string `json:"ontology"`
				OntologyVersion int64  `json:"ontologyVersion"`
				ObjectType      string `json:"objectType"`
				PK              string `json:"pk"`
				Version         int64  `json:"version"`
				Properties      map[string]struct {
					Source     string `json:"source"`
					Actor      string `json:"actor"`
					ActionRID  string `json:"actionRid"`
					SourceID   string `json:"sourceId"`
					PipelineID string `json:"pipelineId"`
					Version    int64  `json:"version"`
					UpdatedAt  string `json:"updatedAt"`
				} `json:"properties"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Provenance %s/%s (v%d)\n", out.ObjectType, out.PK, out.OntologyVersion)
			keys := make([]string, 0, len(out.Properties))
			for k := range out.Properties {
				keys = append(keys, k)
			}
			for i := 0; i < len(keys); i++ {
				for j := i + 1; j < len(keys); j++ {
					if keys[j] < keys[i] {
						keys[i], keys[j] = keys[j], keys[i]
					}
				}
			}
			for _, k := range keys {
				p := out.Properties[k]
				origin := p.Source
				if p.SourceID != "" {
					origin += ":" + p.SourceID
				} else if p.PipelineID != "" {
					origin += ":" + p.PipelineID
				}
				fmt.Fprintf(stdout, "  %-24s source=%s actor=%s updated=%s\n", k, origin, p.Actor, p.UpdatedAt)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().StringVar(&objectType, "type", "", "Object type apiName")
	cmd.Flags().StringVar(&pk, "pk", "", "Object primary key")
	cmd.Flags().StringVar(&purposeCode, "purpose", "", "Optional PBAC compliance purpose code (X-Onto-Purpose)")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "Optional Scenario ID header")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}
