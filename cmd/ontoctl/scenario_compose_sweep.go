package main

import (
	"bytes"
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
)

func parseScalarCLIValue(raw string) any {
	s := strings.TrimSpace(raw)
	if s == "true" {
		return true
	}
	if s == "false" {
		return false
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return s
}

func newScenarioComposeCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL       string
		ontology        string
		name            string
		description     string
		visibility      string
		sources         []string
		resolutionsFile string
		actor           string
		orgID           string
		asJSON          bool
		timeout         time.Duration
	)
	cmd := &cobra.Command{
		Use:   "compose",
		Short: "Compose 2..6 same-branch CoW Scenarios (whole or cherry-picked steps) via deterministic replay",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			if len(sources) < 2 || len(sources) > 6 {
				return fmt.Errorf("--source must be provided 2..6 times (format: <scenarioId> or <scenarioId>:<actionRid1>,<actionRid2>)")
			}
			srcPayload := make([]map[string]any, 0, len(sources))
			for _, raw := range sources {
				item := strings.TrimSpace(raw)
				parts := strings.SplitN(item, ":", 2)
				sid := strings.TrimSpace(parts[0])
				if sid == "" {
					return fmt.Errorf("invalid --source %q: missing scenarioId", raw)
				}
				entry := map[string]any{"scenarioId": sid}
				if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
					var rids []string
					for _, r := range strings.Split(parts[1], ",") {
						if t := strings.TrimSpace(r); t != "" {
							rids = append(rids, t)
						}
					}
					if len(rids) > 0 {
						entry["actionRids"] = rids
					}
				}
				srcPayload = append(srcPayload, entry)
			}
			reqBody := map[string]any{
				"name":        name,
				"description": description,
				"visibility":  visibility,
				"sources":     srcPayload,
			}
			if strings.TrimSpace(resolutionsFile) != "" {
				data, err := os.ReadFile(resolutionsFile)
				if err != nil {
					return fmt.Errorf("read resolutions file: %w", err)
				}
				var parsed any
				if err := json.Unmarshal(data, &parsed); err != nil {
					return fmt.Errorf("parse resolutions JSON: %w", err)
				}
				switch x := parsed.(type) {
				case map[string]any:
					if cr, ok := x["conflictResolutions"]; ok {
						reqBody["conflictResolutions"] = cr
					} else {
						return fmt.Errorf("resolutions JSON object must contain conflictResolutions array")
					}
				case []any:
					reqBody["conflictResolutions"] = x
				default:
					return fmt.Errorf("resolutions JSON must be an array or object with conflictResolutions")
				}
			}
			body, _ := json.Marshal(reqBody)
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/scenarios/compose",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ontology))
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodPost, endpoint, body, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res struct {
				Scenario struct {
					ScenarioID string `json:"scenarioId"`
					Name       string `json:"name"`
					Status     string `json:"status"`
				} `json:"scenario"`
				ReplayedSteps     int `json:"replayedSteps"`
				ResolvedConflicts int `json:"resolvedConflicts"`
			}
			_ = json.Unmarshal(raw, &res)
			fmt.Fprintf(stdout, "Composed scenario %s (status=%s, replayedSteps=%d, resolvedConflicts=%d, name=%q)\n",
				res.Scenario.ScenarioID, res.Scenario.Status, res.ReplayedSteps, res.ResolvedConflicts, res.Scenario.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology apiName (or $ONTO_ONTOLOGY)")
	cmd.Flags().StringVar(&name, "name", "", "Name for the composed scenario")
	cmd.Flags().StringVar(&description, "description", "", "Description for the composed scenario")
	cmd.Flags().StringVar(&visibility, "visibility", "PRIVATE", "Visibility: PRIVATE | SHARED | ORG")
	cmd.Flags().StringArrayVar(&sources, "source", nil, "Source scenario (<scenarioId> or <scenarioId>:<actionRid1>,<actionRid2>); repeatable 2..6 times")
	cmd.Flags().StringVar(&resolutionsFile, "resolutions-file", "", "Optional JSON file with conflictResolutions[]")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "Request timeout")
	return cmd
}

