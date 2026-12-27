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
	cmd.AddCommand(newSecurityExplainCmd(stdout))
	return cmd
}

func newSecurityExplainCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, objectType, pk, userID, actionType, actor, orgID, scenarioID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "explain",
		Short: "Explain seven-layer access decisions for one object (Org -> Compass -> OpenFGA -> RestrictedView -> Markings -> Sensitivity/Cipher -> Actions)",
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
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "Optional Scenario ID header")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}
