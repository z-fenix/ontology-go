package main

import (
	"bytes"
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

	"github.com/acme/ontology/internal/query"
)

func newQuiverCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quiver",
		Short: "Manage server-persisted and shared Quiver analysis boards",
	}
	cmd.AddCommand(
		newQuiverListCmd(stdout),
		newQuiverGetCmd(stdout),
		newQuiverCreateCmd(stdout),
		newQuiverShareCmd(stdout),
		newQuiverDeleteCmd(stdout),
		newQuiverCorrelateCmd(stdout),
		newQuiverForecastCmd(stdout),
		newQuiverEventsOverlayCmd(stdout),
	)
	return cmd
}

func newQuiverListCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL   string
		search     string
		visibility string
		actor      string
		groups     string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list <ontology>",
		Short: "List Quiver analysis boards visible to the caller",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			qs := url.Values{}
			if search != "" {
				qs.Set("q", search)
			}
			if visibility != "" {
				qs.Set("visibility", visibility)
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards", strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			if enc := qs.Encode(); enc != "" {
				endpoint += "?" + enc
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Data []query.QuiverBoard `json:"data"`
			}
			_ = json.Unmarshal(raw, &wrap)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tCARDS\tVISIBILITY\tROLE\tOWNER")
			for _, b := range wrap.Data {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", b.ID, b.Name, len(b.Cards), b.Visibility, b.MyRole, b.CreatedBy)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&search, "q", "", "search board name or description")
	cmd.Flags().StringVar(&visibility, "visibility", "", "filter by visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverGetCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "get <ontology> <boardId>",
		Short: "Get one server-persisted Quiver board as JSON",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverCreateCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL    string
		name        string
		description string
		visibility  string
		cardsFile   string
		actor       string
		groups      string
		orgID       string
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create <ontology>",
		Short: "Create a server-persisted Quiver analysis board",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("--name is required")
			}
			var cards []map[string]any
			if cardsFile != "" {
				rawCards, err := os.ReadFile(cardsFile)
				if err != nil {
					return fmt.Errorf("read --cards-file: %w", err)
				}
				if err := json.Unmarshal(rawCards, &cards); err != nil {
					return fmt.Errorf("parse --cards-file JSON array: %w", err)
				}
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards", strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]))
			req := query.CreateQuiverBoardRequest{
				Name:        name,
				Description: description,
				Visibility:  visibility,
				Cards:       cards,
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&name, "name", "", "board name (required)")
	cmd.Flags().StringVar(&description, "description", "", "board description")
	cmd.Flags().StringVar(&visibility, "visibility", "PRIVATE", "visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringVar(&cardsFile, "cards-file", "", "optional JSON file containing cards array")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverShareCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL   string
		visibility string
		grants     []string
		actor      string
		groups     string
		orgID      string
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "share <ontology> <boardId>",
		Short: "Replace share ACL entries and visibility on a Quiver board",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			shares := make([]query.QuiverBoardShare, 0, len(grants))
			for _, g := range grants {
				parts := strings.Split(g, ":")
				if len(parts) != 3 {
					return fmt.Errorf("invalid --grant %q (expected USER|GROUP:principalId:VIEWER|EDITOR|OWNER)", g)
				}
				shares = append(shares, query.QuiverBoardShare{
					PrincipalKind: parts[0],
					PrincipalID:   parts[1],
					Role:          parts[2],
				})
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards/%s/shares",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			body := map[string]any{
				"shares":     shares,
				"visibility": visibility,
			}
			payload, err := json.Marshal(body)
			if err != nil {
				return err
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPut, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&visibility, "visibility", "SHARED", "visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringArrayVar(&grants, "grant", nil, "share entry as USER|GROUP:principalId:VIEWER|EDITOR|OWNER (repeatable)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverDeleteCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "delete <ontology> <boardId>",
		Short: "Delete a server-persisted Quiver board",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			if _, err := callServiceJSON(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, groups, orgID); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "deleted quiver board %s\n", args[1])
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func parseTimeSeriesRefArg(alias, raw, interval, agg string) (query.TimeSeriesFormulaRef, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 3 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" || strings.TrimSpace(parts[2]) == "" {
		return query.TimeSeriesFormulaRef{}, fmt.Errorf("invalid series spec %q (expected ObjectType:pk:property)", raw)
	}
	return query.TimeSeriesFormulaRef{
		Alias:      alias,
		ObjectType: strings.TrimSpace(parts[0]),
		PK:         strings.TrimSpace(parts[1]),
		Property:   strings.TrimSpace(parts[2]),
		Interval:   strings.TrimSpace(interval),
		Agg:        strings.TrimSpace(agg),
	}, nil
}

func newQuiverCorrelateCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		leftRaw  string
		rightRaw string
		interval string
		agg      string
		maxLag   int
		fromTS   string
		toTS     string
		actor    string
		groups   string
		orgID    string
		asJSON   bool
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "correlate <ontology>",
		Short: "Compute Pearson & Spearman cross-series lag correlation curves",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			leftRef, err := parseTimeSeriesRefArg("left", leftRaw, interval, agg)
			if err != nil {
				return fmt.Errorf("--left: %w", err)
			}
			rightRef, err := parseTimeSeriesRefArg("right", rightRaw, interval, agg)
			if err != nil {
				return fmt.Errorf("--right: %w", err)
			}
			req := query.TimeSeriesCorrelateRequest{
				Left:        leftRef,
				Right:       rightRef,
				From:        strings.TrimSpace(fromTS),
				To:          strings.TrimSpace(toTS),
				Interval:    strings.TrimSpace(interval),
				Agg:         strings.TrimSpace(agg),
				MaxLagSteps: &maxLag,
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/timeseries/correlate",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res query.TimeSeriesCorrelateResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Correlation (%s, aligned=%d): bestPearson=%.4f (lag=%d), bestSpearman=%.4f (lag=%d)\n",
				res.Interval, res.AlignedPointCount, res.BestPearson, res.BestPearsonLag, res.BestSpearman, res.BestSpearmanLag)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&leftRaw, "left", "", "left timeseries as ObjectType:pk:property (required)")
	cmd.Flags().StringVar(&rightRaw, "right", "", "right timeseries as ObjectType:pk:property (required)")
	cmd.Flags().StringVar(&interval, "interval", "1h", "bucket interval (e.g. 5m, 1h, 1d)")
	cmd.Flags().StringVar(&agg, "agg", "avg", "bucket aggregation (avg|min|max|sum|last)")
	cmd.Flags().IntVar(&maxLag, "max-lag", 12, "maximum lag steps in both directions (<= 120)")
	cmd.Flags().StringVar(&fromTS, "from", "", "window start RFC 3339 timestamp")
	cmd.Flags().StringVar(&toTS, "to", "", "window end RFC 3339 timestamp")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverForecastCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		series   string
		method   string
		horizon  int
		period   int
		damping  float64
		interval string
		agg      string
		fromTS   string
		toTS     string
		actor    string
		groups   string
		orgID    string
		asJSON   bool
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "forecast <ontology>",
		Short: "Forecast a timeseries using OLS linear or Holt-Winters with 80%/95% CI bands",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			ref, err := parseTimeSeriesRefArg("src", series, interval, agg)
			if err != nil {
				return fmt.Errorf("--series: %w", err)
			}
			step := query.TimeSeriesFormulaStep{
				Output:       "forecast",
				Op:           "forecast",
				Input:        "src",
				Method:       strings.TrimSpace(method),
				HorizonSteps: horizon,
				PeriodSteps:  period,
			}
			if damping > 0 {
				step.Damping = &damping
			}
			req := query.TimeSeriesFormulaRequest{
				Series: []query.TimeSeriesFormulaRef{ref},
				Steps:  []query.TimeSeriesFormulaStep{step},
				From:   strings.TrimSpace(fromTS),
				To:     strings.TrimSpace(toTS),
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/timeseries/formula",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res query.TimeSeriesFormulaResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "TS\tVALUE\tFORECAST\tLOWER_95\tUPPER_95")
			for _, s := range res.Series {
				if s.Alias != "forecast" {
					continue
				}
				for _, pt := range s.Points {
					if !pt.Forecast {
						continue
					}
					l95, u95 := "", ""
					if pt.Lower95 != nil {
						l95 = fmt.Sprintf("%.2f", *pt.Lower95)
					}
					if pt.Upper95 != nil {
						u95 = fmt.Sprintf("%.2f", *pt.Upper95)
					}
					fmt.Fprintf(tw, "%s\t%.2f\t%t\t%s\t%s\n", pt.Timestamp.UTC().Format(time.RFC3339), pt.Value, pt.Forecast, l95, u95)
				}
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&series, "series", "", "input timeseries as ObjectType:pk:property (required)")
	cmd.Flags().StringVar(&method, "method", "linear", "forecast method (linear|holt_winters)")
	cmd.Flags().IntVar(&horizon, "horizon", 12, "number of future steps to forecast (<= 365)")
	cmd.Flags().IntVar(&period, "period", 0, "optional seasonal period steps for holt_winters")
	cmd.Flags().Float64Var(&damping, "damping", 0, "optional trend damping factor in (0, 1] for holt_winters")
	cmd.Flags().StringVar(&interval, "interval", "1h", "bucket interval")
	cmd.Flags().StringVar(&agg, "agg", "avg", "bucket aggregation")
	cmd.Flags().StringVar(&fromTS, "from", "", "window start RFC 3339 timestamp")
	cmd.Flags().StringVar(&toTS, "to", "", "window end RFC 3339 timestamp")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverEventsOverlayCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL       string
		objectType     string
		pk             string
		fromTS         string
		toTS           string
		properties     []string
		includeActions bool
		limit          int
		actor          string
		groups         string
		orgID          string
		asJSON         bool
		timeout        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "events-overlay <ontology>",
		Short: "Fetch security-trimmed ontology state transitions & action logs for chart overlay",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			if strings.TrimSpace(objectType) == "" || strings.TrimSpace(pk) == "" {
				return fmt.Errorf("--object-type and --pk are required")
			}
			req := query.TimeSeriesEventsOverlayRequest{
				ObjectType:     strings.TrimSpace(objectType),
				PK:             strings.TrimSpace(pk),
				From:           strings.TrimSpace(fromTS),
				To:             strings.TrimSpace(toTS),
				Properties:     properties,
				IncludeActions: &includeActions,
				Limit:          limit,
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/timeseries/events-overlay",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res query.TimeSeriesEventsOverlayResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "TS\tKIND\tACTOR\tSUMMARY")
			for _, ev := range res.Events {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", ev.Timestamp.UTC().Format(time.RFC3339), ev.Kind, ev.Actor, ev.Summary)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&objectType, "object-type", "", "object type apiName (required)")
	cmd.Flags().StringVar(&pk, "pk", "", "object primary key (required)")
	cmd.Flags().StringVar(&fromTS, "from", "", "window start RFC 3339 timestamp")
	cmd.Flags().StringVar(&toTS, "to", "", "window end RFC 3339 timestamp")
	cmd.Flags().StringArrayVar(&properties, "property", nil, "restrict change events to specific property (repeatable)")
	cmd.Flags().BoolVar(&includeActions, "include-actions", true, "include action run log markers")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum overlay events")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}
