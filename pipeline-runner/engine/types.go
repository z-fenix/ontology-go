package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SnapshotID is a 64-bit Apache Iceberg snapshot identifier serialized as a JSON string
// to preserve full 64-bit precision across JavaScript/browser clients while accepting both
// string and integer JSON inputs.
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

// APIError carries an HTTP status code and machine-readable code across pipeline-runner HTTP responses.
type APIError struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

func NewAPIError(status int, code, format string, args ...any) *APIError {
	return &APIError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// NodeKind mirrors internal/pipeline.NodeKind.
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

type DeriveExpr struct {
	OutputField string `json:"outputField"`
	Op          string `json:"op"`
	LeftField   string `json:"leftField,omitempty"`
	RightField  string `json:"rightField,omitempty"`
	Literal     string `json:"literal,omitempty"`
}

type AggregateExpr struct {
	OutputField string   `json:"outputField"`
	Op          string   `json:"op"` // COUNT | SUM | AVG | MIN | MAX | COUNT_DISTINCT | PERCENTILE
	Field       string   `json:"field,omitempty"`
	Percentile  *float64 `json:"percentile,omitempty"`
}

type WindowOrderField struct {
	Field     string `json:"field"`
	Direction string `json:"direction,omitempty"` // ASC (default) | DESC
}

type WindowExpr struct {
	OutputField    string `json:"outputField"`
	Fn             string `json:"fn"` // DEDUPLICATE | ROW_NUMBER | RANK | DENSE_RANK | LAG | LEAD | SUM | AVG | MIN | MAX | COUNT
	Field          string `json:"field,omitempty"`
	Offset         int    `json:"offset,omitempty"`
	DefaultValue   string `json:"defaultValue,omitempty"`
	FramePreceding *int   `json:"framePreceding,omitempty"`
	FrameFollowing *int   `json:"frameFollowing,omitempty"`
}

type QualityRule struct {
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Field         string   `json:"field"`
	Min           *float64 `json:"min,omitempty"`
	Max           *float64 `json:"max,omitempty"`
	Pattern       string   `json:"pattern,omitempty"`
	AllowedValues []string `json:"allowedValues,omitempty"`
	RefObjectType string   `json:"refObjectType,omitempty"`
	Severity      string   `json:"severity"` // WARN | QUARANTINE | FAIL
	Message       string   `json:"message,omitempty"`
}

type NodeConfig struct {
	SourceKind        string           `json:"sourceKind,omitempty"`
	ObjectType        string           `json:"objectType,omitempty"`
	TableName         string           `json:"tableName,omitempty"`
	Columns           []string         `json:"columns,omitempty"`
	InlineRows        []map[string]any `json:"inlineRows,omitempty"`
	WatermarkColumn   string           `json:"watermarkColumn,omitempty"`
	ConnectorName     string           `json:"connectorName,omitempty"`
	ConnectorFormat   string           `json:"connectorFormat,omitempty"`
	ResourcePath      string           `json:"resourcePath,omitempty"`
	DatasetName       string           `json:"datasetName,omitempty"`
	DatasetBranch     string           `json:"datasetBranch,omitempty"`
	DatasetSnapshotID SnapshotID       `json:"datasetSnapshotId,omitempty"`
	IncrementalMode   string           `json:"incrementalMode,omitempty"`

	Field  string   `json:"field,omitempty"`
	Op     string   `json:"op,omitempty"`
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`

	JoinType           string   `json:"joinType,omitempty"`
	LeftNodeID         string   `json:"leftNodeId,omitempty"`
	RightNodeID        string   `json:"rightNodeId,omitempty"`
	LeftKey            string   `json:"leftKey,omitempty"`
	RightKey           string   `json:"rightKey,omitempty"`
	RightPrefix        string   `json:"rightPrefix,omitempty"`
	SelectRightColumns []string `json:"selectRightColumns,omitempty"`

	UnionMode string `json:"unionMode,omitempty"`

	Expressions []DeriveExpr `json:"expressions,omitempty"`

	GroupBy      []string        `json:"groupBy,omitempty"`
	Aggregations []AggregateExpr `json:"aggregations,omitempty"`

	WindowMode    string             `json:"windowMode,omitempty"`
	PartitionBy   []string           `json:"partitionBy,omitempty"`
	WindowOrderBy []WindowOrderField `json:"windowOrderBy,omitempty"`
	Windows       []WindowExpr       `json:"windows,omitempty"`

	PivotMode           string   `json:"pivotMode,omitempty"`
	PivotGroupBy        []string `json:"pivotGroupBy,omitempty"`
	PivotOnField        string   `json:"pivotOnField,omitempty"`
	PivotValueField     string   `json:"pivotValueField,omitempty"`
	PivotValues         []string `json:"pivotValues,omitempty"`
	PivotAgg            string   `json:"pivotAgg,omitempty"`
	UnpivotKeepColumns  []string `json:"unpivotKeepColumns,omitempty"`
	UnpivotValueColumns []string `json:"unpivotValueColumns,omitempty"`
	UnpivotNameColumn   string   `json:"unpivotNameColumn,omitempty"`
	UnpivotValueColumn  string   `json:"unpivotValueColumn,omitempty"`

	SQL          string            `json:"sql,omitempty"`
	InputAliases map[string]string `json:"inputAliases,omitempty"`

	RuntimeName    string         `json:"runtimeName,omitempty"`
	FunctionRef    string         `json:"functionRef,omitempty"`
	TransferMode   string         `json:"transferMode,omitempty"`
	BatchSize      int            `json:"batchSize,omitempty"`
	TimeoutSeconds int            `json:"timeoutSeconds,omitempty"`
	Params         map[string]any `json:"params,omitempty"`

	LogicFunction string            `json:"logicFunction,omitempty"`
	InputMapping  map[string]string `json:"inputMapping,omitempty"`
	OutputColumns map[string]string `json:"outputColumns,omitempty"`
	ProviderMode  string            `json:"providerMode,omitempty"`
	PromptVersion string            `json:"promptVersion,omitempty"`
	MaxRows       int               `json:"maxRows,omitempty"`
	Concurrency   int               `json:"concurrency,omitempty"`
	OnError       string            `json:"onError,omitempty"`

	Rules []QualityRule `json:"rules,omitempty"`

	TargetKind               string            `json:"targetKind,omitempty"`
	TargetObjectType         string            `json:"targetObjectType,omitempty"`
	PKField                  string            `json:"pkField,omitempty"`
	ColumnMapping            map[string]string `json:"columnMapping,omitempty"`
	WriteMode                string            `json:"writeMode,omitempty"`
	DatasetWriteMode         string            `json:"datasetWriteMode,omitempty"`
	MergeKeys                []string          `json:"mergeKeys,omitempty"`
	DeleteWhen               string            `json:"deleteWhen,omitempty"`
	PartialUpdate            bool              `json:"partialUpdate,omitempty"`
	BusinessKeys             []string          `json:"businessKeys,omitempty"`
	OrderByColumn            string            `json:"orderByColumn,omitempty"`
	CloseDeletedRows         bool              `json:"closeDeletedRows,omitempty"`
	ExpectedParentSnapshotID SnapshotID        `json:"expectedParentSnapshotId,omitempty"`
	SchemaEvolution          string            `json:"schemaEvolution,omitempty"`
	DatasetMarkings          []string          `json:"datasetMarkings,omitempty"`
}

type PipelineNode struct {
	ID     string     `json:"id"`
	Kind   NodeKind   `json:"kind"`
	Label  string     `json:"label"`
	Config NodeConfig `json:"config"`
}

type PipelineEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
}

type PipelineDefinition struct {
	ID                string           `json:"id"`
	OrgID             string           `json:"orgId"`
	Ontology          string           `json:"ontology"`
	APIName           string           `json:"apiName"`
	DisplayName       string           `json:"displayName"`
	Description       string           `json:"description,omitempty"`
	TargetObjectType  string           `json:"targetObjectType,omitempty"`
	Nodes             []PipelineNode   `json:"nodes"`
	Edges             []PipelineEdge   `json:"edges"`
	ScheduleCron      string           `json:"scheduleCron,omitempty"`
	WatermarkColumn   string           `json:"watermarkColumn,omitempty"`
	WatermarkValue    string           `json:"watermarkValue,omitempty"`
	WatermarkLookback string           `json:"watermarkLookback,omitempty"`
	SnapshotCursors   map[string]int64 `json:"snapshotCursors,omitempty"`
	Status            string           `json:"status"`
}

type ConnectorSecret struct {
	Name string `json:"name"`
	// DeploymentAddress says that the operator configured the address. The egress policy decides about any other.
	DeploymentAddress bool `json:"deploymentAddress,omitempty"`

	Kind        string            `json:"kind"`
	DSN         string            `json:"dsn,omitempty"`
	BaseURL     string            `json:"baseUrl,omitempty"`
	AuthHeader  string            `json:"authHeader,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	S3Endpoint  string            `json:"s3Endpoint,omitempty"`
	S3Region    string            `json:"s3Region,omitempty"`
	S3Bucket    string            `json:"s3Bucket,omitempty"`
	S3Prefix    string            `json:"s3Prefix,omitempty"`
	S3AccessKey string            `json:"s3AccessKey,omitempty"`
	S3SecretKey string            `json:"s3SecretKey,omitempty"`
	S3PathStyle bool              `json:"s3PathStyle,omitempty"`
}

type PythonTarget struct {
	RuntimeName string `json:"runtimeName"`
	BaseURL     string `json:"baseUrl"`
	Token       string `json:"token,omitempty"`
}

type AIPLogicTarget struct {
	BaseURL    string            `json:"baseUrl"`
	AuthHeader string            `json:"authHeader,omitempty"`
	Actor      string            `json:"actor,omitempty"`
	OrgID      string            `json:"orgId,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
}

type ObjectSourceMeta struct {
	ObjectType  string            `json:"objectType"`
	TableName   string            `json:"tableName"`
	PKColumn    string            `json:"pkColumn"`
	Columns     []string          `json:"columns,omitempty"`     // the stored properties
	ColumnNames map[string]string `json:"columnNames,omitempty"` // property -> column of TableName
}

type JobRequest struct {
	RunID            string                      `json:"runId"`
	OrgID            string                      `json:"orgId"`
	Ontology         string                      `json:"ontology"`
	CatalogNamespace string                      `json:"catalogNamespace"`
	Mode             string                      `json:"mode"` // PREVIEW | RUN
	Limit            int                         `json:"limit,omitempty"`
	TriggeredBy      string                      `json:"triggeredBy,omitempty"`
	Definition       PipelineDefinition          `json:"definition"`
	ObjectSources    map[string]ObjectSourceMeta `json:"objectSources,omitempty"`
	Connectors       map[string]ConnectorSecret  `json:"connectors,omitempty"`
	PythonTargets    map[string]PythonTarget     `json:"pythonTargets,omitempty"`
	AIPLogicTarget   *AIPLogicTarget             `json:"aipLogicTarget,omitempty"`
	CallbackURL      string                      `json:"callbackUrl,omitempty"`
	CallbackToken    string                      `json:"callbackToken,omitempty"`
	// Progress is what the last run recorded. It comes from the database, not with the request.
	Progress *Progress `json:"-"`
}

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
	Status      string   `json:"status"`
}

type RuleResult struct {
	NodeID        string   `json:"nodeId"`
	RuleName      string   `json:"ruleName"`
	Kind          string   `json:"kind"`
	Field         string   `json:"field"`
	Severity      string   `json:"severity"`
	EvaluatedRows int      `json:"evaluatedRows"`
	PassedRows    int      `json:"passedRows"`
	FailedRows    int      `json:"failedRows"`
	SampleReasons []string `json:"sampleReasons,omitempty"`
}

type QualityReport struct {
	TotalInputRows  int          `json:"totalInputRows"`
	ValidRows       int          `json:"validRows"`
	WarningRows     int          `json:"warningRows"`
	QuarantinedRows int          `json:"quarantinedRows"`
	BlockingErrors  int          `json:"blockingErrors"`
	Blocked         bool         `json:"blocked"`
	Rules           []RuleResult `json:"rules"`
}

type QuarantineRow struct {
	ID               string         `json:"id,omitempty"`
	OrgID            string         `json:"orgId,omitempty"`
	PipelineID       string         `json:"pipelineId,omitempty"`
	RunID            string         `json:"runId,omitempty"`
	Ontology         string         `json:"ontology,omitempty"`
	PipelineName     string         `json:"pipelineName,omitempty"`
	TargetObjectType string         `json:"targetObjectType,omitempty"`
	NodeID           string         `json:"nodeId"`
	RuleName         string         `json:"ruleName"`
	Severity         string         `json:"severity"`
	RowPK            string         `json:"rowPk,omitempty"`
	RowPayload       map[string]any `json:"rowPayload"`
	FailureReason    string         `json:"failureReason"`
	Status           string         `json:"status"`
	CreatedAt        time.Time      `json:"createdAt"`
}

type IcebergCommitRef struct {
	Dataset     string     `json:"dataset"`
	Branch      string     `json:"branch"`
	SnapshotID  SnapshotID `json:"snapshotId"`
	RowsWritten int64      `json:"rowsWritten"`
	Mode        string     `json:"mode"`
}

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

type PipelineRun struct {
	ID               string              `json:"id"`
	OrgID            string              `json:"orgId"`
	PipelineID       string              `json:"pipelineId"`
	Ontology         string              `json:"ontology"`
	PipelineName     string              `json:"pipelineName"`
	Mode             string              `json:"mode"`
	Status           string              `json:"status"`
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

type MaterializeRequest struct {
	RunID            string             `json:"runId"`
	OrgID            string             `json:"orgId"`
	Ontology         string             `json:"ontology"`
	PipelineID       string             `json:"pipelineId"`
	PipelineName     string             `json:"pipelineName"`
	TargetObjectType string             `json:"targetObjectType"`
	OutputNodeID     string             `json:"outputNodeId"`
	Rows             []map[string]any   `json:"rows"`                    // oldest first
	RowWatermarks    []string           `json:"rowWatermarks,omitempty"` // with a look-back: the watermark value of each row
	WatermarkType    string             `json:"watermarkType,omitempty"` // and their type in PostgreSQL
	LookbackKnown    bool               `json:"lookbackKnown,omitempty"` // the last run recorded all of the look-back
	WatermarkAfter   string             `json:"watermarkAfter,omitempty"`
	IcebergCommits   []IcebergCommitRef `json:"icebergCommits,omitempty"`
	SourceCursors    map[string]int64   `json:"sourceCursors,omitempty"`
	CompiledSQL      string             `json:"compiledSql,omitempty"`
	NodeMetrics      []NodeMetric       `json:"nodeMetrics,omitempty"`
	TriggeredBy      string             `json:"triggeredBy,omitempty"`
}

type MaterializeResult struct {
	Status          string        `json:"status"`
	InputRows       int           `json:"inputRows"`
	OutputRows      int           `json:"outputRows"`
	InsertedRows    int           `json:"insertedRows"`
	UpdatedRows     int           `json:"updatedRows"`
	WarningRows     int           `json:"warningRows"`
	QuarantinedRows int           `json:"quarantinedRows"`
	QualityReport   QualityReport `json:"qualityReport"`
}

type DatasetSchemaField struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

type DatasetSnapshot struct {
	SnapshotID       SnapshotID        `json:"snapshotId"`
	ParentSnapshotID SnapshotID        `json:"parentSnapshotId,omitempty"`
	SequenceNumber   int64             `json:"sequenceNumber"`
	TimestampMs      int64             `json:"timestampMs"`
	Operation        string            `json:"operation"`
	Summary          map[string]string `json:"summary,omitempty"`
	ManifestList     string            `json:"manifestList,omitempty"`
}

type DatasetBranch struct {
	Name       string     `json:"name"`
	Type       string     `json:"type"`
	SnapshotID SnapshotID `json:"snapshotId"`
}

type DatasetInspectResult struct {
	Schema            []DatasetSchemaField `json:"schema"`
	Snapshots         []DatasetSnapshot    `json:"snapshots"`
	Branches          []DatasetBranch      `json:"branches"`
	CurrentSnapshotID SnapshotID           `json:"currentSnapshotId"`
	WarehouseLocation string               `json:"warehouseLocation,omitempty"`
}

type DatasetPreviewResult struct {
	Dataset    string               `json:"dataset"`
	Branch     string               `json:"branch,omitempty"`
	SnapshotID SnapshotID           `json:"snapshotId"`
	Schema     []DatasetSchemaField `json:"schema"`
	Columns    []string             `json:"columns"`
	Rows       []map[string]any     `json:"rows"`
	DurationMs int64                `json:"durationMs"`
}

type DatasetRequest struct {
	OrgID           string               `json:"orgId"`
	Ontology        string               `json:"ontology"`
	Namespace       string               `json:"namespace"`
	Dataset         string               `json:"dataset"`
	Branch          string               `json:"branch,omitempty"`
	TargetBranch    string               `json:"targetBranch,omitempty"`
	FromBranch      string               `json:"fromBranch,omitempty"`
	SnapshotID      SnapshotID           `json:"snapshotId,omitempty"`
	Limit           int                  `json:"limit,omitempty"`
	Schema          []DatasetSchemaField `json:"schema,omitempty"`
	SchemaEvolution string               `json:"schemaEvolution,omitempty"`
}

// DatasetWriteRequest commits rows directly into a managed Apache Iceberg v2 dataset
// (used by Ontology-to-Iceberg Materializations and Object TTL Auto-Archiving).
type DatasetWriteRequest struct {
	OrgID                    string     `json:"orgId"`
	Ontology                 string     `json:"ontology"`
	Namespace                string     `json:"namespace"`
	Dataset                  string     `json:"dataset"`
	Branch                   string     `json:"branch,omitempty"`
	Mode                     string     `json:"mode,omitempty"` // APPEND | OVERWRITE | MERGE | SCD_TYPE_2
	MergeKeys                []string   `json:"mergeKeys,omitempty"`
	DeleteWhen               string     `json:"deleteWhen,omitempty"`
	PartialUpdate            bool       `json:"partialUpdate,omitempty"`
	BusinessKeys             []string   `json:"businessKeys,omitempty"`
	OrderByColumn            string     `json:"orderByColumn,omitempty"`
	CloseDeletedRows         bool       `json:"closeDeletedRows,omitempty"`
	ExpectedParentSnapshotID SnapshotID `json:"expectedParentSnapshotId,omitempty"`
	SchemaEvolution          string     `json:"schemaEvolution,omitempty"` // STRICT | ADD_COLUMNS
	RunID                    string     `json:"runId,omitempty"`
	Columns                  []string   `json:"columns,omitempty"`
	// ColumnTypes has the types of new columns for which no row has a value: boolean, long or double, else text.
	ColumnTypes map[string]string `json:"columnTypes,omitempty"`
	Rows        []map[string]any  `json:"rows"`
}

// DatasetWriteResult reports the committed Iceberg snapshot ID and verified row count.
type DatasetWriteResult struct {
	Dataset     string     `json:"dataset"`
	Namespace   string     `json:"namespace"`
	Branch      string     `json:"branch"`
	SnapshotID  SnapshotID `json:"snapshotId"`
	WrittenRows int64      `json:"writtenRows"`
}

// DatasetQueryRequest executes a read-only parameterized SQL query over a managed Apache Iceberg snapshot
// inside an isolated, zero-network DuckDB sandbox (`SET enable_external_access = false`).
type DatasetQueryRequest struct {
	OrgID          string     `json:"orgId,omitempty"`
	Ontology       string     `json:"ontology,omitempty"`
	Namespace      string     `json:"namespace"`
	Dataset        string     `json:"dataset"`
	Branch         string     `json:"branch,omitempty"`
	FallbackToMain bool       `json:"fallbackToMain,omitempty"`
	SnapshotID     SnapshotID `json:"snapshotId,omitempty"`
	SQL            string     `json:"sql"`
	Args           []any      `json:"args,omitempty"`
}

// DatasetQueryResult returns ordered columns and positional row values produced by DatasetQueryRequest.
type DatasetQueryResult struct {
	Dataset    string     `json:"dataset"`
	Branch     string     `json:"branch"`
	SnapshotID SnapshotID `json:"snapshotId"`
	Columns    []string   `json:"columns"`
	Rows       [][]any    `json:"rows"`
	DurationMs int64      `json:"durationMs"`
}

// TimeSeriesPoint is one timestamped telemetry sample returned by vectorized DuckDB dataset rollups.
type TimeSeriesPoint struct {
	Timestamp time.Time `json:"ts"`
	Value     float64   `json:"value"`
}

// TimeSeriesRollupRequest asks pipeline-runner to perform a read-only zero-network DuckDB vectorized
// timeseries query/rollup over a managed Apache Iceberg dataset snapshot.
type TimeSeriesRollupRequest struct {
	OrgID           string     `json:"orgId,omitempty"`
	Ontology        string     `json:"ontology,omitempty"`
	Namespace       string     `json:"namespace"`
	Dataset         string     `json:"dataset"`
	Branch          string     `json:"branch,omitempty"`
	FallbackToMain  bool       `json:"fallbackToMain,omitempty"`
	SnapshotID      SnapshotID `json:"snapshotId,omitempty"`
	SeriesIDColumn  string     `json:"seriesIdColumn,omitempty"`
	TimestampColumn string     `json:"timestampColumn,omitempty"`
	ValueColumn     string     `json:"valueColumn,omitempty"`
	SeriesIDs       []string   `json:"seriesIds"`
	From            string     `json:"from"`
	To              string     `json:"to"`
	ToExclusive     bool       `json:"toExclusive,omitempty"`
	BucketSeconds   int64      `json:"bucketSeconds,omitempty"`
	Agg             string     `json:"agg,omitempty"` // raw | avg | min | max | sum | last | count
	LimitPerSeries  int        `json:"limitPerSeries,omitempty"`
}

// TimeSeriesRollupResult returns vectorized per-series points and truncation flags.
type TimeSeriesRollupResult struct {
	Dataset    string                       `json:"dataset"`
	Branch     string                       `json:"branch"`
	SnapshotID SnapshotID                   `json:"snapshotId"`
	Series     map[string][]TimeSeriesPoint `json:"series"`
	Truncated  map[string]bool              `json:"truncated,omitempty"`
	DurationMs int64                        `json:"durationMs"`
}
