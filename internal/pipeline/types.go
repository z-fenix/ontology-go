// Package pipeline implements declarative multi-source DAG pipelines, safe read-only CTE SQL
// compilation, Data Quality Expectations (WARN / QUARANTINE / FAIL), incremental watermarks,
// and quarantine row repair & replay.
package pipeline

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SnapshotID is a 64-bit Apache Iceberg snapshot identifier serialized as a JSON string
// to prevent IEEE-754 float64 precision loss in JavaScript/browser clients, while accepting
// both JSON string and integer inputs when unmarshaling.
type SnapshotID int64

func (s SnapshotID) MarshalJSON() ([]byte, error) {
	return []byte(`"` + strconv.FormatInt(int64(s), 10) + `"`), nil
}

func (s *SnapshotID) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	if trimmed == "" || trimmed == "null" {
		*s = 0
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		str = strings.TrimSpace(str)
		if str == "" {
			*s = 0
			return nil
		}
		v, err := strconv.ParseInt(str, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid snapshotId %q: %w", str, err)
		}
		*s = SnapshotID(v)
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var num json.Number
	if err := dec.Decode(&num); err != nil {
		return err
	}
	v, err := num.Int64()
	if err != nil {
		return fmt.Errorf("invalid numeric snapshotId %q: %w", num.String(), err)
	}
	*s = SnapshotID(v)
	return nil
}

// NodeKind enumerates supported Pipeline Builder DAG node types.
type NodeKind string

const (
	NodeSource       NodeKind = "SOURCE"
	NodeFilter       NodeKind = "FILTER"
	NodeJoin         NodeKind = "JOIN"
	NodeUnion        NodeKind = "UNION"
	NodeDerive       NodeKind = "DERIVE"
	NodeAggregate    NodeKind = "AGGREGATE"
	NodeWindow       NodeKind = "WINDOW"
	NodePivot        NodeKind = "PIVOT"
	NodeUnpivot      NodeKind = "UNPIVOT"
	NodeSQL          NodeKind = "SQL"
	NodePython       NodeKind = "PYTHON"
	NodeTransform    NodeKind = "TRANSFORM"
	NodeAIPLogic     NodeKind = "AIP_LOGIC"
	NodeExpectations NodeKind = "EXPECTATIONS"
	NodeOutput       NodeKind = "OUTPUT"
)

// QualitySeverity controls how an Expectations rule reacts to a violating row.
type QualitySeverity string

const (
	SeverityWarn       QualitySeverity = "WARN"
	SeverityQuarantine QualitySeverity = "QUARANTINE"
	SeverityFail       QualitySeverity = "FAIL"
)

// RuleKind enumerates built-in Data Quality Expectation checks.
type RuleKind string

const (
	RuleNotNull      RuleKind = "NOT_NULL"
	RuleUnique       RuleKind = "UNIQUE"
	RuleRange        RuleKind = "RANGE"
	RuleRegex        RuleKind = "REGEX"
	RuleEnum         RuleKind = "ENUM"
	RuleRefIntegrity RuleKind = "REF_INTEGRITY"
)

// Write modes and target kinds of an OUTPUT node. The default is TargetObjectType + WriteModeUpsert.
const (
	// TargetObjectType materializes rows into an Ontology object table.
	TargetObjectType = "OBJECT_TYPE"
	// TargetIcebergDataset writes rows as an atomic Apache Iceberg snapshot on S3.
	TargetIcebergDataset = "ICEBERG_DATASET"

	// WriteModeUpsert creates missing objects and updates existing ones.
	WriteModeUpsert = "UPSERT"
	// WriteModeAppendOnly creates missing objects. An object that exists, or existed and was deleted, stays untouched.
	WriteModeAppendOnly = "APPEND_ONLY"

	// IcebergModeAppend appends a new snapshot onto the target dataset branch.
	IcebergModeAppend = "APPEND"
	// IcebergModeOverwrite atomically replaces the target dataset branch contents with a new snapshot.
	IcebergModeOverwrite = "OVERWRITE"
	// IcebergModeMerge performs Copy-on-Write upsert and optional deleteWhen against the target branch head.
	IcebergModeMerge = "MERGE"
	// IcebergModeSCDType2 maintains Type-2 slowly changing history (_valid_from, _valid_to, _is_current).
	IcebergModeSCDType2 = "SCD_TYPE_2"

	// SchemaEvolutionStrict rejects incompatible schema drift (including extra columns).
	SchemaEvolutionStrict = "STRICT"
	// SchemaEvolutionAddColumns automatically evolves the Iceberg schema when new nullable columns appear.
	SchemaEvolutionAddColumns = "ADD_COLUMNS"
)

