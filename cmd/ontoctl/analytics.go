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

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/tenant"
)

func callAnalyticsJSON(ctx context.Context, timeout time.Duration, method, endpoint string, payload []byte, actor, groups, orgID, scenarioID string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(groups) != "" {
		req.Header.Set("X-Groups", strings.TrimSpace(groups))
	}
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
	}
	if strings.TrimSpace(scenarioID) != "" {
		req.Header.Set("X-Onto-Scenario", strings.TrimSpace(scenarioID))
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("request failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func parseNodeSeedArg(raw string) (query.GraphNodeRef, error) {
	parts := strings.SplitN(strings.TrimSpace(raw), ":", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return query.GraphNodeRef{}, fmt.Errorf("invalid seed %q (expected ObjectType:pk)", raw)
	}
	return query.GraphNodeRef{
		ObjectType: strings.TrimSpace(parts[0]),
		PK:         strings.TrimSpace(parts[1]),
	}, nil
}

func parseMotifHopArg(raw string) (query.GraphMotifHop, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) < 3 || len(parts) > 4 {
		return query.GraphMotifHop{}, fmt.Errorf("invalid --hop %q (expected FromType:link:ToType[:OUTBOUND|INBOUND|ANY])", raw)
	}
	hop := query.GraphMotifHop{
		FromType: strings.TrimSpace(parts[0]),
		Link:     strings.TrimSpace(parts[1]),
		ToType:   strings.TrimSpace(parts[2]),
	}
	if len(parts) == 4 {
		hop.Direction = strings.ToUpper(strings.TrimSpace(parts[3]))
	}
	if hop.FromType == "" || hop.Link == "" || hop.ToType == "" {
		return query.GraphMotifHop{}, fmt.Errorf("invalid --hop %q (empty component)", raw)
	}
	return hop, nil
}

func parseProcessStageArg(raw string) (objstore.ProcessStageSpec, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) < 1 || len(parts) > 3 || strings.TrimSpace(parts[0]) == "" {
		return objstore.ProcessStageSpec{}, fmt.Errorf("invalid --stage %q (expected ObjectType[:stateProperty[:linkFromPrev]])", raw)
	}
	stage := objstore.ProcessStageSpec{
		ObjectType: strings.TrimSpace(parts[0]),
	}
	if len(parts) >= 2 {
		stage.StateProperty = strings.TrimSpace(parts[1])
	}
	if len(parts) == 3 {
		stage.LinkFromPrev = strings.TrimSpace(parts[2])
	}
	return stage, nil
}

func newGraphCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "graph",
		Short: "Run security-trimmed Vertex graph topology analytics and typed motif queries",
	}
	cmd.AddCommand(newGraphAnalyticsCmd(stdout), newGraphMotifsCmd(stdout))
	return cmd
}

func newGraphAnalyticsCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL        string
		seeds           []string
		linkTypes       []string
		algorithms      []string
		maxHops         int
		maxNodes        int
		maxEdges        int
		directed        bool
		compareBaseline bool
		scenarioID      string
		actor           string
		groups          string
		orgID           string
		asJSON          bool
		timeout         time.Duration
	)
	cmd := &cobra.Command{
		Use:   "analytics <ontology>",
		Short: "Compute PageRank, Degree, Betweenness, Connected Components, and Scenario split deltas",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			if len(seeds) == 0 {
				return fmt.Errorf("at least one --seed ObjectType:pk is required")
			}
			parsedSeeds := make([]query.GraphNodeRef, 0, len(seeds))
			for _, s := range seeds {
				ref, err := parseNodeSeedArg(s)
				if err != nil {
					return err
				}
				parsedSeeds = append(parsedSeeds, ref)
			}
			req := query.GraphAnalyticsRequest{
				Seeds:           parsedSeeds,
				LinkTypes:       linkTypes,
				MaxHops:         maxHops,
				MaxNodes:        maxNodes,
				MaxEdges:        maxEdges,
				Algorithms:      algorithms,
				Directed:        directed,
				ScenarioID:      strings.TrimSpace(scenarioID),
				CompareBaseline: &compareBaseline,
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/graph/analytics",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callAnalyticsJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID, scenarioID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res query.GraphAnalyticsResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Graph Analytics: nodes=%d edges=%d components=%d", res.NodeCount, res.EdgeCount, res.ComponentCount)
			if res.BaselineComponentCount != nil && res.ComponentSplitDelta != nil {
				fmt.Fprintf(stdout, " (baseline=%d, splitDelta=%+d)", *res.BaselineComponentCount, *res.ComponentSplitDelta)
			}
			fmt.Fprintln(stdout)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "TYPE\tPK\tDEGREE\tPAGERANK\tBETWEENNESS\tCOMPONENT")
			for _, n := range res.Nodes {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%.4f\t%.4f\t%d\n",
					n.ObjectType, n.PK, n.TotalDegree, n.PageRank, n.Betweenness, n.ComponentID)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringArrayVar(&seeds, "seed", nil, "seed node as ObjectType:pk (repeatable)")
	cmd.Flags().StringArrayVar(&linkTypes, "link-type", nil, "restrict traversal to link type apiName (repeatable)")
	cmd.Flags().StringArrayVar(&algorithms, "algorithm", []string{"pagerank", "degree", "betweenness", "components"}, "algorithms to compute")
	cmd.Flags().IntVar(&maxHops, "max-hops", 3, "maximum BFS expansion hops")
	cmd.Flags().IntVar(&maxNodes, "max-nodes", 2000, "maximum subgraph nodes (<= 10000)")
	cmd.Flags().IntVar(&maxEdges, "max-edges", 10000, "maximum subgraph edges (<= 50000)")
	cmd.Flags().BoolVar(&directed, "directed", false, "treat edges as directed for centrality")
	cmd.Flags().BoolVar(&compareBaseline, "compare-baseline", true, "compare against non-scenario baseline when --scenario is set")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "optional Copy-on-Write scenario ID")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}

func newGraphMotifsCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL    string
		seeds       []string
		hops        []string
		allowCycles bool
		limit       int
		scenarioID  string
		actor       string
		groups      string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "motifs <ontology>",
		Short: "Match typed multi-hop structural motif patterns (1..5 hops)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			if len(hops) == 0 {
				return fmt.Errorf("at least one --hop FromType:link:ToType is required")
			}
			parsedHops := make([]query.GraphMotifHop, 0, len(hops))
			for _, h := range hops {
				mh, err := parseMotifHopArg(h)
				if err != nil {
					return err
				}
				parsedHops = append(parsedHops, mh)
			}
			parsedSeeds := make([]query.GraphNodeRef, 0, len(seeds))
			for _, s := range seeds {
				ref, err := parseNodeSeedArg(s)
				if err != nil {
					return err
				}
				parsedSeeds = append(parsedSeeds, ref)
			}
			req := query.GraphMotifRequest{
				Seeds:       parsedSeeds,
				Hops:        parsedHops,
				AllowCycles: allowCycles,
				Limit:       limit,
				ScenarioID:  strings.TrimSpace(scenarioID),
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/graph/motifs",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callAnalyticsJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID, scenarioID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res query.GraphMotifResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Graph Motifs: matches=%d exploredNodes=%d exploredEdges=%d\n",
				res.MatchCount, res.ExploredNodes, res.ExploredEdges)
			for i, match := range res.Paths {
				parts := make([]string, 0, len(match.Nodes))
				for _, n := range match.Nodes {
					parts = append(parts, fmt.Sprintf("%s:%s", n.ObjectType, n.PK))
				}
				fmt.Fprintf(stdout, "  [%d] %s\n", i+1, strings.Join(parts, " -> "))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringArrayVar(&seeds, "seed", nil, "optional seed node as ObjectType:pk (repeatable)")
	cmd.Flags().StringArrayVar(&hops, "hop", nil, "typed hop pattern as FromType:link:ToType[:OUTBOUND|INBOUND|ANY] (repeatable)")
	cmd.Flags().BoolVar(&allowCycles, "allow-cycles", false, "allow revisited nodes in matched paths")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum matched paths")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "optional Copy-on-Write scenario ID")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}

func newProcessCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "process",
		Short: "Run single-object and interlinked multi-object process mining with Root-Cause Lift Ratio attribution",
	}
	cmd.AddCommand(newProcessAnalyzeCmd(stdout))
	return cmd
}

func newProcessAnalyzeCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL      string
		objectType    string
		stateProperty string
		stages        []string
		rootCauses    []string
		slaSeconds    float64
		fromTS        string
		toTS          string
		scenarioID    string
		actor         string
		groups        string
		orgID         string
		asJSON        bool
		timeout       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "analyze <ontology>",
		Short: "Analyze state-machine flows, multi-object stage funnels, and SLA root-cause Lift Ratio",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			if strings.TrimSpace(objectType) == "" && len(stages) == 0 {
				return fmt.Errorf("either --object-type or at least one --stage is required")
			}
			parsedStages := make([]objstore.ProcessStageSpec, 0, len(stages))
			for _, s := range stages {
				st, err := parseProcessStageArg(s)
				if err != nil {
					return err
				}
				parsedStages = append(parsedStages, st)
			}
			body := map[string]any{}
			if strings.TrimSpace(objectType) != "" {
				body["objectType"] = strings.TrimSpace(objectType)
			}
			if strings.TrimSpace(stateProperty) != "" {
				body["stateProperty"] = strings.TrimSpace(stateProperty)
			}
			if len(parsedStages) > 0 {
				body["stages"] = parsedStages
			}
			if len(rootCauses) > 0 {
				body["rootCauseDimensions"] = rootCauses
			}
			if slaSeconds > 0 {
				body["slaThresholdSeconds"] = slaSeconds
			}
			if strings.TrimSpace(fromTS) != "" {
				body["from"] = strings.TrimSpace(fromTS)
			}
			if strings.TrimSpace(toTS) != "" {
				body["to"] = strings.TrimSpace(toTS)
			}
			payload, err := json.Marshal(body)
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/process/analyze",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callAnalyticsJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID, scenarioID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res query.ProcessAnalyzeResponse
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Process Analysis (%s.%s): cases=%d transitions=%d medianCycle=%.1fs rework=%.1f%%\n",
				res.ObjectType, res.StateProperty, res.Summary.TotalCases, res.Summary.TotalTransitions,
				res.Summary.MedianCycleSeconds, res.Summary.ReworkRate*100)
			if len(res.StageFunnel) > 0 {
				tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "STAGE\tOBJECT_TYPE\tCASES\tCONV_START\tMEDIAN_HANDOFF_S")
				for _, sf := range res.StageFunnel {
					fmt.Fprintf(tw, "%d\t%s\t%d\t%.1f%%\t%.1f\n",
						sf.StageIndex, sf.ObjectType, sf.ReachedCases, sf.ConversionFromStart*100, sf.MedianHandoffWaitSeconds)
				}
				_ = tw.Flush()
			}
			if len(res.RootCauseAttributions) > 0 {
				tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "DIMENSION\tVALUE\tSUPPORT\tVIOL_RATE\tLIFT_RATIO")
				for _, rc := range res.RootCauseAttributions {
					fmt.Fprintf(tw, "%s\t%s\t%d\t%.1f%%\t%.2fx\n",
						rc.Dimension, rc.Value, rc.SupportCount, rc.ViolationRate*100, rc.LiftRatio)
				}
				_ = tw.Flush()
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&objectType, "object-type", "", "root object type apiName")
	cmd.Flags().StringVar(&stateProperty, "state-property", "", "lifecycle state property name")
	cmd.Flags().StringArrayVar(&stages, "stage", nil, "interlinked stage as ObjectType[:stateProperty[:linkFromPrev]] (repeatable)")
	cmd.Flags().StringArrayVar(&rootCauses, "root-cause", nil, "property dimension for Lift Ratio attribution (repeatable)")
	cmd.Flags().Float64Var(&slaSeconds, "sla-seconds", 0, "SLA dwell/cycle threshold in seconds")
	cmd.Flags().StringVar(&fromTS, "from", "", "window start RFC 3339 timestamp")
	cmd.Flags().StringVar(&toTS, "to", "", "window end RFC 3339 timestamp")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "optional Copy-on-Write scenario ID")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}
