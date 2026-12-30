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
		case NodeSQL, NodePython, NodeAIPLogic:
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
		case NodePython:
			if len(ups) != 1 {
				return nil, fmt.Errorf("PYTHON node %q requires exactly 1 upstream input, got %d", n.ID, len(ups))
			}
			if strings.TrimSpace(n.Config.RuntimeName) == "" {
				return nil, fmt.Errorf("PYTHON node %q requires runtimeName", n.ID)
			}
			if strings.TrimSpace(n.Config.FunctionRef) == "" {
				return nil, fmt.Errorf("PYTHON node %q requires functionRef", n.ID)
			}
			switch strings.ToUpper(strings.TrimSpace(n.Config.TransferMode)) {
			case "", "AUTO", "JSON_BATCH", "S3_PARQUET":
			default:
				return nil, fmt.Errorf("PYTHON node %q has unsupported transferMode %q", n.ID, n.Config.TransferMode)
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
				if dag.OutputNode != nil && strings.ToUpper(strings.TrimSpace(dag.OutputNode.Config.TargetKind)) != TargetIcebergDataset {
					return nil, fmt.Errorf("pipeline may have at most one OBJECT_TYPE OUTPUT node")
				}
				dag.OutputNode = n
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
				case IcebergModeMerge:
					if len(n.Config.MergeKeys) == 0 {
						return nil, fmt.Errorf("OUTPUT node %q with datasetWriteMode=MERGE requires non-empty mergeKeys", n.ID)
					}
					for _, k := range n.Config.MergeKeys {
						if !reSafeCol.MatchString(strings.TrimSpace(k)) {
							return nil, fmt.Errorf("OUTPUT node %q has invalid mergeKey %q", n.ID, k)
						}
					}
					if dw := strings.TrimSpace(n.Config.DeleteWhen); dw != "" {
						if strings.ContainsAny(dw, ";`$") || strings.Contains(dw, "--") || strings.Contains(dw, "/*") {
							return nil, fmt.Errorf("OUTPUT node %q deleteWhen contains forbidden SQL tokens", n.ID)
						}
					}
				case IcebergModeSCDType2:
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
			jType := "INNER JOIN"
			if strings.EqualFold(n.Config.JoinType, "LEFT") {
				jType = "LEFT JOIN"
			}
			leftCols := colMap[leftID]
			rightCols := colMap[rightID]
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