// NodePosition stores ReactFlow canvas coordinates.
type NodePosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// DeriveExpr declares one safe, structured column derivation compiled into SQL CTE expressions.
type DeriveExpr struct {
	OutputField string `json:"outputField"`
	Op          string `json:"op"` // COALESCE | CONCAT | UPPER | LOWER | ADD | SUB | MUL | DIV | LITERAL | RENAME | CAST_TEXT | CAST_NUM
	LeftField   string `json:"leftField,omitempty"`
	RightField  string `json:"rightField,omitempty"`
	Literal     string `json:"literal,omitempty"`
}

// AggregateExpr declares one aggregation calculation for an AGGREGATE DAG node.
type AggregateExpr struct {
	OutputField string   `json:"outputField"`
	Op          string   `json:"op"` // COUNT | SUM | AVG | MIN | MAX | COUNT_DISTINCT | PERCENTILE
	Field       string   `json:"field,omitempty"`
	Percentile  *float64 `json:"percentile,omitempty"`
}

// WindowOrderField specifies one ORDER BY key for a WINDOW DAG node.
type WindowOrderField struct {
	Field     string `json:"field"`
	Direction string `json:"direction,omitempty"` // ASC (default) | DESC
}

// WindowExpr declares one window calculation for a WINDOW DAG node.
type WindowExpr struct {
	OutputField    string `json:"outputField"`
	Fn             string `json:"fn"` // DEDUPLICATE | ROW_NUMBER | RANK | DENSE_RANK | LAG | LEAD | SUM | AVG | MIN | MAX | COUNT
	Field          string `json:"field,omitempty"`
	Offset         int    `json:"offset,omitempty"`
	DefaultValue   string `json:"defaultValue,omitempty"`
	FramePreceding *int   `json:"framePreceding,omitempty"`
	FrameFollowing *int   `json:"frameFollowing,omitempty"`
}

// QualityRule declares one Data Quality Expectation rule attached to an EXPECTATIONS node.
type QualityRule struct {
	Name          string          `json:"name"`
	Kind          RuleKind        `json:"kind"`
	Field         string          `json:"field"`
	Min           *float64        `json:"min,omitempty"`
	Max           *float64        `json:"max,omitempty"`
	Pattern       string          `json:"pattern,omitempty"`
	AllowedValues []string        `json:"allowedValues,omitempty"`
	RefObjectType string          `json:"refObjectType,omitempty"`
	Severity      QualitySeverity `json:"severity"` // WARN | QUARANTINE | FAIL
	Message       string          `json:"message,omitempty"`
}

