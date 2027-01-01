package pipeline

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

var (
	reNodeID        = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,48}$`)
	reSafeCol       = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)
	reSafeTbl       = regexp.MustCompile(`^(public|staging|obj)\.[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)
	reDatasetName   = regexp.MustCompile(`^[a-z][a-z0-9_]{1,62}$`)
	reBranchName    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,63}$`)
	reDuckForbidden = regexp.MustCompile(`(?i)\b(PRAGMA|ATTACH|DETACH|INSTALL|LOAD|EXPORT|IMPORT|CHECKPOINT|SECRET|FORCE|USE)\b`)
)

// ValidateReadOnlyDuckDBSQL enforces that a DAG SQL node contains a single read-only SELECT / WITH query
// without mutating SQL or DuckDB administrative / external-access commands.
func ValidateReadOnlyDuckDBSQL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("sql node requires non-empty SELECT or WITH query")
	}
	if err := spec.ValidateReadOnlyTransformSQL(trimmed); err != nil {
		return err
	}
	if m := reDuckForbidden.FindString(trimmed); m != "" {
		return fmt.Errorf("sql node forbids DuckDB administrative keyword %q", strings.ToUpper(m))
	}
	return nil
}

// CompiledDAG is the topologically ordered, validated representation of a PipelineDefinition.
type CompiledDAG struct {
	Def              *PipelineDefinition
	Order            []*PipelineNode
	ByID             map[string]*PipelineNode
	Inputs           map[string][]string // nodeID -> upstream nodeIDs
	Outputs          map[string][]string // nodeID -> downstream nodeIDs
	OutputNode       *PipelineNode       // primary OBJECT_TYPE output (or first output) for compatibility
	OutputNodes      []*PipelineNode     // all OUTPUT nodes in topological order
	ExpectationNodes []*PipelineNode
	DataTerminalNode *PipelineNode // last SQL-producing node before/at OUTPUT
}

// RequiresRunner reports whether this DAG uses features exclusive to the standalone DuckDB/Iceberg pipeline-runner.
func (d *CompiledDAG) RequiresRunner() bool {
	if d == nil {
		return false
	}
	if len(d.OutputNodes) > 1 {
		return true
	}
	for _, n := range d.Order {
		switch n.Kind {
		case NodeSQL, NodePython, NodeTransform, NodeAIPLogic:
			return true
		case NodeSource:
			sk := strings.ToUpper(strings.TrimSpace(n.Config.SourceKind))
			if sk == "CONNECTOR" || sk == "ICEBERG_DATASET" {
				return true
			}
		case NodeOutput:
			tk := strings.ToUpper(strings.TrimSpace(n.Config.TargetKind))
			if tk == TargetIcebergDataset {
				return true
			}
		}
	}
	return false
}

// ValidateAndSortDAG validates DAG acyclicity, node schemas, identifiers, and ontology bindings.
func ValidateAndSortDAG(def *PipelineDefinition, ont *spec.CompiledOntology) (*CompiledDAG, error) {
	if def == nil {
		return nil, fmt.Errorf("pipeline definition is nil")
	}
	if strings.TrimSpace(def.APIName) == "" {
		return nil, fmt.Errorf("pipeline apiName is required")
	}
	if len(def.Nodes) == 0 {
		return nil, fmt.Errorf("pipeline must contain at least one node")
	}
	if def.ScheduleCron != "" {
		// The descriptors the parser also knows (@every, @hourly) are left out: @every has no fixed ticks.
		if _, err := cron.ParseStandard(def.ScheduleCron); err != nil || len(strings.Fields(def.ScheduleCron)) != 5 {
			return nil, fmt.Errorf("scheduleCron %q is not a 5-field cron expression", def.ScheduleCron)
		}
	}
	if lb, err := parseLookback(def.WatermarkLookback); err != nil {
		return nil, err
	} else if lb.on() && strings.TrimSpace(def.WatermarkColumn) == "" {
		return nil, fmt.Errorf("watermarkLookback needs a watermarkColumn")
	}

	byID := make(map[string]*PipelineNode, len(def.Nodes))
	inDeg := make(map[string]int, len(def.Nodes))
	inputs := make(map[string][]string, len(def.Nodes))
	outputs := make(map[string][]string, len(def.Nodes))

	for i := range def.Nodes {
		n := &def.Nodes[i]
		if !reNodeID.MatchString(n.ID) {
			return nil, fmt.Errorf("invalid node id %q (must match %s)", n.ID, reNodeID.String())
		}
		if _, dup := byID[n.ID]; dup {
			return nil, fmt.Errorf("duplicate node id %q", n.ID)
		}
		byID[n.ID] = n
		inDeg[n.ID] = 0
	}

	edgeSeen := map[string]bool{}
	for _, e := range def.Edges {
		if _, ok := byID[e.Source]; !ok {
			return nil, fmt.Errorf("edge %q references unknown source node %q", e.ID, e.Source)
		}
		if _, ok := byID[e.Target]; !ok {
			return nil, fmt.Errorf("edge %q references unknown target node %q", e.ID, e.Target)
		}
		if e.Source == e.Target {
			return nil, fmt.Errorf("self-loop edge on node %q is forbidden", e.Source)
		}
		key := e.Source + "->" + e.Target
		if edgeSeen[key] {
			continue
		}
		edgeSeen[key] = true
		outputs[e.Source] = append(outputs[e.Source], e.Target)
		inputs[e.Target] = append(inputs[e.Target], e.Source)
		inDeg[e.Target]++
	}

	// Deterministic Kahn topological sort.
	queue := make([]string, 0, len(def.Nodes))
	for _, n := range def.Nodes {
		if inDeg[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	sort.Strings(queue)

	order := make([]*PipelineNode, 0, len(def.Nodes))
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		order = append(order, byID[cur])
		nexts := append([]string(nil), outputs[cur]...)
		sort.Strings(nexts)
		for _, nxt := range nexts {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
				sort.Strings(queue)
			}
		}
	}
	if len(order) != len(def.Nodes) {
		return nil, fmt.Errorf("pipeline DAG contains a cycle")
	}

	dag := &CompiledDAG{
		Def:     def,
		Order:   order,
		ByID:    byID,
		Inputs:  inputs,
		Outputs: outputs,
	}

	// Validate each node's semantics and input arity.
	seenOutputTargets := map[string]string{}
	for _, n := range order {
		ups := inputs[n.ID]
		switch n.Kind {
		case NodeSource:
			if len(ups) > 0 {
				return nil, fmt.Errorf("SOURCE node %q cannot have upstream inputs", n.ID)
			}
			sk := strings.ToUpper(strings.TrimSpace(n.Config.SourceKind))
			if sk == "" {
				sk = "OBJECT_TYPE"
			}
			switch sk {
			case "OBJECT_TYPE":
				if n.Config.ObjectType == "" {
					return nil, fmt.Errorf("SOURCE node %q requires objectType", n.ID)
				}
				if ont != nil && ont.ObjectTypes[n.Config.ObjectType] == nil {
					return nil, fmt.Errorf("SOURCE node %q references unknown objectType %q", n.ID, n.Config.ObjectType)
				}
			case "PG_TABLE":
				if !reSafeTbl.MatchString(n.Config.TableName) {
					return nil, fmt.Errorf("SOURCE node %q tableName %q must be schema-qualified in public/staging/obj", n.ID, n.Config.TableName)
				}
			case "INLINE":
				// Allowed even if empty (returns 0 rows).
			case "CONNECTOR":
				if strings.TrimSpace(n.Config.ConnectorName) == "" {
					return nil, fmt.Errorf("SOURCE node %q requires connectorName", n.ID)
				}
				if ont != nil {
					conn, ok := ont.Connectors[n.Config.ConnectorName]
					if !ok {
						return nil, fmt.Errorf("SOURCE node %q references unknown connector %q", n.ID, n.Config.ConnectorName)
					}
					kind := strings.ToLower(strings.TrimSpace(conn.Kind))
					if kind == "" {
						kind = "postgres"
					}
					switch kind {
					case "postgres", "mysql":
						if strings.TrimSpace(n.Config.ResourcePath) == "" && strings.TrimSpace(n.Config.TableName) == "" {
							return nil, fmt.Errorf("SOURCE node %q targeting %s connector requires resourcePath or tableName", n.ID, kind)
						}
					case "s3_parquet", "rest":
						// resourcePath optional (connector prefix or baseUrl may be used directly)
					default:
						return nil, fmt.Errorf("SOURCE node %q connector %q has unsupported batch pipeline kind %q (supported: postgres, mysql, s3_parquet, rest)", n.ID, n.Config.ConnectorName, kind)
					}
				}
			case "ICEBERG_DATASET":
				if !reDatasetName.MatchString(n.Config.DatasetName) {
					return nil, fmt.Errorf("SOURCE node %q has invalid datasetName %q (must match %s)", n.ID, n.Config.DatasetName, reDatasetName.String())
				}
				if n.Config.DatasetBranch != "" && !reBranchName.MatchString(n.Config.DatasetBranch) {
					return nil, fmt.Errorf("SOURCE node %q has invalid datasetBranch %q", n.ID, n.Config.DatasetBranch)
				}
				switch strings.ToUpper(strings.TrimSpace(n.Config.IncrementalMode)) {
				case "", "FULL", "WATERMARK", "SNAPSHOT":
				default:
					return nil, fmt.Errorf("SOURCE node %q has unsupported incrementalMode %q", n.ID, n.Config.IncrementalMode)
				}
			default:
				return nil, fmt.Errorf("SOURCE node %q has unsupported sourceKind %q", n.ID, sk)
			}
		case NodeSQL:
			if len(ups) == 0 {
				return nil, fmt.Errorf("SQL node %q requires at least 1 upstream input", n.ID)
			}
			if err := ValidateReadOnlyDuckDBSQL(n.Config.SQL); err != nil {
				return nil, fmt.Errorf("SQL node %q: %w", n.ID, err)
			}
			for upID, alias := range n.Config.InputAliases {
				if !reSafeCol.MatchString(alias) {
					return nil, fmt.Errorf("SQL node %q has invalid input alias %q for %q", n.ID, alias, upID)
				}
			}
		case NodePython, NodeTransform:
			if len(ups) < 1 {
				return nil, fmt.Errorf("%s node %q requires at least 1 upstream input, got %d", n.Kind, n.ID, len(ups))
			}
			if strings.TrimSpace(n.Config.RuntimeName) == "" {
				return nil, fmt.Errorf("%s node %q requires runtimeName", n.Kind, n.ID)
			}
			if strings.TrimSpace(n.Config.FunctionRef) == "" {
				return nil, fmt.Errorf("%s node %q requires functionRef", n.Kind, n.ID)
			}
			seenAlias := map[string]string{}
			for _, u := range ups {
				alias := strings.TrimSpace(n.Config.InputAliases[u])
				if alias == "" {
					alias = sanitizeTransformAlias(u)
				} else if !reSafeCol.MatchString(alias) {
					return nil, fmt.Errorf("%s node %q has invalid input alias %q for %q", n.Kind, n.ID, alias, u)
				}
				if prev, dup := seenAlias[alias]; dup {
					return nil, fmt.Errorf("%s node %q maps both %q and %q to duplicate input alias %q", n.Kind, n.ID, prev, u, alias)
				}
				seenAlias[alias] = u
			}
			for upID, alias := range n.Config.InputAliases {
				if alias != "" && !reSafeCol.MatchString(alias) {
					return nil, fmt.Errorf("%s node %q has invalid input alias %q for %q", n.Kind, n.ID, alias, upID)
				}
			}
			switch strings.ToUpper(strings.TrimSpace(n.Config.TransferMode)) {
			case "", "AUTO", "JSON_BATCH", "S3_PARQUET":
			default:
				return nil, fmt.Errorf("%s node %q has unsupported transferMode %q", n.Kind, n.ID, n.Config.TransferMode)
			}
		case NodeAIPLogic:
			if len(ups) != 1 {
				return nil, fmt.Errorf("AIP_LOGIC node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			fnName := strings.TrimSpace(n.Config.LogicFunction)
			if fnName == "" {
				return nil, fmt.Errorf("AIP_LOGIC node %q requires logicFunction", n.ID)
			}
			if ont != nil {
				ft := ont.FunctionTypes[fnName]
				if ft == nil {
					return nil, fmt.Errorf("AIP_LOGIC node %q references unknown functionType %q", n.ID, fnName)
				}
				if !ft.IsLLM() || ft.LLM == nil {
					return nil, fmt.Errorf("AIP_LOGIC node %q functionType %q must be a read-only kind: llm function", n.ID, fnName)
				}
				for paramName := range n.Config.InputMapping {
					if ft.Parameters[paramName] == nil {
						return nil, fmt.Errorf("AIP_LOGIC node %q inputMapping references unknown parameter %q of %s", n.ID, paramName, fnName)
					}
				}
			}
			for paramName, col := range n.Config.InputMapping {
				if strings.TrimSpace(paramName) == "" || !reSafeCol.MatchString(col) {
					return nil, fmt.Errorf("AIP_LOGIC node %q has invalid inputMapping %q -> %q", n.ID, paramName, col)
				}
			}
			if len(n.Config.OutputColumns) == 0 {
				return nil, fmt.Errorf("AIP_LOGIC node %q requires at least one outputColumns mapping", n.ID)
			}
			for jsonField, outCol := range n.Config.OutputColumns {
				if strings.TrimSpace(jsonField) == "" || !reSafeCol.MatchString(outCol) {
					return nil, fmt.Errorf("AIP_LOGIC node %q has invalid outputColumns mapping %q -> %q", n.ID, jsonField, outCol)
				}
			}
			if n.Config.MaxRows < 0 || n.Config.MaxRows > 5000 {
				return nil, fmt.Errorf("AIP_LOGIC node %q maxRows must be between 1 and 5000, got %d", n.ID, n.Config.MaxRows)
			}
			if n.Config.Concurrency < 0 || n.Config.Concurrency > 16 {
				return nil, fmt.Errorf("AIP_LOGIC node %q concurrency must be between 1 and 16, got %d", n.ID, n.Config.Concurrency)
			}
			switch strings.ToUpper(strings.TrimSpace(n.Config.OnError)) {
			case "", "FAIL", "QUARANTINE":
			default:
				return nil, fmt.Errorf("AIP_LOGIC node %q has unsupported onError %q (use FAIL or QUARANTINE)", n.ID, n.Config.OnError)
			}
			switch strings.ToLower(strings.TrimSpace(n.Config.ProviderMode)) {
			case "", "live", "replay":
			default:
				return nil, fmt.Errorf("AIP_LOGIC node %q has unsupported providerMode %q (use live or replay)", n.ID, n.Config.ProviderMode)
			}
		case NodeFilter:
			if len(ups) != 1 {
				return nil, fmt.Errorf("FILTER node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			if !reSafeCol.MatchString(n.Config.Field) {
				return nil, fmt.Errorf("FILTER node %q has invalid field %q", n.ID, n.Config.Field)
			}
		case NodeJoin:
			if len(ups) != 2 {
				return nil, fmt.Errorf("JOIN node %q requires exactly 2 upstream inputs, got %d", n.ID, len(ups))
			}
			if !reSafeCol.MatchString(n.Config.LeftKey) || !reSafeCol.MatchString(n.Config.RightKey) {
				return nil, fmt.Errorf("JOIN node %q requires valid leftKey and rightKey identifiers", n.ID)
			}
			switch strings.ToUpper(strings.TrimSpace(n.Config.JoinType)) {
			case "", "INNER", "LEFT", "RIGHT", "FULL", "SEMI", "ANTI":
			default:
				return nil, fmt.Errorf("JOIN node %q has unsupported joinType %q (use INNER, LEFT, RIGHT, FULL, SEMI, or ANTI)", n.ID, n.Config.JoinType)
			}
		case NodeAggregate:
			if len(ups) != 1 {
				return nil, fmt.Errorf("AGGREGATE node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			for _, g := range n.Config.GroupBy {
				if !reSafeCol.MatchString(strings.TrimSpace(g)) {
					return nil, fmt.Errorf("AGGREGATE node %q has invalid groupBy column %q", n.ID, g)
				}
			}
			if len(n.Config.Aggregations) == 0 {
				return nil, fmt.Errorf("AGGREGATE node %q requires at least one aggregation expression", n.ID)
			}
			for _, ag := range n.Config.Aggregations {
				if !reSafeCol.MatchString(strings.TrimSpace(ag.OutputField)) {
					return nil, fmt.Errorf("AGGREGATE node %q has invalid outputField %q", n.ID, ag.OutputField)
				}
				op := normalizeAggregateOp(ag.Op)
				switch op {
				case "COUNT":
					if f := strings.TrimSpace(ag.Field); f != "" && f != "*" && !reSafeCol.MatchString(f) {
						return nil, fmt.Errorf("AGGREGATE node %q COUNT has invalid field %q", n.ID, ag.Field)
					}
				case "SUM", "AVG", "MIN", "MAX", "COUNT_DISTINCT":
					if !reSafeCol.MatchString(strings.TrimSpace(ag.Field)) {
						return nil, fmt.Errorf("AGGREGATE node %q %s requires a valid field identifier", n.ID, op)
					}
				case "PERCENTILE":
					if !reSafeCol.MatchString(strings.TrimSpace(ag.Field)) {
						return nil, fmt.Errorf("AGGREGATE node %q PERCENTILE requires a valid field identifier", n.ID)
					}
					if ag.Percentile != nil && (*ag.Percentile < 0 || *ag.Percentile > 1) {
						return nil, fmt.Errorf("AGGREGATE node %q PERCENTILE must be in [0, 1], got %v", n.ID, *ag.Percentile)
					}
				default:
					return nil, fmt.Errorf("AGGREGATE node %q has unsupported op %q", n.ID, ag.Op)
				}
			}
		case NodeWindow:
			if len(ups) != 1 {
				return nil, fmt.Errorf("WINDOW node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			for _, p := range n.Config.PartitionBy {
				if !reSafeCol.MatchString(strings.TrimSpace(p)) {
					return nil, fmt.Errorf("WINDOW node %q has invalid partitionBy column %q", n.ID, p)
				}
			}
			for _, ob := range n.Config.WindowOrderBy {
				if !reSafeCol.MatchString(strings.TrimSpace(ob.Field)) {
					return nil, fmt.Errorf("WINDOW node %q has invalid windowOrderBy field %q", n.ID, ob.Field)
				}
				switch strings.ToUpper(strings.TrimSpace(ob.Direction)) {
				case "", "ASC", "DESC":
				default:
					return nil, fmt.Errorf("WINDOW node %q has unsupported order direction %q", n.ID, ob.Direction)
				}
			}
			wMode := strings.ToUpper(strings.TrimSpace(n.Config.WindowMode))
			isDedup := wMode == "DEDUPLICATE" || (wMode == "" && len(n.Config.Windows) == 1 && strings.EqualFold(strings.TrimSpace(n.Config.Windows[0].Fn), "DEDUPLICATE"))
			switch wMode {
			case "", "DEDUPLICATE", "COMPUTE":
			default:
				return nil, fmt.Errorf("WINDOW node %q has unsupported windowMode %q (use DEDUPLICATE or COMPUTE)", n.ID, n.Config.WindowMode)
			}
			if isDedup {
				if len(n.Config.PartitionBy) == 0 {
					return nil, fmt.Errorf("WINDOW node %q in DEDUPLICATE mode requires non-empty partitionBy", n.ID)
				}
			} else {
				if len(n.Config.Windows) == 0 {
					return nil, fmt.Errorf("WINDOW node %q requires at least one window expression", n.ID)
				}
				for _, wx := range n.Config.Windows {
					if !reSafeCol.MatchString(strings.TrimSpace(wx.OutputField)) {
						return nil, fmt.Errorf("WINDOW node %q has invalid outputField %q", n.ID, wx.OutputField)
					}
					fn := strings.ToUpper(strings.TrimSpace(wx.Fn))
					switch fn {
					case "ROW_NUMBER", "RANK", "DENSE_RANK":
					case "LAG", "LEAD", "SUM", "AVG", "MIN", "MAX":
						if !reSafeCol.MatchString(strings.TrimSpace(wx.Field)) {
							return nil, fmt.Errorf("WINDOW node %q %s requires a valid field identifier", n.ID, fn)
						}
					case "COUNT":
						if f := strings.TrimSpace(wx.Field); f != "" && f != "*" && !reSafeCol.MatchString(f) {
							return nil, fmt.Errorf("WINDOW node %q COUNT has invalid field %q", n.ID, wx.Field)
						}
					default:
						return nil, fmt.Errorf("WINDOW node %q has unsupported function %q", n.ID, wx.Fn)
					}
					if wx.Offset < 0 {
						return nil, fmt.Errorf("WINDOW node %q offset must be >= 0", n.ID)
					}
					if wx.FramePreceding != nil && *wx.FramePreceding < 0 {
						return nil, fmt.Errorf("WINDOW node %q framePreceding must be >= 0", n.ID)
					}
					if wx.FrameFollowing != nil && *wx.FrameFollowing < 0 {
						return nil, fmt.Errorf("WINDOW node %q frameFollowing must be >= 0", n.ID)
					}
				}
			}
		case NodePivot, NodeUnpivot:
			if len(ups) != 1 {
				return nil, fmt.Errorf("%s node %q requires exactly 1 upstream input, got %d", n.Kind, n.ID, len(ups))
			}
			pm := strings.ToUpper(strings.TrimSpace(n.Config.PivotMode))
			if pm == "" {
				if n.Kind == NodeUnpivot {
					pm = "UNPIVOT"
				} else {
					pm = "PIVOT"
				}
			}
			switch pm {
			case "PIVOT":
				for _, g := range n.Config.PivotGroupBy {
					if !reSafeCol.MatchString(strings.TrimSpace(g)) {
						return nil, fmt.Errorf("PIVOT node %q has invalid pivotGroupBy column %q", n.ID, g)
					}
				}
				if !reSafeCol.MatchString(strings.TrimSpace(n.Config.PivotOnField)) {
					return nil, fmt.Errorf("PIVOT node %q requires valid pivotOnField", n.ID)
				}
				if !reSafeCol.MatchString(strings.TrimSpace(n.Config.PivotValueField)) {
					return nil, fmt.Errorf("PIVOT node %q requires valid pivotValueField", n.ID)
				}
				if len(n.Config.PivotValues) == 0 {
					return nil, fmt.Errorf("PIVOT node %q requires at least one pivotValues entry", n.ID)
				}
				switch strings.ToUpper(strings.TrimSpace(n.Config.PivotAgg)) {
				case "", "SUM", "AVG", "MIN", "MAX", "COUNT", "FIRST":
				default:
					return nil, fmt.Errorf("PIVOT node %q has unsupported pivotAgg %q", n.ID, n.Config.PivotAgg)
				}
			case "UNPIVOT":
				for _, k := range n.Config.UnpivotKeepColumns {
					if !reSafeCol.MatchString(strings.TrimSpace(k)) {
						return nil, fmt.Errorf("UNPIVOT node %q has invalid unpivotKeepColumns entry %q", n.ID, k)
					}
				}
				if len(n.Config.UnpivotValueColumns) == 0 {
					return nil, fmt.Errorf("UNPIVOT node %q requires at least one unpivotValueColumns entry", n.ID)
				}
				for _, vc := range n.Config.UnpivotValueColumns {
					if !reSafeCol.MatchString(strings.TrimSpace(vc)) {
						return nil, fmt.Errorf("UNPIVOT node %q has invalid unpivotValueColumns entry %q", n.ID, vc)
					}
				}
				if nc := strings.TrimSpace(n.Config.UnpivotNameColumn); nc != "" && !reSafeCol.MatchString(nc) {
					return nil, fmt.Errorf("UNPIVOT node %q has invalid unpivotNameColumn %q", n.ID, nc)
				}
				if vc := strings.TrimSpace(n.Config.UnpivotValueColumn); vc != "" && !reSafeCol.MatchString(vc) {
					return nil, fmt.Errorf("UNPIVOT node %q has invalid unpivotValueColumn %q", n.ID, vc)
				}
			default:
				return nil, fmt.Errorf("%s node %q has unsupported pivotMode %q (use PIVOT or UNPIVOT)", n.Kind, n.ID, n.Config.PivotMode)
			}
		case NodeUnion:
			if len(ups) < 2 {
				return nil, fmt.Errorf("UNION node %q requires at least 2 upstream inputs, got %d", n.ID, len(ups))
			}
		case NodeDerive:
			if len(ups) != 1 {
				return nil, fmt.Errorf("DERIVE node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			for _, ex := range n.Config.Expressions {
				if !reSafeCol.MatchString(ex.OutputField) {
					return nil, fmt.Errorf("DERIVE node %q has invalid outputField %q", n.ID, ex.OutputField)
				}
				if ex.LeftField != "" && !reSafeCol.MatchString(ex.LeftField) {
					return nil, fmt.Errorf("DERIVE node %q has invalid leftField %q", n.ID, ex.LeftField)
				}
				if ex.RightField != "" && !reSafeCol.MatchString(ex.RightField) {
					return nil, fmt.Errorf("DERIVE node %q has invalid rightField %q", n.ID, ex.RightField)
				}
			}
		case NodeExpectations:
			if len(ups) != 1 {
				return nil, fmt.Errorf("EXPECTATIONS node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			for _, r := range n.Config.Rules {
				if strings.TrimSpace(r.Name) == "" {
					return nil, fmt.Errorf("EXPECTATIONS node %q has a rule without name", n.ID)
				}
				if !reSafeCol.MatchString(r.Field) {
					return nil, fmt.Errorf("EXPECTATIONS rule %q has invalid field %q", r.Name, r.Field)
				}
				if r.Kind == RuleRegex && r.Pattern != "" {
					if _, err := regexp.Compile(r.Pattern); err != nil {
						return nil, fmt.Errorf("EXPECTATIONS rule %q has invalid regex %q: %w", r.Name, r.Pattern, err)
					}
				}
				if r.Kind == RuleRefIntegrity && ont != nil && ont.ObjectTypes[r.RefObjectType] == nil {
					return nil, fmt.Errorf("EXPECTATIONS rule %q references unknown refObjectType %q", r.Name, r.RefObjectType)
				}
			}
			dag.ExpectationNodes = append(dag.ExpectationNodes, n)
		case NodeOutput:
			if len(ups) != 1 {
				return nil, fmt.Errorf("OUTPUT node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			tk := strings.ToUpper(strings.TrimSpace(n.Config.TargetKind))
			if tk == "" {
				if n.Config.DatasetName != "" && n.Config.TargetObjectType == "" {
					tk = TargetIcebergDataset
				} else {
					tk = TargetObjectType
				}
			}
			switch tk {
			case TargetObjectType:
				if n.Config.TargetObjectType != "" && ont != nil && ont.ObjectTypes[n.Config.TargetObjectType] == nil {
					return nil, fmt.Errorf("OUTPUT node %q references unknown targetObjectType %q", n.ID, n.Config.TargetObjectType)
				}
				switch n.Config.WriteMode {
				case "", WriteModeUpsert, WriteModeAppendOnly:
				default:
					return nil, fmt.Errorf("OUTPUT node %q has unsupported writeMode %q (use %s or %s)", n.ID, n.Config.WriteMode, WriteModeUpsert, WriteModeAppendOnly)
				}
				if strings.TrimSpace(n.Config.DeleteWhen) != "" {
					return nil, &InvalidDeleteWhenError{Message: fmt.Sprintf("OUTPUT node %q specifies deleteWhen, which is only valid on ICEBERG_DATASET outputs with datasetWriteMode=MERGE", n.ID)}
				}
				targetKey := "OBJECT_TYPE:" + strings.TrimSpace(n.Config.TargetObjectType)
				if n.Config.TargetObjectType != "" {
					if prevID, dup := seenOutputTargets[targetKey]; dup {
						return nil, fmt.Errorf("pipeline has duplicate OBJECT_TYPE OUTPUT nodes (%q and %q) targeting %q", prevID, n.ID, n.Config.TargetObjectType)
					}
					seenOutputTargets[targetKey] = n.ID
				}
				if dag.OutputNode == nil || strings.ToUpper(strings.TrimSpace(dag.OutputNode.Config.TargetKind)) == TargetIcebergDataset {
					dag.OutputNode = n
				}
			case TargetIcebergDataset:
				if !reDatasetName.MatchString(n.Config.DatasetName) {
					return nil, fmt.Errorf("OUTPUT node %q has invalid datasetName %q (must match %s)", n.ID, n.Config.DatasetName, reDatasetName.String())
				}
				if n.Config.DatasetBranch != "" && !reBranchName.MatchString(n.Config.DatasetBranch) {
					return nil, fmt.Errorf("OUTPUT node %q has invalid datasetBranch %q", n.ID, n.Config.DatasetBranch)
				}
				dwm := strings.ToUpper(strings.TrimSpace(n.Config.DatasetWriteMode))
				switch dwm {
				case "", IcebergModeAppend, IcebergModeOverwrite:
					if strings.TrimSpace(n.Config.DeleteWhen) != "" {
						return nil, &InvalidDeleteWhenError{Message: fmt.Sprintf("OUTPUT node %q specifies deleteWhen, which is only valid when datasetWriteMode=MERGE", n.ID)}
					}
				case IcebergModeMerge:
					if len(n.Config.MergeKeys) == 0 {
						return nil, fmt.Errorf("OUTPUT node %q with datasetWriteMode=MERGE requires non-empty mergeKeys", n.ID)
					}
					for _, k := range n.Config.MergeKeys {
						if !reSafeCol.MatchString(strings.TrimSpace(k)) {
							return nil, fmt.Errorf("OUTPUT node %q has invalid mergeKey %q", n.ID, k)
						}
					}
					if err := ValidateDeleteWhen(n.Config.DeleteWhen); err != nil {
						return nil, fmt.Errorf("OUTPUT node %q: %w", n.ID, err)
					}
				case IcebergModeSCDType2:
					if strings.TrimSpace(n.Config.DeleteWhen) != "" {
						return nil, &InvalidDeleteWhenError{Message: fmt.Sprintf("OUTPUT node %q specifies deleteWhen, which is only valid when datasetWriteMode=MERGE", n.ID)}
					}
					if len(n.Config.BusinessKeys) == 0 {
						return nil, fmt.Errorf("OUTPUT node %q with datasetWriteMode=SCD_TYPE_2 requires non-empty businessKeys", n.ID)
					}
					for _, k := range n.Config.BusinessKeys {
						if !reSafeCol.MatchString(strings.TrimSpace(k)) {
							return nil, fmt.Errorf("OUTPUT node %q has invalid businessKey %q", n.ID, k)
						}
					}
					if oc := strings.TrimSpace(n.Config.OrderByColumn); oc != "" && !reSafeCol.MatchString(oc) {
						return nil, fmt.Errorf("OUTPUT node %q has invalid orderByColumn %q", n.ID, oc)
					}
				default:
					return nil, fmt.Errorf("OUTPUT node %q has unsupported datasetWriteMode %q (use APPEND, OVERWRITE, MERGE, or SCD_TYPE_2)", n.ID, n.Config.DatasetWriteMode)
				}
				switch strings.ToUpper(strings.TrimSpace(n.Config.SchemaEvolution)) {
				case "", SchemaEvolutionStrict, SchemaEvolutionAddColumns:
				default:
					return nil, fmt.Errorf("OUTPUT node %q has unsupported schemaEvolution %q (use STRICT or ADD_COLUMNS)", n.ID, n.Config.SchemaEvolution)
				}
				br := strings.TrimSpace(n.Config.DatasetBranch)
				if br == "" {
					br = "main"
				}
				targetKey := "ICEBERG_DATASET:" + strings.TrimSpace(n.Config.DatasetName) + "@" + br
				if prevID, dup := seenOutputTargets[targetKey]; dup {
					return nil, fmt.Errorf("pipeline has duplicate ICEBERG_DATASET OUTPUT nodes (%q and %q) targeting %s@%s", prevID, n.ID, n.Config.DatasetName, br)
				}
				seenOutputTargets[targetKey] = n.ID
				if dag.OutputNode == nil {
					dag.OutputNode = n
				}
			default:
				return nil, fmt.Errorf("OUTPUT node %q has unsupported targetKind %q", n.ID, tk)
			}
			dag.OutputNodes = append(dag.OutputNodes, n)
		default:
			return nil, fmt.Errorf("unsupported node kind %q on node %q", n.Kind, n.ID)
		}
	}

	// Determine terminal node for data query.
	if dag.OutputNode != nil {
		dag.DataTerminalNode = dag.OutputNode
	} else {
		dag.DataTerminalNode = order[len(order)-1]
	}
	return dag, nil
}

// CompiledSQL holds the generated read-only CTE SQL query and positional parameters.
type CompiledSQL struct {
	SQL      string
	Args     []any
	FinalCTE string
	CTEMap   map[string]string // nodeID -> CTE alias
	Columns  map[string][]string

	watermark Watermark
	sources   []incrementalSource
}

func cteAlias(nodeID string) string {
	clean := regexp.MustCompile(`[^a-zA-Z0-9_]`).ReplaceAllString(nodeID, "_")
	return "cte_" + strings.ToLower(clean)
}

func qIdent(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

// Watermark is where an incremental run starts.
type Watermark struct {
	Value string
	// RowsKnown means that the source rows already processed at Value itself are recorded in
	// pipeline.watermark_row. Only then are rows read that were written later with the same value.
	RowsKnown bool
	// Lookback extends this to rows with lower values. LookbackKnown means that the rows processed there are recorded
	// too; before that, all of them are read.
	Lookback      lookback
	LookbackKnown bool
}

// incrementalSource is a source node that skips rows up to the watermark.
type incrementalSource struct {
	nodeID string
	from   string // table expression
	row    string // the whole source row
	column string // its watermark column
	text   bool   // the values of the column are text
	// updates selects the values of updatedAtColumn in the rows that the run reads, for a source of objects that is
	// read by them. They are no property, so the result does not contain them.
	updates string
}

// updatedAtColumn is when an object last changed.
const updatedAtColumn = "_updated_at"

// rowDigest identifies a source row by its content.
func (s incrementalSource) rowDigest() string { return fmt.Sprintf("md5(%s::text)::uuid", s.row) }

// CompileCTE translates a validated DAG into a single parameterized, read-only PostgreSQL WITH CTE query.
// Sources skip the rows up to the watermark, compared in the type of the watermark column.
func CompileCTE(dag *CompiledDAG, ont *spec.CompiledOntology, wm Watermark) (*CompiledSQL, error) {
	if dag == nil {
		return nil, fmt.Errorf("compiled DAG is nil")
	}
	var ctes []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	var sources []incrementalSource
	// unread notes an incremental source and returns the condition for the rows it has not processed yet.
	unread := func(src incrementalSource) string {
		sources = append(sources, src)
		if wm.Value == "" {
			return ""
		}
		if !wm.RowsKnown {
			return fmt.Sprintf("%s > %s", src.column, addArg(wm.Value))
		}
		from := ""
		if wm.Lookback.on() {
			// The union gives the value the type of the column.
			from = fmt.Sprintf(`(SELECT %s FROM (SELECT %s FROM %s WHERE false UNION ALL SELECT %s) AS t(x))`,
				wm.Lookback.before("x"), src.column, src.from, addArg(wm.Value))
			if !wm.LookbackKnown {
				return fmt.Sprintf("%s >= %s", src.column, from)
			}
		}
		at := addArg(wm.Value)
		if from == "" {
			from = at
		}
		return fmt.Sprintf(`(%[1]s >= %[2]s AND (%[1]s > %[3]s OR NOT EXISTS (SELECT 1 FROM pipeline.watermark_row AS w
    WHERE w.pipeline_id = %[4]s AND w.node_id = %[5]s AND w.digest = %[6]s)))`,
			src.column, from, at, addArg(dag.Def.ID), addArg(src.nodeID), src.rowDigest())
	}

	cteMap := make(map[string]string, len(dag.Order))
	colMap := make(map[string][]string, len(dag.Order))

	for _, n := range dag.Order {
		alias := cteAlias(n.ID)
		cteMap[n.ID] = alias
		ups := dag.Inputs[n.ID]

		switch n.Kind {
		case NodeSource:
			sk := strings.ToUpper(strings.TrimSpace(n.Config.SourceKind))
			if sk == "" {
				sk = "OBJECT_TYPE"
			}
			switch sk {
			case "OBJECT_TYPE":
				ot := ont.ObjectTypes[n.Config.ObjectType]
				if ot == nil {
					return nil, fmt.Errorf("unknown objectType %q", n.Config.ObjectType)
				}
				schema, tbl := "obj", ot.TableName
				if s, t, ok := strings.Cut(ot.TableName, "."); ok {
					schema, tbl = s, t
				}
				tblIdent := pgx.Identifier{schema, tbl}.Sanitize()

				wanted := map[string]bool{}
				for _, c := range n.Config.Columns {
					wanted[c] = true
				}
				var sel []string
				var cols []string
				for _, pn := range ot.PropertyOrder {
					p := ot.Properties[pn]
					if p == nil || !objstore.Stored(p) {
						continue
					}
					if len(wanted) > 0 && !wanted[pn] && pn != ot.PrimaryKey {
						continue
					}
					dbCol := objstore.ColumnName(p)
					sel = append(sel, fmt.Sprintf("%s AS %s", qIdent(dbCol), qIdent(pn)))
					cols = append(cols, pn)
				}
				if len(sel) == 0 {
					sel = append(sel, `"_pk" AS "pk"`)
					cols = append(cols, "pk")
				}
				where := `"_deleted" = false`
				wmCol := strings.TrimSpace(n.Config.WatermarkColumn)
				if wmCol == "" {
					wmCol = strings.TrimSpace(dag.Def.WatermarkColumn)
				}
				if wmCol != "" {
					src := incrementalSource{nodeID: n.ID, from: tblIdent + " AS _src", row: "(_src.*)"}
					if p := ot.Properties[wmCol]; p != nil && objstore.Stored(p) {
						src.column = "_src." + qIdent(objstore.ColumnName(p))
					} else if wmCol == updatedAtColumn {
						src.column = "_src." + qIdent(updatedAtColumn)
					}
					if src.column != "" {
						if cond := unread(src); cond != "" {
							where += " AND " + cond
						}
						if wmCol == updatedAtColumn {
							sources[len(sources)-1].updates = fmt.Sprintf("SELECT %s FROM %s WHERE %s", src.column, src.from, where)
						}
					}
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s AS _src\n  WHERE %s\n)",
					qIdent(alias), strings.Join(sel, ", "), tblIdent, where))
				colMap[n.ID] = cols

			case "PG_TABLE":
				schema, tbl, _ := strings.Cut(n.Config.TableName, ".")
				tblIdent := pgx.Identifier{schema, tbl}.Sanitize()
				sel := "*"
				var cols []string
				if len(n.Config.Columns) > 0 {
					parts := make([]string, 0, len(n.Config.Columns))
					for _, c := range n.Config.Columns {
						if !reSafeCol.MatchString(c) {
							return nil, fmt.Errorf("invalid column %q on PG_TABLE source %q", c, n.ID)
						}
						parts = append(parts, qIdent(c))
						cols = append(cols, c)
					}
					sel = strings.Join(parts, ", ")
				}
				where := ""
				wmCol := strings.TrimSpace(n.Config.WatermarkColumn)
				if wmCol == "" {
					wmCol = strings.TrimSpace(dag.Def.WatermarkColumn)
				}
				if wmCol != "" && reSafeCol.MatchString(wmCol) {
					if cond := unread(incrementalSource{nodeID: n.ID, from: tblIdent + " AS _src", row: "(_src.*)", column: "_src." + qIdent(wmCol)}); cond != "" {
						where = " WHERE " + cond
					}
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s FROM %s AS _src%s\n)", qIdent(alias), sel, tblIdent, where))
				colMap[n.ID] = cols

			case "INLINE":
				cols := inferInlineColumns(n.Config.InlineRows, n.Config.Columns)
				if len(cols) == 0 {
					cols = []string{"id"}
				}
				rawJSON, err := json.Marshal(n.Config.InlineRows)
				if err != nil {
					return nil, err
				}
				if len(n.Config.InlineRows) == 0 {
					rawJSON = []byte("[]")
				}
				var sel []string
				for _, c := range cols {
					if !reSafeCol.MatchString(c) {
						return nil, fmt.Errorf("invalid inline column %q", c)
					}
					sel = append(sel, fmt.Sprintf("elem->>%s AS %s", pgQuoteLiteral(c), qIdent(c)))
				}
				pArg := addArg(string(rawJSON))
				where := ""
				wmCol := strings.TrimSpace(n.Config.WatermarkColumn)
				if wmCol == "" {
					wmCol = strings.TrimSpace(dag.Def.WatermarkColumn)
				}
				from := fmt.Sprintf("jsonb_array_elements(%s::jsonb) AS elem", pArg)
				if wmCol != "" && reSafeCol.MatchString(wmCol) {
					if wm.Lookback.on() {
						return nil, fmt.Errorf("watermarkLookback does not work with INLINE source %q: its values are text", n.ID)
					}
					if cond := unread(incrementalSource{nodeID: n.ID, from: from, row: "elem", text: true,
						column: fmt.Sprintf("COALESCE(elem->>%s, '')", pgQuoteLiteral(wmCol))}); cond != "" {
						where = " WHERE " + cond
					}
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s%s\n)",
					qIdent(alias), strings.Join(sel, ", "), from, where))
				colMap[n.ID] = cols
			}

		case NodeFilter:
			upAlias := cteMap[ups[0]]
			pred, err := compileFilterPredicate(n.Config, addArg)
			if err != nil {
				return nil, fmt.Errorf("FILTER node %q: %w", n.ID, err)
			}
			ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT * FROM %s\n  WHERE %s\n)",
				qIdent(alias), qIdent(upAlias), pred))
			colMap[n.ID] = append([]string(nil), colMap[ups[0]]...)

		case NodeJoin:
			leftID, rightID := ups[0], ups[1]
			if n.Config.LeftNodeID != "" && n.Config.RightNodeID != "" {
				leftID, rightID = n.Config.LeftNodeID, n.Config.RightNodeID
			}
			leftAlias, rightAlias := cteMap[leftID], cteMap[rightID]
			joinKind := strings.ToUpper(strings.TrimSpace(n.Config.JoinType))
			if joinKind == "" {
				joinKind = "INNER"
			}
			leftCols := colMap[leftID]
			rightCols := colMap[rightID]
			if joinKind == "SEMI" || joinKind == "ANTI" {
				neg := ""
				if joinKind == "ANTI" {
					neg = "NOT "
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT l.* FROM %s l\n  WHERE %sEXISTS (SELECT 1 FROM %s r WHERE CAST(l.%s AS TEXT) = CAST(r.%s AS TEXT))\n)",
					qIdent(alias), qIdent(leftAlias), neg, qIdent(rightAlias), qIdent(n.Config.LeftKey), qIdent(n.Config.RightKey)))
				colMap[n.ID] = append([]string(nil), leftCols...)
				continue
			}
			jType := "INNER JOIN"
			switch joinKind {
			case "LEFT":
				jType = "LEFT JOIN"
			case "RIGHT":
				jType = "RIGHT JOIN"
			case "FULL":
				jType = "FULL OUTER JOIN"
			}
			leftSet := map[string]bool{}
			var sel []string
			var outCols []string
			for _, lc := range leftCols {
				leftSet[lc] = true
				sel = append(sel, fmt.Sprintf("l.%s AS %s", qIdent(lc), qIdent(lc)))
				outCols = append(outCols, lc)
			}
			if len(sel) == 0 {
				sel = append(sel, "l.*")
			}
			prefix := strings.TrimSpace(n.Config.RightPrefix)
			if prefix == "" {
				prefix = "r_"
			}
			wantedRight := map[string]bool{}
			for _, rc := range n.Config.SelectRightColumns {
				wantedRight[rc] = true
			}
			for _, rc := range rightCols {
				if len(wantedRight) > 0 && !wantedRight[rc] {
					continue
				}
				if rc == n.Config.RightKey && leftSet[rc] && len(wantedRight) == 0 {
					continue
				}
				outName := rc
				if leftSet[outName] {
					outName = prefix + rc
				}
				if !reSafeCol.MatchString(outName) {
					outName = "r_" + rc
				}
				sel = append(sel, fmt.Sprintf("r.%s AS %s", qIdent(rc), qIdent(outName)))
				outCols = append(outCols, outName)
			}
			ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s l\n  %s %s r ON CAST(l.%s AS TEXT) = CAST(r.%s AS TEXT)\n)",
				qIdent(alias), strings.Join(sel, ", "), qIdent(leftAlias), jType, qIdent(rightAlias),
				qIdent(n.Config.LeftKey), qIdent(n.Config.RightKey)))
			colMap[n.ID] = outCols

		case NodeAggregate:
			upAlias := cteMap[ups[0]]
			var sel, grp, outCols []string
			for _, g := range n.Config.GroupBy {
				g = strings.TrimSpace(g)
				sel = append(sel, qIdent(g))
				grp = append(grp, qIdent(g))
				outCols = append(outCols, g)
			}
			for _, ag := range n.Config.Aggregations {
				exprSQL, err := compilePGAggregateExpr(ag)
				if err != nil {
					return nil, fmt.Errorf("AGGREGATE node %q: %w", n.ID, err)
				}
				sel = append(sel, fmt.Sprintf("%s AS %s", exprSQL, qIdent(ag.OutputField)))
				outCols = append(outCols, ag.OutputField)
			}
			grpClause := ""
			if len(grp) > 0 {
				grpClause = "\n  GROUP BY " + strings.Join(grp, ", ")
			}
			ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s%s\n)",
				qIdent(alias), strings.Join(sel, ", "), qIdent(upAlias), grpClause))
			colMap[n.ID] = outCols

		case NodeWindow:
			upAlias := cteMap[ups[0]]
			upCols := append([]string(nil), colMap[ups[0]]...)
			overClause := compilePGWindowOver(n.Config.PartitionBy, n.Config.WindowOrderBy, nil, nil)
			wMode := strings.ToUpper(strings.TrimSpace(n.Config.WindowMode))
			isDedup := wMode == "DEDUPLICATE" || (wMode == "" && len(n.Config.Windows) == 1 && strings.EqualFold(strings.TrimSpace(n.Config.Windows[0].Fn), "DEDUPLICATE"))
			if isDedup {
				proj := "*"
				if len(upCols) > 0 {
					parts := make([]string, len(upCols))
					for i, c := range upCols {
						parts[i] = qIdent(c)
					}
					proj = strings.Join(parts, ", ")
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s FROM (\n    SELECT *, ROW_NUMBER() OVER (%s) AS _onto_rn FROM %s\n  ) AS _w WHERE _onto_rn = 1\n)",
					qIdent(alias), proj, overClause, qIdent(upAlias)))
				colMap[n.ID] = upCols
			} else {
				outCols := append([]string(nil), upCols...)
				sel := []string{"*"}
				for _, wx := range n.Config.Windows {
					exprSQL, err := compilePGWindowExpr(wx, n.Config.PartitionBy, n.Config.WindowOrderBy, addArg)
					if err != nil {
						return nil, fmt.Errorf("WINDOW node %q: %w", n.ID, err)
					}
					sel = append(sel, fmt.Sprintf("%s AS %s", exprSQL, qIdent(wx.OutputField)))
					outCols = append(outCols, wx.OutputField)
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s\n)",
					qIdent(alias), strings.Join(sel, ", "), qIdent(upAlias)))
				colMap[n.ID] = outCols
			}

		case NodePivot, NodeUnpivot:
			upAlias := cteMap[ups[0]]
			pm := strings.ToUpper(strings.TrimSpace(n.Config.PivotMode))
			if pm == "" {
				if n.Kind == NodeUnpivot {
					pm = "UNPIVOT"
				} else {
					pm = "PIVOT"
				}
			}
			if pm == "PIVOT" {
				var sel, grp, outCols []string
				for _, g := range n.Config.PivotGroupBy {
					g = strings.TrimSpace(g)
					sel = append(sel, qIdent(g))
					grp = append(grp, qIdent(g))
					outCols = append(outCols, g)
				}
				agg := strings.ToUpper(strings.TrimSpace(n.Config.PivotAgg))
				if agg == "" {
					agg = "SUM"
				}
				for _, pv := range n.Config.PivotValues {
					colAlias := safePivotColumnAlias(pv)
					cond := fmt.Sprintf("CAST(%s AS TEXT) = %s", qIdent(n.Config.PivotOnField), addArg(pv))
					var expr string
					switch agg {
					case "COUNT":
						expr = fmt.Sprintf("COUNT(*) FILTER (WHERE %s)", cond)
					case "FIRST", "MIN", "MAX":
						fn := agg
						if fn == "FIRST" {
							fn = "MIN"
						}
						expr = fmt.Sprintf("%s(CASE WHEN %s THEN %s END)", fn, cond, qIdent(n.Config.PivotValueField))
					default: // SUM, AVG
						expr = fmt.Sprintf("%s(CASE WHEN %s THEN NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION END)", agg, cond, qIdent(n.Config.PivotValueField))
					}
					sel = append(sel, fmt.Sprintf("%s AS %s", expr, qIdent(colAlias)))
					outCols = append(outCols, colAlias)
				}
				grpClause := ""
				if len(grp) > 0 {
					grpClause = "\n  GROUP BY " + strings.Join(grp, ", ")
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s%s\n)",
					qIdent(alias), strings.Join(sel, ", "), qIdent(upAlias), grpClause))
				colMap[n.ID] = outCols
			} else {
				nameCol := strings.TrimSpace(n.Config.UnpivotNameColumn)
				if nameCol == "" {
					nameCol = "metric_name"
				}
				valCol := strings.TrimSpace(n.Config.UnpivotValueColumn)
				if valCol == "" {
					valCol = "metric_value"
				}
				var outCols []string
				var keepSel []string
				for _, k := range n.Config.UnpivotKeepColumns {
					k = strings.TrimSpace(k)
					keepSel = append(keepSel, qIdent(k))
					outCols = append(outCols, k)
				}
				outCols = append(outCols, nameCol, valCol)
				branches := make([]string, 0, len(n.Config.UnpivotValueColumns))
				for _, vc := range n.Config.UnpivotValueColumns {
					vc = strings.TrimSpace(vc)
					parts := append([]string(nil), keepSel...)
					parts = append(parts, fmt.Sprintf("%s AS %s", pgQuoteLiteral(vc), qIdent(nameCol)))
					parts = append(parts, fmt.Sprintf("CAST(%s AS TEXT) AS %s", qIdent(vc), qIdent(valCol)))
					branches = append(branches, fmt.Sprintf("SELECT %s FROM %s", strings.Join(parts, ", "), qIdent(upAlias)))
				}
				ctes = append(ctes, fmt.Sprintf("%s AS (\n  %s\n)", qIdent(alias), strings.Join(branches, "\n  UNION ALL\n  ")))
				colMap[n.ID] = outCols
			}

		case NodeUnion:
			// Intersect or align columns on the first upstream node's schema.
			baseCols := colMap[ups[0]]
			op := "UNION ALL"
			if strings.EqualFold(n.Config.UnionMode, "UNION") {
				op = "UNION"
			}
			var branches []string
			for _, u := range ups {
				uAlias := cteMap[u]
				if len(baseCols) > 0 {
					uColSet := map[string]bool{}
					for _, c := range colMap[u] {
						uColSet[c] = true
					}
					parts := make([]string, 0, len(baseCols))
					for _, bc := range baseCols {
						if uColSet[bc] {
							parts = append(parts, fmt.Sprintf("CAST(%s AS TEXT) AS %s", qIdent(bc), qIdent(bc)))
						} else {
							parts = append(parts, fmt.Sprintf("NULL::TEXT AS %s", qIdent(bc)))
						}
					}
					branches = append(branches, fmt.Sprintf("SELECT %s FROM %s", strings.Join(parts, ", "), qIdent(uAlias)))
				} else {
					branches = append(branches, fmt.Sprintf("SELECT * FROM %s", qIdent(uAlias)))
				}
			}
			ctes = append(ctes, fmt.Sprintf("%s AS (\n  %s\n)", qIdent(alias), strings.Join(branches, "\n  "+op+"\n  ")))
			colMap[n.ID] = append([]string(nil), baseCols...)

		case NodeDerive:
			upAlias := cteMap[ups[0]]
			outCols := append([]string(nil), colMap[ups[0]]...)
			colSet := map[string]bool{}
			for _, c := range outCols {
				colSet[c] = true
			}
			// Exclude overwritten output fields from base selection to avoid duplicate column names in PostgreSQL CTEs.
			overwritten := map[string]bool{}
			for _, ex := range n.Config.Expressions {
				overwritten[ex.OutputField] = true
			}
			var sel []string
			for _, c := range outCols {
				if !overwritten[c] {
					sel = append(sel, qIdent(c))
				}
			}
			if len(outCols) == 0 {
				sel = append(sel, "*")
			}
			for _, ex := range n.Config.Expressions {
				exprSQL, err := compileDeriveExpr(ex, addArg)
				if err != nil {
					return nil, fmt.Errorf("DERIVE node %q expr %q: %w", n.ID, ex.OutputField, err)
				}
				sel = append(sel, fmt.Sprintf("%s AS %s", exprSQL, qIdent(ex.OutputField)))
				if !colSet[ex.OutputField] {
					outCols = append(outCols, ex.OutputField)
					colSet[ex.OutputField] = true
				}
			}
			ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT %s\n  FROM %s\n)",
				qIdent(alias), strings.Join(sel, ", "), qIdent(upAlias)))
			colMap[n.ID] = outCols

		case NodeExpectations, NodeOutput:
			upAlias := cteMap[ups[0]]
			ctes = append(ctes, fmt.Sprintf("%s AS (\n  SELECT * FROM %s\n)", qIdent(alias), qIdent(upAlias)))
			colMap[n.ID] = append([]string(nil), colMap[ups[0]]...)
		}
	}

	finalAlias := cteMap[dag.DataTerminalNode.ID]
	fullSQL := fmt.Sprintf("WITH\n%s\nSELECT * FROM %s", strings.Join(ctes, ",\n"), qIdent(finalAlias))
	return &CompiledSQL{
		watermark: wm,
		sources:   sources,
		SQL:       fullSQL,
		Args:      args,
		FinalCTE:  finalAlias,
		CTEMap:    cteMap,
		Columns:   colMap,
	}, nil
}

func inferInlineColumns(rows []map[string]any, explicit []string) []string {
	if len(explicit) > 0 {
		return append([]string(nil), explicit...)
	}
	seen := map[string]bool{}
	var cols []string
	for _, r := range rows {
		for k := range r {
			if !seen[k] {
				seen[k] = true
				cols = append(cols, k)
			}
		}
	}
	sort.Strings(cols)
	return cols
}

func pgQuoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func compileFilterPredicate(cfg NodeConfig, addArg func(any) string) (string, error) {
	col := qIdent(cfg.Field)
	op := strings.ToLower(strings.TrimSpace(cfg.Op))
	if op == "" {
		op = "eq"
	}
	switch op {
	case "is_null":
		return fmt.Sprintf("(%s IS NULL OR CAST(%s AS TEXT) = '')", col, col), nil
	case "not_null":
		return fmt.Sprintf("(%s IS NOT NULL AND CAST(%s AS TEXT) <> '')", col, col), nil
	case "eq":
		return fmt.Sprintf("CAST(%s AS TEXT) = %s", col, addArg(cfg.Value)), nil
	case "neq":
		return fmt.Sprintf("CAST(%s AS TEXT) <> %s", col, addArg(cfg.Value)), nil
	case "contains":
		return fmt.Sprintf("POSITION(LOWER(%s) IN LOWER(COALESCE(CAST(%s AS TEXT), ''))) > 0", addArg(cfg.Value), col), nil
	case "starts_with":
		return fmt.Sprintf("LOWER(COALESCE(CAST(%s AS TEXT), '')) LIKE LOWER(%s) || '%%'", col, addArg(cfg.Value)), nil
	case "gt", "gte", "lt", "lte":
		sqlOp := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[op]
		if num, err := strconv.ParseFloat(strings.TrimSpace(cfg.Value), 64); err == nil {
			return fmt.Sprintf("NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION %s %s", col, sqlOp, addArg(num)), nil
		}
		return fmt.Sprintf("CAST(%s AS TEXT) %s %s", col, sqlOp, addArg(cfg.Value)), nil
	case "in":
		vals := cfg.Values
		if len(vals) == 0 && cfg.Value != "" {
			for _, p := range strings.Split(cfg.Value, ",") {
				if t := strings.TrimSpace(p); t != "" {
					vals = append(vals, t)
				}
			}
		}
		if len(vals) == 0 {
			return "FALSE", nil
		}
		placeholders := make([]string, len(vals))
		for i, v := range vals {
			placeholders[i] = addArg(v)
		}
		return fmt.Sprintf("CAST(%s AS TEXT) IN (%s)", col, strings.Join(placeholders, ", ")), nil
	default:
		return "", fmt.Errorf("unsupported filter operator %q", cfg.Op)
	}
}

func compileDeriveExpr(ex DeriveExpr, addArg func(any) string) (string, error) {
	op := strings.ToUpper(strings.TrimSpace(ex.Op))
	switch op {
	case "LITERAL":
		return fmt.Sprintf("CAST(%s AS TEXT)", addArg(ex.Literal)), nil
	case "RENAME":
		if ex.LeftField == "" {
			return "", fmt.Errorf("RENAME requires leftField")
		}
		return qIdent(ex.LeftField), nil
	case "UPPER":
		return fmt.Sprintf("UPPER(CAST(%s AS TEXT))", qIdent(ex.LeftField)), nil
	case "LOWER":
		return fmt.Sprintf("LOWER(CAST(%s AS TEXT))", qIdent(ex.LeftField)), nil
	case "COALESCE":
		if ex.RightField != "" {
			return fmt.Sprintf("COALESCE(NULLIF(CAST(%s AS TEXT), ''), CAST(%s AS TEXT))", qIdent(ex.LeftField), qIdent(ex.RightField)), nil
		}
		return fmt.Sprintf("COALESCE(NULLIF(CAST(%s AS TEXT), ''), %s)", qIdent(ex.LeftField), addArg(ex.Literal)), nil
	case "CONCAT":
		if ex.RightField != "" {
			sep := ex.Literal
			return fmt.Sprintf("COALESCE(CAST(%s AS TEXT), '') || %s || COALESCE(CAST(%s AS TEXT), '')",
				qIdent(ex.LeftField), addArg(sep), qIdent(ex.RightField)), nil
		}
		return fmt.Sprintf("COALESCE(CAST(%s AS TEXT), '') || %s", qIdent(ex.LeftField), addArg(ex.Literal)), nil
	case "CAST_TEXT":
		return fmt.Sprintf("CAST(%s AS TEXT)", qIdent(ex.LeftField)), nil
	case "CAST_NUM":
		return fmt.Sprintf("NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION", qIdent(ex.LeftField)), nil
	case "ADD", "SUB", "MUL", "DIV":
		sym := map[string]string{"ADD": "+", "SUB": "-", "MUL": "*", "DIV": "/"}[op]
		lhs := fmt.Sprintf("COALESCE(NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION, 0)", qIdent(ex.LeftField))
		var rhs string
		if ex.RightField != "" {
			rhs = fmt.Sprintf("COALESCE(NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION, 0)", qIdent(ex.RightField))
		} else {
			num, err := strconv.ParseFloat(strings.TrimSpace(ex.Literal), 64)
			if err != nil {
				return "", fmt.Errorf("%s requires numeric literal or rightField", op)
			}
			rhs = addArg(num)
		}
		if op == "DIV" {
			return fmt.Sprintf("CASE WHEN (%s) = 0 THEN NULL ELSE (%s) / (%s) END", rhs, lhs, rhs), nil
		}
		return fmt.Sprintf("(%s %s %s)", lhs, sym, rhs), nil
	default:
		return "", fmt.Errorf("unsupported derive op %q", ex.Op)
	}
}

func sanitizeTransformAlias(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "input"
	}
	if out[0] >= '0' && out[0] <= '9' {
		return "in_" + out
	}
	return out
}

func normalizeAggregateOp(op string) string {
	u := strings.ToUpper(strings.TrimSpace(op))
	if u == "COUNTDISTINCT" {
		return "COUNT_DISTINCT"
	}
	return u
}

func safePivotColumnAlias(v string) string {
	if reSafeCol.MatchString(v) {
		return v
	}
	var b strings.Builder
	for _, r := range strings.TrimSpace(v) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "pivot_val"
	}
	if s[0] >= '0' && s[0] <= '9' {
		s = "v_" + s
	}
	if len(s) > 62 {
		s = s[:62]
	}
	return s
}

func compilePGAggregateExpr(ag AggregateExpr) (string, error) {
	op := normalizeAggregateOp(ag.Op)
	switch op {
	case "COUNT":
		if f := strings.TrimSpace(ag.Field); f == "" || f == "*" {
			return "COUNT(*)", nil
		}
		return fmt.Sprintf("COUNT(%s)", qIdent(strings.TrimSpace(ag.Field))), nil
	case "COUNT_DISTINCT":
		return fmt.Sprintf("COUNT(DISTINCT %s)", qIdent(strings.TrimSpace(ag.Field))), nil
	case "SUM", "AVG":
		return fmt.Sprintf("%s(NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION)", op, qIdent(strings.TrimSpace(ag.Field))), nil
	case "MIN", "MAX":
		return fmt.Sprintf("%s(%s)", op, qIdent(strings.TrimSpace(ag.Field))), nil
	case "PERCENTILE":
		pct := 0.5
		if ag.Percentile != nil {
			pct = *ag.Percentile
		}
		return fmt.Sprintf("PERCENTILE_CONT(%g) WITHIN GROUP (ORDER BY NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION)", pct, qIdent(strings.TrimSpace(ag.Field))), nil
	default:
		return "", fmt.Errorf("unsupported aggregate op %q", ag.Op)
	}
}

func compilePGWindowOver(partBy []string, orderBy []WindowOrderField, prec, foll *int) string {
	var parts []string
	if len(partBy) > 0 {
		ps := make([]string, len(partBy))
		for i, p := range partBy {
			ps[i] = qIdent(strings.TrimSpace(p))
		}
		parts = append(parts, "PARTITION BY "+strings.Join(ps, ", "))
	}
	if len(orderBy) > 0 {
		os := make([]string, len(orderBy))
		for i, ob := range orderBy {
			dir := "ASC"
			if strings.EqualFold(strings.TrimSpace(ob.Direction), "DESC") {
				dir = "DESC"
			}
			os[i] = qIdent(strings.TrimSpace(ob.Field)) + " " + dir
		}
		parts = append(parts, "ORDER BY "+strings.Join(os, ", "))
	}
	if prec != nil || foll != nil {
		p := 0
		if prec != nil {
			p = *prec
		}
		f := 0
		if foll != nil {
			f = *foll
		}
		lo := "CURRENT ROW"
		if p > 0 {
			lo = fmt.Sprintf("%d PRECEDING", p)
		}
		hi := "CURRENT ROW"
		if f > 0 {
			hi = fmt.Sprintf("%d FOLLOWING", f)
		}
		parts = append(parts, fmt.Sprintf("ROWS BETWEEN %s AND %s", lo, hi))
	}
	return strings.Join(parts, " ")
}

func compilePGWindowExpr(wx WindowExpr, partBy []string, orderBy []WindowOrderField, addArg func(any) string) (string, error) {
	fn := strings.ToUpper(strings.TrimSpace(wx.Fn))
	switch fn {
	case "ROW_NUMBER", "RANK", "DENSE_RANK":
		return fmt.Sprintf("%s() OVER (%s)", fn, compilePGWindowOver(partBy, orderBy, nil, nil)), nil
	case "LAG", "LEAD":
		off := wx.Offset
		if off <= 0 {
			off = 1
		}
		if wx.DefaultValue != "" {
			return fmt.Sprintf("%s(CAST(%s AS TEXT), %d, %s) OVER (%s)",
				fn, qIdent(strings.TrimSpace(wx.Field)), off, addArg(wx.DefaultValue), compilePGWindowOver(partBy, orderBy, nil, nil)), nil
		}
		return fmt.Sprintf("%s(%s, %d) OVER (%s)",
			fn, qIdent(strings.TrimSpace(wx.Field)), off, compilePGWindowOver(partBy, orderBy, nil, nil)), nil
	case "SUM", "AVG":
		return fmt.Sprintf("%s(NULLIF(CAST(%s AS TEXT), '')::DOUBLE PRECISION) OVER (%s)",
			fn, qIdent(strings.TrimSpace(wx.Field)), compilePGWindowOver(partBy, orderBy, wx.FramePreceding, wx.FrameFollowing)), nil
	case "MIN", "MAX":
		return fmt.Sprintf("%s(%s) OVER (%s)",
			fn, qIdent(strings.TrimSpace(wx.Field)), compilePGWindowOver(partBy, orderBy, wx.FramePreceding, wx.FrameFollowing)), nil
	case "COUNT":
		arg := "*"
		if f := strings.TrimSpace(wx.Field); f != "" && f != "*" {
			arg = qIdent(f)
		}
		return fmt.Sprintf("COUNT(%s) OVER (%s)", arg, compilePGWindowOver(partBy, orderBy, wx.FramePreceding, wx.FrameFollowing)), nil
	default:
		return "", fmt.Errorf("unsupported window function %q", wx.Fn)
	}
}
