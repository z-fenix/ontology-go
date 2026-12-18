// Package pipeline implements declarative multi-source DAG pipelines, safe read-only CTE SQL
// compilation, Data Quality Expectations (WARN / QUARANTINE / FAIL), incremental watermarks,
// and quarantine row repair & replay.
package pipeline

import "time"

// NodeKind enumerates supported Pipeline Builder DAG node types.
type NodeKind string

const (
	NodeSource       NodeKind = "SOURCE"
	NodeFilter       NodeKind = "FILTER"
	NodeJoin         NodeKind = "JOIN"
	NodeUnion        NodeKind = "UNION"
	NodeDerive       NodeKind = "DERIVE"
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

// Write modes of an OUTPUT node. The default is WriteModeUpsert.
const (
	// WriteModeUpsert creates missing objects and updates existing ones.
	WriteModeUpsert = "UPSERT"
	// WriteModeAppendOnly creates missing objects. An object that exists, or existed and was deleted, stays untouched.
	WriteModeAppendOnly = "APPEND_ONLY"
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
	SourceKind      string           `json:"sourceKind,omitempty"` // OBJECT_TYPE | PG_TABLE | INLINE
	ObjectType      string           `json:"objectType,omitempty"`
	TableName       string           `json:"tableName,omitempty"`
	Columns         []string         `json:"columns,omitempty"`
	InlineRows      []map[string]any `json:"inlineRows,omitempty"`
	WatermarkColumn string           `json:"watermarkColumn,omitempty"`

	// FILTER
	Field  string   `json:"field,omitempty"`
	Op     string   `json:"op,omitempty"` // eq | neq | gt | gte | lt | lte | contains | starts_with | is_null | not_null | in
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`

	// JOIN
	JoinType           string   `json:"joinType,omitempty"` // INNER | LEFT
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

	// EXPECTATIONS
	Rules []QualityRule `json:"rules,omitempty"`

	// OUTPUT
	TargetObjectType string            `json:"targetObjectType,omitempty"`
	PKField          string            `json:"pkField,omitempty"`
	ColumnMapping    map[string]string `json:"columnMapping,omitempty"` // sourceCol -> targetProp
	WriteMode        string            `json:"writeMode,omitempty"`     // UPSERT | APPEND_ONLY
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
	WatermarkLookback string    `json:"watermarkLookback,omitempty"`
	Status            string    `json:"status"` // ACTIVE | PAUSED | DRAFT
	CreatedBy         string    `json:"createdBy,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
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

// PipelineRun records one persisted preview/materialization/replay execution in pipeline.run.
type PipelineRun struct {
	ID               string        `json:"id"`
	OrgID            string        `json:"orgId"`
	PipelineID       string        `json:"pipelineId"`
	Ontology         string        `json:"ontology"`
	PipelineName     string        `json:"pipelineName"`
	Mode             string        `json:"mode"`   // PREVIEW | RUN | REPLAY
	Status           string        `json:"status"` // RUNNING | SUCCEEDED | BLOCKED_BY_QUALITY | FAILED
	TargetObjectType string        `json:"targetObjectType,omitempty"`
	InputRows        int           `json:"inputRows"`
	OutputRows       int           `json:"outputRows"`
	InsertedRows     int           `json:"insertedRows"`
	UpdatedRows      int           `json:"updatedRows"`
	WarningRows      int           `json:"warningRows"`
	QuarantinedRows  int           `json:"quarantinedRows"`
	CompiledSQL      string        `json:"compiledSql,omitempty"`
	NodeMetrics      []NodeMetric  `json:"nodeMetrics"`
	QualityReport    QualityReport `json:"qualityReport"`
	WatermarkBefore  string        `json:"watermarkBefore,omitempty"`
	WatermarkAfter   string        `json:"watermarkAfter,omitempty"`
	ErrorMessage     string        `json:"errorMessage,omitempty"`
	TriggeredBy      string        `json:"triggeredBy,omitempty"`
	DurationMs       int           `json:"durationMs"`
	StartedAt        time.Time     `json:"startedAt"`
	FinishedAt       *time.Time    `json:"finishedAt,omitempty"`
}

// PreviewResult is returned by POST .../pipelines/{id}/preview (strictly read-only).
type PreviewResult struct {
	PipelineID      string           `json:"pipelineId"`
	PipelineName    string           `json:"pipelineName"`
	CompiledSQL     string           `json:"compiledSql"`
	Columns         []string         `json:"columns"`
	PreviewRows     []map[string]any `json:"previewRows"`
	QuarantineRows  []QuarantineRow  `json:"quarantineRows"`
	NodeMetrics     []NodeMetric     `json:"nodeMetrics"`
	QualityReport   QualityReport    `json:"qualityReport"`
	WatermarkBefore string           `json:"watermarkBefore,omitempty"`
	WatermarkAfter  string           `json:"watermarkAfter,omitempty"`
	DurationMs      int              `json:"durationMs"`
}
