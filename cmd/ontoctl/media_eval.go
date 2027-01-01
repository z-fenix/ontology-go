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

	"github.com/acme/ontology/internal/tenant"
)

func newMediaCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "media",
		Short: "Manage governed Media Sets and document extraction golden evaluations",
	}
	evalCmd := &cobra.Command{
		Use:   "eval",
		Short: "Manage and run MediaSet document extraction golden evaluation suites (MediaEval)",
	}
	evalCmd.AddCommand(
		newMediaEvalSuitesCmd(stdout, stderr),
		newMediaEvalCreateSuiteCmd(stdout, stderr),
		newMediaEvalAddCaseCmd(stdout, stderr),
		newMediaEvalRunCmd(stdout, stderr),
		newMediaEvalRunsCmd(stdout, stderr),
	)
	cmd.AddCommand(evalCmd)
	return cmd
}

func doMediaEvalHTTP(ctx context.Context, timeout time.Duration, method, endpoint string, body any, actor, orgID string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(cctx, method, endpoint, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if orgID != "" {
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

func newMediaEvalSuitesCmd(stdout, _ io.Writer) *cobra.Command {
	var queryURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "suites <ontology> <mediaSetId>",
		Short: "List MediaEval golden extraction suites",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			ep := fmt.Sprintf("%s/api/v1/ontologies/%s/media-sets/%s/evals/suites",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := doMediaEvalHTTP(cmd.Context(), timeout, http.MethodGet, ep, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Suites []struct {
					ID               string  `json:"id"`
					Name             string  `json:"name"`
					ExtractionMode   string  `json:"extractionMode"`
					TargetActionType string  `json:"targetActionType"`
					NumericTolerance float64 `json:"numericTolerance"`
				} `json:"suites"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tMODE\tACTION\tTOLERANCE")
			for _, s := range out.Suites {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%.4f\n", s.ID, s.Name, s.ExtractionMode, s.TargetActionType, s.NumericTolerance)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newMediaEvalCreateSuiteCmd(stdout, _ io.Writer) *cobra.Command {
	var queryURL, name, actionType, mode, pipelineID, desc, actor, orgID string
	var tol float64
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "create-suite <ontology> <mediaSetId>",
		Short: "Create a MediaEval golden extraction suite",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			ep := fmt.Sprintf("%s/api/v1/ontologies/%s/media-sets/%s/evals/suites",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := doMediaEvalHTTP(cmd.Context(), timeout, http.MethodPost, ep, map[string]any{
				"name":             name,
				"description":      desc,
				"pipelineId":       pipelineID,
				"extractionMode":   mode,
				"targetActionType": actionType,
				"numericTolerance": tol,
			}, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "created MediaEval suite %s (%s)\n", out.ID, out.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&name, "name", "", "suite name")
	cmd.Flags().StringVar(&actionType, "action", "", "target ActionType apiName")
	cmd.Flags().StringVar(&mode, "mode", "SINGLE", "extraction mode (SINGLE | SUBGRAPH)")
	cmd.Flags().StringVar(&pipelineID, "pipeline", "", "optional pipeline ID")
	cmd.Flags().StringVar(&desc, "description", "", "suite description")
	cmd.Flags().Float64Var(&tol, "tolerance", 0.001, "numeric comparison tolerance")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newMediaEvalAddCaseCmd(stdout, _ io.Writer) *cobra.Command {
	var queryURL, docID, name, expectedJSON, childrenJSON, replayJSON, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "add-case <ontology> <mediaSetId> <suiteId>",
		Short: "Add a labeled golden case to a MediaEval suite",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			payload := map[string]any{"documentId": docID, "name": name}
			if strings.TrimSpace(expectedJSON) != "" {
				var ef map[string]any
				if err := json.Unmarshal([]byte(expectedJSON), &ef); err != nil {
					return fmt.Errorf("invalid --expected-fields JSON: %w", err)
				}
				payload["expectedFields"] = ef
			}
			if strings.TrimSpace(childrenJSON) != "" {
				var ec []any
				if err := json.Unmarshal([]byte(childrenJSON), &ec); err != nil {
					return fmt.Errorf("invalid --expected-children JSON: %w", err)
				}
				payload["expectedChildren"] = ec
			}
			if strings.TrimSpace(replayJSON) != "" {
				var rf map[string]any
				if err := json.Unmarshal([]byte(replayJSON), &rf); err != nil {
					return fmt.Errorf("invalid --replay-fixture JSON: %w", err)
				}
				payload["replayFixture"] = rf
			}
			ep := fmt.Sprintf("%s/api/v1/ontologies/%s/media-sets/%s/evals/suites/%s/cases",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]), url.PathEscape(args[2]))
			raw, err := doMediaEvalHTTP(cmd.Context(), timeout, http.MethodPost, ep, payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "added MediaEval case %s (%s)\n", out.ID, out.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&docID, "document", "", "media document ID")
	cmd.Flags().StringVar(&name, "name", "", "case name")
	cmd.Flags().StringVar(&expectedJSON, "expected-fields", "{}", "golden expectedFields JSON object")
	cmd.Flags().StringVar(&childrenJSON, "expected-children", "", "optional golden expectedChildren JSON array")
	cmd.Flags().StringVar(&replayJSON, "replay-fixture", "", "optional deterministic replayFixture JSON object")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newMediaEvalRunCmd(stdout, _ io.Writer) *cobra.Command {
	var queryURL, providerMode, pipelineID, actor, orgID string
	var models []string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "run <ontology> <mediaSetId> <suiteId>",
		Short: "Run a MediaEval golden evaluation matrix",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			ep := fmt.Sprintf("%s/api/v1/ontologies/%s/media-sets/%s/evals/suites/%s/run",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]), url.PathEscape(args[2]))
			raw, err := doMediaEvalHTTP(cmd.Context(), timeout, http.MethodPost, ep, map[string]any{
				"pipelineId":   pipelineID,
				"providerMode": providerMode,
				"models":       models,
			}, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ID                string  `json:"id"`
				OverallPrecision  float64 `json:"overallPrecision"`
				OverallRecall     float64 `json:"overallRecall"`
				OverallF1         float64 `json:"overallF1"`
				BestModel         string  `json:"bestModel"`
				BestPromptVariant string  `json:"bestPromptVariant"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "MediaEval run %s: precision=%.4f recall=%.4f f1=%.4f (best=%s/%s)\n",
				out.ID, out.OverallPrecision, out.OverallRecall, out.OverallF1, out.BestModel, out.BestPromptVariant)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&providerMode, "mode", "replay", "provider mode (replay | live)")
	cmd.Flags().StringVar(&pipelineID, "pipeline", "", "optional pipeline ID to associate with this run")
	cmd.Flags().StringSliceVar(&models, "model", nil, "candidate vision model(s)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "HTTP request timeout")
	return cmd
}

func newMediaEvalRunsCmd(stdout, _ io.Writer) *cobra.Command {
	var queryURL, suiteID, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "runs <ontology> <mediaSetId>",
		Short: "List historical MediaEval runs",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			ep := fmt.Sprintf("%s/api/v1/ontologies/%s/media-sets/%s/evals/runs",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			if strings.TrimSpace(suiteID) != "" {
				ep += "?suiteId=" + url.QueryEscape(suiteID)
			}
			raw, err := doMediaEvalHTTP(cmd.Context(), timeout, http.MethodGet, ep, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Runs []struct {
					ID               string  `json:"id"`
					SuiteID          string  `json:"suiteId"`
					ProviderMode     string  `json:"providerMode"`
					OverallPrecision float64 `json:"overallPrecision"`
					OverallRecall    float64 `json:"overallRecall"`
					OverallF1        float64 `json:"overallF1"`
					BestModel        string  `json:"bestModel"`
				} `json:"runs"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSUITE\tMODE\tPRECISION\tRECALL\tF1\tBEST_MODEL")
			for _, r := range out.Runs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%.4f\t%.4f\t%.4f\t%s\n", r.ID, r.SuiteID, r.ProviderMode, r.OverallPrecision, r.OverallRecall, r.OverallF1, r.BestModel)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&suiteID, "suite", "", "optional suite ID filter")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}