// NodeConfig holds typed parameters for each PipelineNode kind.
type NodeConfig struct {
	// SOURCE
	SourceKind        string           `json:"sourceKind,omitempty"` // OBJECT_TYPE | PG_TABLE (see CheckPlatformTables) | INLINE | CONNECTOR | ICEBERG_DATASET
	ObjectType        string           `json:"objectType,omitempty"`
	TableName         string           `json:"tableName,omitempty"`
	Columns           []string         `json:"columns,omitempty"`
	InlineRows        []map[string]any `json:"inlineRows,omitempty"`
	WatermarkColumn   string           `json:"watermarkColumn,omitempty"`
	ConnectorName     string           `json:"connectorName,omitempty"`
	ConnectorFormat   string           `json:"connectorFormat,omitempty"` // parquet | csv | json (for s3_parquet/rest connectors)
	ResourcePath      string           `json:"resourcePath,omitempty"`    // table name, S3 prefix/glob, or REST endpoint path
	DatasetName       string           `json:"datasetName,omitempty"`     // for SOURCE(ICEBERG_DATASET) or OUTPUT(ICEBERG_DATASET)
	DatasetBranch     string           `json:"datasetBranch,omitempty"`   // branch or tag ref (default "main")
	DatasetSnapshotID SnapshotID       `json:"datasetSnapshotId,omitempty"`
	IncrementalMode   string           `json:"incrementalMode,omitempty"` // FULL | WATERMARK | SNAPSHOT

	// FILTER
	Field  string   `json:"field,omitempty"`
	Op     string   `json:"op,omitempty"` // eq | neq | gt | gte | lt | lte | contains | starts_with | is_null | not_null | in
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`

	// JOIN
	JoinType           string   `json:"joinType,omitempty"` // INNER | LEFT | RIGHT | FULL | SEMI | ANTI
	LeftNodeID         string   `json:"leftNodeId,omitempty"`
	RightNodeID        string   `json:"rightNodeId,omitempty"`
	LeftKey            string   `json:"leftKey,omitempty"`
	RightKey           string   `json:"rightKey,omitempty"`
	RightPrefix        string   `json:"rightPrefix,omitempty"`
	SelectRightColumns []string `json:"selectRightColumns,omitempty"`

	// UNION
	UnionMode string `json:"unionMode,omitempty"` // UNION_ALL | UNION

	// DERIVE
	Expressions []DeriveExpr `json:"expressions,omitempty"`

	// AGGREGATE
	GroupBy      []string        `json:"groupBy,omitempty"`
	Aggregations []AggregateExpr `json:"aggregations,omitempty"`

	// WINDOW
	WindowMode    string             `json:"windowMode,omitempty"` // DEDUPLICATE | COMPUTE
	PartitionBy   []string           `json:"partitionBy,omitempty"`
	WindowOrderBy []WindowOrderField `json:"windowOrderBy,omitempty"`
	Windows       []WindowExpr       `json:"windows,omitempty"`

	// PIVOT / UNPIVOT
	PivotMode           string   `json:"pivotMode,omitempty"` // PIVOT | UNPIVOT
	PivotGroupBy        []string `json:"pivotGroupBy,omitempty"`
	PivotOnField        string   `json:"pivotOnField,omitempty"`
	PivotValueField     string   `json:"pivotValueField,omitempty"`
	PivotValues         []string `json:"pivotValues,omitempty"`
	PivotAgg            string   `json:"pivotAgg,omitempty"` // SUM | AVG | MIN | MAX | COUNT | FIRST
	UnpivotKeepColumns  []string `json:"unpivotKeepColumns,omitempty"`
	UnpivotValueColumns []string `json:"unpivotValueColumns,omitempty"`
	UnpivotNameColumn   string   `json:"unpivotNameColumn,omitempty"`
	UnpivotValueColumn  string   `json:"unpivotValueColumn,omitempty"`

	// SQL (read-only DuckDB SQL referencing upstream node IDs or aliases)
	SQL          string            `json:"sql,omitempty"`
	InputAliases map[string]string `json:"inputAliases,omitempty"` // nodeID -> SQL/transform input alias

	// PYTHON / TRANSFORM (external Go / TypeScript / Python function container @transform invocation)
	RuntimeName    string         `json:"runtimeName,omitempty"`
	FunctionRef    string         `json:"functionRef,omitempty"`
	TransferMode   string         `json:"transferMode,omitempty"` // AUTO | JSON_BATCH | S3_PARQUET
	BatchSize      int            `json:"batchSize,omitempty"`
	TimeoutSeconds int            `json:"timeoutSeconds,omitempty"`
	Params         map[string]any `json:"params,omitempty"`

	// AIP_LOGIC (governed read-only kind: llm FunctionType batch transform via agent-service)
	LogicFunction string            `json:"logicFunction,omitempty"`
	InputMapping  map[string]string `json:"inputMapping,omitempty"`  // functionParam -> upstreamColumn
	OutputColumns map[string]string `json:"outputColumns,omitempty"` // outputJsonPath -> targetColumn
	ProviderMode  string            `json:"providerMode,omitempty"`  // live (default) | replay
	PromptVersion string            `json:"promptVersion,omitempty"`
	MaxRows       int               `json:"maxRows,omitempty"`     // 1..5000 (default 5000)
	Concurrency   int               `json:"concurrency,omitempty"` // 1..16 (default 4)
	OnError       string            `json:"onError,omitempty"`     // FAIL (default) | QUARANTINE

	// EXPECTATIONS
	Rules []QualityRule `json:"rules,omitempty"`

	// OUTPUT
	TargetKind               string            `json:"targetKind,omitempty"` // OBJECT_TYPE (default) | ICEBERG_DATASET
	TargetObjectType         string            `json:"targetObjectType,omitempty"`
	PKField                  string            `json:"pkField,omitempty"`
	ColumnMapping            map[string]string `json:"columnMapping,omitempty"`    // sourceCol -> targetProp
	WriteMode                string            `json:"writeMode,omitempty"`        // UPSERT | APPEND_ONLY
	DatasetWriteMode         string            `json:"datasetWriteMode,omitempty"` // APPEND | OVERWRITE | MERGE | SCD_TYPE_2
	MergeKeys                []string          `json:"mergeKeys,omitempty"`
	DeleteWhen               string            `json:"deleteWhen,omitempty"`
	PartialUpdate            bool              `json:"partialUpdate,omitempty"`
	BusinessKeys             []string          `json:"businessKeys,omitempty"`
	OrderByColumn            string            `json:"orderByColumn,omitempty"`
	CloseDeletedRows         bool              `json:"closeDeletedRows,omitempty"`
	ExpectedParentSnapshotID SnapshotID        `json:"expectedParentSnapshotId,omitempty"`
	SchemaEvolution          string            `json:"schemaEvolution,omitempty"` // STRICT | ADD_COLUMNS
	DatasetMarkings          []string          `json:"datasetMarkings,omitempty"`
}

// PipelineNode is one node in a Pipeline Builder DAG.
type PipelineNode struct {
	ID       string       `json:"id"`
	Kind     NodeKind     `json:"kind"`
	Label    string       `json:"label"`
	Position NodePosition `json:"position"`
	Config   NodeConfig   `json:"config"`
}

// PipelineEdge connects an upstream source node to a downstream target node.
type PipelineEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
}

const (
	// TriggerUpstreamIcebergDataset triggers a downstream pipeline when an upstream Iceberg dataset commits a new snapshot.
	TriggerUpstreamIcebergDataset = "ICEBERG_DATASET"
	// TriggerUpstreamObjectType triggers a downstream pipeline when an upstream ObjectType completes an indexer sync,
	// also one that found the source schema drifted.
	TriggerUpstreamObjectType = "OBJECT_TYPE"
)

// PipelineUpstreamTrigger subscribes a downstream pipeline to an upstream dataset snapshot or ObjectType sync completion.
type PipelineUpstreamTrigger struct {
	Kind   string `json:"kind"`             // ICEBERG_DATASET | OBJECT_TYPE
	Name   string `json:"name"`             // dataset name or objectType apiName
	Branch string `json:"branch,omitempty"` // dataset branch whose snapshots count, default "main"; syncs of an ObjectType are always on main
	// DebounceSeconds is the time between two runs for this upstream, by default 15. The first event runs the pipeline at
	// once; those that follow within that time are combined into one run at its end, for the newest of them.
	DebounceSeconds int   `json:"debounceSeconds,omitempty"`
	Enabled         *bool `json:"enabled,omitempty"` // default true
}

// EffectiveEnabled reports whether this upstream trigger subscription is active.
func (t PipelineUpstreamTrigger) EffectiveEnabled() bool {
	return t.Enabled == nil || *t.Enabled
}

// effectiveBranch returns the branch that this trigger follows.
func (t PipelineUpstreamTrigger) effectiveBranch() string {
	if br := strings.TrimSpace(t.Branch); br != "" {
		return br
	}
	return "main"
}

// Validate refuses triggers on a branch that never has an event.
func (t PipelineTriggers) Validate() error {
	for _, up := range t.Upstreams {
		br := up.effectiveBranch()
		if !reBranchName.MatchString(br) {
			return fmt.Errorf("trigger on %q has invalid branch %q", up.Name, br)
		}
		if br != "main" && strings.EqualFold(strings.TrimSpace(up.Kind), TriggerUpstreamObjectType) {
			return fmt.Errorf("trigger on object type %q names branch %q, but object types are synced on main only", up.Name, br)
		}
	}
	return nil
}

// PipelineTriggers declares event-driven upstream triggers for a pipeline.
type PipelineTriggers struct {
	Upstreams []PipelineUpstreamTrigger `json:"upstreams,omitempty"`
}

// PipelineDefinition is a persisted multi-source DAG pipeline in pipeline.definition.
type PipelineDefinition struct {
	ID               string         `json:"id"`
	OrgID            string         `json:"orgId"`
	Ontology         string         `json:"ontology"`
	APIName          string         `json:"apiName"`
	DisplayName      string         `json:"displayName"`
	Description      string         `json:"description,omitempty"`
	TargetObjectType string         `json:"targetObjectType,omitempty"`
	Nodes            []PipelineNode `json:"nodes"`
	Edges            []PipelineEdge `json:"edges"`
	ScheduleCron     string         `json:"scheduleCron,omitempty"` // 5-field cron expression in UTC; runs while ACTIVE
	WatermarkColumn  string         `json:"watermarkColumn,omitempty"`
	WatermarkValue   string         `json:"watermarkValue,omitempty"`
	// WatermarkLookback is how far below the watermark a run looks for rows written late: a duration such as 24h for
	// timestamp and date columns, a number for numeric ones. Empty means not at all.
	WatermarkLookback string           `json:"watermarkLookback,omitempty"`
	SnapshotCursors   map[string]int64 `json:"snapshotCursors,omitempty"` // SOURCE(ICEBERG_DATASET) nodeID -> last consumed snapshotId
	DependsOnDatasets []string         `json:"dependsOnDatasets,omitempty"`
	Triggers          PipelineTriggers `json:"triggers,omitempty"`
	CascadeEnabled    *bool            `json:"cascadeEnabled,omitempty"`
	CooldownSeconds   int              `json:"cooldownSeconds,omitempty"`
	Status            string           `json:"status"`                    // ACTIVE | PAUSED | DRAFT
	Branch            string           `json:"branch,omitempty"`          // "main" (default) or draft ontology branch
	DeletedInBranch   bool             `json:"deletedInBranch,omitempty"` // true for branch CoW tombstones
	BaseHash          string           `json:"baseHash,omitempty"`        // main content hash captured at first branch edit
	CreatedBy         string           `json:"createdBy,omitempty"`
	CreatedAt         time.Time        `json:"createdAt"`
	UpdatedAt         time.Time        `json:"updatedAt"`
}

// EffectiveCascadeEnabled reports whether event-driven upstream dataset cascades are active (defaults to true).
func (d PipelineDefinition) EffectiveCascadeEnabled() bool {
	return d.CascadeEnabled == nil || *d.CascadeEnabled
}

// triggeredByDataset reports whether an enabled trigger decides when the snapshots of a dataset run this pipeline.
func (d PipelineDefinition) triggeredByDataset(name string) bool {
	return slices.ContainsFunc(d.Triggers.Upstreams, func(up PipelineUpstreamTrigger) bool {
		return up.EffectiveEnabled() && strings.EqualFold(strings.TrimSpace(up.Kind), TriggerUpstreamIcebergDataset) &&
			strings.TrimSpace(up.Name) == name
	})
}

// EffectiveDependsOnDatasets returns the deduplicated union of explicit dependsOnDatasets, dataset triggers
// and implicit SOURCE(ICEBERG_DATASET) node dataset dependencies.
func (d PipelineDefinition) EffectiveDependsOnDatasets() []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, ds := range d.DependsOnDatasets {
		add(ds)
	}
	for _, up := range d.Triggers.Upstreams {
		if strings.EqualFold(strings.TrimSpace(up.Kind), TriggerUpstreamIcebergDataset) && up.EffectiveEnabled() {
			add(up.Name)
		}
	}
	for _, n := range d.Nodes {
		if n.Kind == NodeSource && strings.EqualFold(strings.TrimSpace(n.Config.SourceKind), "ICEBERG_DATASET") {
			add(n.Config.DatasetName)
		}
	}
	return out
}

// OutputObjectTypes returns all distinct ObjectType names written by OUTPUT nodes in this pipeline.
func (d PipelineDefinition) OutputObjectTypes() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range d.Nodes {
		if n.Kind != NodeOutput {
			continue
		}
		tk := strings.ToUpper(strings.TrimSpace(n.Config.TargetKind))
		if tk == TargetIcebergDataset || (tk == "" && strings.TrimSpace(n.Config.DatasetName) != "" && strings.TrimSpace(n.Config.TargetObjectType) == "") {
			continue
		}
		name := strings.TrimSpace(n.Config.TargetObjectType)
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if len(out) == 0 && strings.TrimSpace(d.TargetObjectType) != "" {
		out = append(out, strings.TrimSpace(d.TargetObjectType))
	}
	return out
}

// OutputDatasets returns all Iceberg dataset names written by OUTPUT nodes in this pipeline.
func (d PipelineDefinition) OutputDatasets() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range d.Nodes {
		if n.Kind != NodeOutput {
			continue
		}
		tk := strings.ToUpper(strings.TrimSpace(n.Config.TargetKind))
		if tk == TargetIcebergDataset || (tk == "" && strings.TrimSpace(n.Config.DatasetName) != "" && strings.TrimSpace(n.Config.TargetObjectType) == "") {
			name := strings.TrimSpace(n.Config.DatasetName)
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

// ContentHash computes a deterministic SHA-256 digest of the branch-governed definition fields
// (excluding runtime watermarks and timestamps) for three-way conflict detection on global branch merge.
//
// Open branches hold hashes that earlier releases computed: a field added here must be absent from the JSON while a
// definition does not use it. omitempty does not leave out a struct, hence the pointer for the triggers.
func (d PipelineDefinition) ContentHash() string {
	var triggers *PipelineTriggers
	if len(d.Triggers.Upstreams) > 0 {
		triggers = &d.Triggers
	}
	payload := struct {
		APIName           string            `json:"apiName"`
		DisplayName       string            `json:"displayName"`
		Description       string            `json:"description"`
		TargetObjectType  string            `json:"targetObjectType"`
		Nodes             []PipelineNode    `json:"nodes"`
		Edges             []PipelineEdge    `json:"edges"`
		ScheduleCron      string            `json:"scheduleCron"`
		WatermarkColumn   string            `json:"watermarkColumn"`
		WatermarkLookback string            `json:"watermarkLookback"`
		DependsOnDatasets []string          `json:"dependsOnDatasets,omitempty"`
		Triggers          *PipelineTriggers `json:"triggers,omitempty"`
		CascadeEnabled    bool              `json:"cascadeEnabled"`
		CooldownSeconds   int               `json:"cooldownSeconds,omitempty"`
		Status            string            `json:"status"`
	}{
		APIName:           d.APIName,
		DisplayName:       d.DisplayName,
		Description:       d.Description,
		TargetObjectType:  d.TargetObjectType,
		Nodes:             d.Nodes,
		Edges:             d.Edges,
		ScheduleCron:      d.ScheduleCron,
		WatermarkColumn:   d.WatermarkColumn,
		WatermarkLookback: strings.TrimSpace(d.WatermarkLookback),
		DependsOnDatasets: d.DependsOnDatasets,
		Triggers:          triggers,
		CascadeEnabled:    d.EffectiveCascadeEnabled(),
		CooldownSeconds:   d.CooldownSeconds,
		Status:            d.Status,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// NodeMetric captures execution metrics for one DAG node.
type NodeMetric struct {
	NodeID      string   `json:"nodeId"`
	Kind        NodeKind `json:"kind"`
	Label       string   `json:"label"`
	InputRows   int      `json:"inputRows"`
	OutputRows  int      `json:"outputRows"`
	WarningRows int      `json:"warningRows,omitempty"`
	Quarantined int      `json:"quarantinedRows,omitempty"`
	FailedRows  int      `json:"failedRows,omitempty"`
	DurationMs  int      `json:"durationMs"`
	Status      string   `json:"status"` // OK | WARN | QUARANTINE | BLOCKED
}

// RuleResult summarizes how one Expectations rule evaluated across the batch.
type RuleResult struct {
	NodeID        string          `json:"nodeId"`
	RuleName      string          `json:"ruleName"`
	Kind          RuleKind        `json:"kind"`
	Field         string          `json:"field"`
	Severity      QualitySeverity `json:"severity"`
	EvaluatedRows int             `json:"evaluatedRows"`
	PassedRows    int             `json:"passedRows"`
	FailedRows    int             `json:"failedRows"`
	SampleReasons []string        `json:"sampleReasons,omitempty"`
}

// QualityReport aggregates all Expectations rule outcomes for a pipeline preview or run.
type QualityReport struct {
	TotalInputRows  int          `json:"totalInputRows"`
	ValidRows       int          `json:"validRows"`
	WarningRows     int          `json:"warningRows"`
	QuarantinedRows int          `json:"quarantinedRows"`
	BlockingErrors  int          `json:"blockingErrors"`
	Blocked         bool         `json:"blocked"`
	Rules           []RuleResult `json:"rules"`
}

// QuarantineRow represents one dirty record isolated by an EXPECTATIONS node.
type QuarantineRow struct {
	ID               string          `json:"id"`
	OrgID            string          `json:"orgId"`
	PipelineID       string          `json:"pipelineId"`
	RunID            string          `json:"runId"`
	Ontology         string          `json:"ontology"`
	PipelineName     string          `json:"pipelineName"`
	TargetObjectType string          `json:"targetObjectType,omitempty"`
	NodeID           string          `json:"nodeId"`
	RuleName         string          `json:"ruleName"`
	Severity         QualitySeverity `json:"severity"`
	RowPK            string          `json:"rowPk,omitempty"`
	RowPayload       map[string]any  `json:"rowPayload"`
	FailureReason    string          `json:"failureReason"`
	Status           string          `json:"status"` // QUARANTINED | REPLAYED | DISCARDED
	ReplayedBy       string          `json:"replayedBy,omitempty"`
	ReplayedAt       *time.Time      `json:"replayedAt,omitempty"`
	CreatedAt        time.Time       `json:"createdAt"`
}

// IcebergCommitRef records one atomic Apache Iceberg snapshot commit produced during a pipeline run.
type IcebergCommitRef struct {
	Dataset     string     `json:"dataset"`
	Branch      string     `json:"branch"`
	SnapshotID  SnapshotID `json:"snapshotId"`
	RowsWritten int64      `json:"rowsWritten"`
	Mode        string     `json:"mode"` // APPEND | OVERWRITE | MERGE | SCD_TYPE_2
}

// PipelineRunOutput records per-OUTPUT branch execution stats and snapshot lineage in pipeline.run_output.
type PipelineRunOutput struct {
	ID              string     `json:"id"`
	OrgID           string     `json:"orgId,omitempty"`
	RunID           string     `json:"runId"`
	PipelineID      string     `json:"pipelineId"`
	Ontology        string     `json:"ontology"`
	NodeID          string     `json:"nodeId"`
	NodeLabel       string     `json:"nodeLabel,omitempty"`
	TargetKind      string     `json:"targetKind"` // OBJECT_TYPE | ICEBERG_DATASET
	TargetName      string     `json:"targetName"`
	DatasetBranch   string     `json:"datasetBranch,omitempty"`
	WriteMode       string     `json:"writeMode,omitempty"`
	SnapshotID      SnapshotID `json:"snapshotId,omitempty"`
	InputRows       int64      `json:"inputRows"`
	OutputRows      int64      `json:"outputRows"`
	InsertedRows    int64      `json:"insertedRows"`
	UpdatedRows     int64      `json:"updatedRows"`
	QuarantinedRows int64      `json:"quarantinedRows"`
	Status          string     `json:"status"` // SUCCEEDED | BLOCKED_BY_QUALITY | FAILED
	ErrorMessage    string     `json:"errorMessage,omitempty"`
	DurationMs      int        `json:"durationMs"`
	CreatedAt       time.Time  `json:"createdAt"`
}

// PipelineRun records one persisted preview/materialization/replay execution in pipeline.run.
type PipelineRun struct {
	ID               string              `json:"id"`
	OrgID            string              `json:"orgId"`
	PipelineID       string              `json:"pipelineId"`
	Ontology         string              `json:"ontology"`
	PipelineName     string              `json:"pipelineName"`
	Mode             string              `json:"mode"`   // PREVIEW | RUN | REPLAY
	Status           string              `json:"status"` // QUEUED | RUNNING | SUCCEEDED | BLOCKED_BY_QUALITY | FAILED | CANCELLED
	TargetObjectType string              `json:"targetObjectType,omitempty"`
	InputRows        int                 `json:"inputRows"`
	OutputRows       int                 `json:"outputRows"`
	InsertedRows     int                 `json:"insertedRows"`
	UpdatedRows      int                 `json:"updatedRows"`
	WarningRows      int                 `json:"warningRows"`
	QuarantinedRows  int                 `json:"quarantinedRows"`
	CompiledSQL      string              `json:"compiledSql,omitempty"`
	NodeMetrics      []NodeMetric        `json:"nodeMetrics"`
	QualityReport    QualityReport       `json:"qualityReport"`
	WatermarkBefore  string              `json:"watermarkBefore,omitempty"`
	WatermarkAfter   string              `json:"watermarkAfter,omitempty"`
	ErrorMessage     string              `json:"errorMessage,omitempty"`
	TriggeredBy      string              `json:"triggeredBy,omitempty"`
	RunnerID         string              `json:"runnerId,omitempty"`
	HeartbeatAt      *time.Time          `json:"heartbeatAt,omitempty"`
	CancelRequested  bool                `json:"cancelRequested,omitempty"`
	IcebergCommits   []IcebergCommitRef  `json:"icebergCommits,omitempty"`
	Outputs          []PipelineRunOutput `json:"outputs,omitempty"`
	SourceCursors    map[string]int64    `json:"sourceCursors,omitempty"`
	DurationMs       int                 `json:"durationMs"`
	StartedAt        time.Time           `json:"startedAt"`
	FinishedAt       *time.Time          `json:"finishedAt,omitempty"`
}

// PreviewResult is returned by POST .../pipelines/{id}/preview (strictly read-only).
type PreviewResult struct {
	PipelineID      string                      `json:"pipelineId"`
	PipelineName    string                      `json:"pipelineName"`
	CompiledSQL     string                      `json:"compiledSql"`
	Columns         []string                    `json:"columns"`
	PreviewRows     []map[string]any            `json:"previewRows"`
	OutputPreviews  map[string][]map[string]any `json:"outputPreviews,omitempty"`
	QuarantineRows  []QuarantineRow             `json:"quarantineRows"`
	NodeMetrics     []NodeMetric                `json:"nodeMetrics"`
	QualityReport   QualityReport               `json:"qualityReport"`
	WatermarkBefore string                      `json:"watermarkBefore,omitempty"`
	WatermarkAfter  string                      `json:"watermarkAfter,omitempty"`
	DurationMs      int                         `json:"durationMs"`
}