func newScenarioSweepCmd(stdout, _ io.Writer) *cobra.Command {
	var (
		actionURL      string
		ontology       string
		actionType     string
		baseScenarioID string
		namePrefix     string
		fixedParams    []string
		gridAxes       []string
		metrics        []string
		ephemeral      bool
		persistTopK    int
		actor          string
		orgID          string
		asJSON         bool
		timeout        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "sweep",
		Short: "Run a bounded What-If parameter grid sweep (1..3 axes, <= 12 combinations) with Pareto KPI ranking",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required (or set $ONTO_ONTOLOGY)")
			}
			if strings.TrimSpace(actionType) == "" {
				return fmt.Errorf("--action is required")
			}
			if len(gridAxes) == 0 || len(gridAxes) > 3 {
				return fmt.Errorf("--grid must be provided 1..3 times (format: <param>=<v1>,<v2>,...)")
			}
			fixed := map[string]any{}
			for _, kv := range fixedParams {
				parts := strings.SplitN(kv, "=", 2)
				if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
					return fmt.Errorf("invalid --param %q (expected key=value)", kv)
				}
				fixed[strings.TrimSpace(parts[0])] = parseScalarCLIValue(parts[1])
			}
			grid := make([]map[string]any, 0, len(gridAxes))
			for _, raw := range gridAxes {
				parts := strings.SplitN(raw, "=", 2)
				if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
					return fmt.Errorf("invalid --grid %q (expected param=v1,v2,...)", raw)
				}
				vals := make([]any, 0)
				for _, item := range strings.Split(parts[1], ",") {
					vals = append(vals, parseScalarCLIValue(item))
				}
				grid = append(grid, map[string]any{"parameter": strings.TrimSpace(parts[0]), "values": vals})
			}
			metricSpecs := make([]map[string]any, 0, len(metrics))
			objectives := make([]map[string]any, 0, len(metrics))
			for _, m := range metrics {
				// Format: ObjectType.property:op[:maximize|minimize]
				parts := strings.Split(strings.TrimSpace(m), ":")
				otProp := strings.SplitN(parts[0], ".", 2)
				if len(otProp) != 2 || otProp[0] == "" || otProp[1] == "" {
					return fmt.Errorf("invalid --metric %q (expected ObjectType.property[:op[:maximize|minimize]])", m)
				}
				op := "sum"
				if len(parts) >= 2 && parts[1] != "" {
					op = parts[1]
				}
				id := otProp[0] + "." + otProp[1] + "." + op
				metricSpecs = append(metricSpecs, map[string]any{
					"id": id, "objectType": otProp[0], "property": otProp[1], "op": op,
				})
				if len(parts) >= 3 && parts[2] != "" {
					objectives = append(objectives, map[string]any{"metricId": id, "direction": parts[2]})
				}
			}

			reqBody := map[string]any{
				"namePrefix":      namePrefix,
				"baseScenarioId":  baseScenarioID,
				"actionType":      actionType,
				"fixedParameters": fixed,
				"gridParameters":  grid,
				"ephemeral":       ephemeral,
				"persistTopK":     persistTopK,
			}
			if len(metricSpecs) > 0 {
				reqBody["metrics"] = metricSpecs
			}
			if len(objectives) > 0 {
				reqBody["objectives"] = objectives
			}
			body, _ := json.Marshal(reqBody)
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/scenarios/sweep",
				strings.TrimRight(actionURL, "/"), url.PathEscape(ontology))
			raw, err := callActionAPI(cmd.Context(), timeout, http.MethodPost, endpoint, body, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res struct {
				TotalVariants int  `json:"totalVariants"`
				ValidVariants int  `json:"validVariants"`
				Ephemeral     bool `json:"ephemeral"`
				Variants      []struct {
					VariantIndex    int    `json:"variantIndex"`
					Name            string `json:"name"`
					Valid           bool   `json:"valid"`
					Status          string `json:"status"`
					ScenarioID      string `json:"scenarioId"`
					IsParetoOptimal bool   `json:"isParetoOptimal"`
					ViolatedCode    string `json:"violatedCode"`
					Metrics         []struct {
						MetricID    string  `json:"metricId"`
						ScenarioVal float64 `json:"scenarioValue"`
						Delta       float64 `json:"delta"`
					} `json:"metrics"`
				} `json:"variants"`
			}
			_ = json.Unmarshal(raw, &res)
			fmt.Fprintf(stdout, "Sweep evaluated %d variants (%d valid, ephemeral=%v)\n", res.TotalVariants, res.ValidVariants, res.Ephemeral)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "IDX\tSTATUS\tPARETO\tNAME\tKPI_SUMMARY\tSCENARIO_ID")
			for _, v := range res.Variants {
				pareto := ""
				if v.IsParetoOptimal {
					pareto = "PARETO"
				}
				kpi := v.ViolatedCode
				if v.Valid {
					parts := make([]string, 0, len(v.Metrics))
					for _, mv := range v.Metrics {
						parts = append(parts, fmt.Sprintf("%s=%.2f(%+.2f)", mv.MetricID, mv.ScenarioVal, mv.Delta))
					}
					kpi = strings.Join(parts, ", ")
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", v.VariantIndex, v.Status, pareto, v.Name, kpi, v.ScenarioID)
			}
			_ = tw.Flush()
			return nil
		},
	}
	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", os.Getenv("ONTO_ONTOLOGY"), "Ontology apiName (or $ONTO_ONTOLOGY)")
	cmd.Flags().StringVar(&actionType, "action", "", "ActionType apiName to sweep")
	cmd.Flags().StringVar(&baseScenarioID, "base-scenario", "", "Optional base Scenario ID")
	cmd.Flags().StringVar(&namePrefix, "name-prefix", "", "Optional name prefix for evaluated variants")
	cmd.Flags().StringArrayVar(&fixedParams, "param", nil, "Fixed parameter (key=value); repeatable")
	cmd.Flags().StringArrayVar(&gridAxes, "grid", nil, "Grid parameter axis (param=v1,v2,...); repeatable 1..3 times")
	cmd.Flags().StringArrayVar(&metrics, "metric", nil, "KPI metric spec (ObjectType.property[:op[:maximize|minimize]]); repeatable")
	cmd.Flags().BoolVar(&ephemeral, "ephemeral", true, "Run in memory without persisting Scenario rows (default true)")
	cmd.Flags().IntVar(&persistTopK, "persist-top-k", 0, "Persist top K Pareto/valid variants as OPEN Scenarios")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("ONTO_ACTOR"), "Actor header when using dev header auth")
	cmd.Flags().StringVar(&orgID, "org", os.Getenv("ONTO_ORG_ID"), "Organization ID header")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 25*time.Second, "Request timeout")
	return cmd
}
