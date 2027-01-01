package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// ErrRunnerUnavailable is returned when standalone pipeline-runner is required but not configured or unreachable.
var ErrRunnerUnavailable = errors.New("standalone pipeline-runner service is not configured or unavailable")

// RunnerAPIError preserves structured HTTP status and machine error codes from pipeline-runner.
type RunnerAPIError struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RunnerAPIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("pipeline-runner (%d %s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("pipeline-runner (HTTP %d): %s", e.Status, e.Message)
}

// RunnerConnectorSecret carries least-privilege, per-job decrypted credentials for one referenced connector.
// Registered as a DuckDB TEMPORARY SECRET in memory only and destroyed when the job finishes.
type RunnerConnectorSecret struct {
	Name string `json:"name"`
	// DeploymentAddress says that the operator configured the address, which may lead anywhere. About every other
	// address pipeline-runner asks OMS before it connects, see RunnerEgressCheck.
	DeploymentAddress bool `json:"deploymentAddress,omitempty"`

	Kind        string            `json:"kind"` // postgres | mysql | s3_parquet | rest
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

// RunnerPythonTarget carries resolved HTTP endpoint metadata for one PYTHON @transform node.
type RunnerPythonTarget struct {
	RuntimeName string `json:"runtimeName"`
	BaseURL     string `json:"baseUrl"`
	Token       string `json:"token,omitempty"`
}

// RunnerAIPLogicTarget carries resolved agent-service endpoint and forwarded caller identity
// for executing AIP_LOGIC batch transform nodes under full quota, PII redaction, and authz governance.
type RunnerAIPLogicTarget struct {
	BaseURL    string            `json:"baseUrl"`
	AuthHeader string            `json:"authHeader,omitempty"`
	Actor      string            `json:"actor,omitempty"`
	OrgID      string            `json:"orgId,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
}

// RunnerObjectSourceMeta tells pipeline-runner how to read an Ontology OBJECT_TYPE source table safely.
type RunnerObjectSourceMeta struct {
	ObjectType  string            `json:"objectType"`
	TableName   string            `json:"tableName"` // e.g. obj.mro_work_order
	PKColumn    string            `json:"pkColumn"`
	Columns     []string          `json:"columns,omitempty"`     // the stored properties
	ColumnNames map[string]string `json:"columnNames,omitempty"` // property -> column of TableName
}

// RunnerJobRequest is the complete self-contained execution payload sent from OMS/Automate to pipeline-runner.
type RunnerJobRequest struct {
	RunID            string                            `json:"runId"`
	OrgID            string                            `json:"orgId"`
	Ontology         string                            `json:"ontology"`
	CatalogNamespace string                            `json:"catalogNamespace"`
	Mode             string                            `json:"mode"` // PREVIEW | RUN
	Limit            int                               `json:"limit,omitempty"`
	TriggeredBy      string                            `json:"triggeredBy,omitempty"`
	Definition       PipelineDefinition                `json:"definition"`
	ObjectSources    map[string]RunnerObjectSourceMeta `json:"objectSources,omitempty"`
	Connectors       map[string]RunnerConnectorSecret  `json:"connectors,omitempty"`
	PythonTargets    map[string]RunnerPythonTarget     `json:"pythonTargets,omitempty"`
	AIPLogicTarget   *RunnerAIPLogicTarget             `json:"aipLogicTarget,omitempty"`
	CallbackURL      string                            `json:"callbackUrl,omitempty"`
	CallbackToken    string                            `json:"callbackToken,omitempty"`
}

// RunnerMaterializeRequest is POSTed by pipeline-runner to OMS /internal/pipelines/runs/{runId}/materialize
// when a pipeline has an OBJECT_TYPE OUTPUT node.
type RunnerMaterializeRequest struct {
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
	// FinalBatch has no effect. A pipeline-runner of an earlier release sends it, and unknown fields are refused.
	FinalBatch bool `json:"finalBatch"`
}

// RunnerEgressCheck is POSTed by pipeline-runner to OMS /internal/pipelines/egress/check before it connects to the
// address of a connector: does the egress policy of the organization allow it? OMS answers for the policy as it is now.
type RunnerEgressCheck struct {
	OrgID    string `json:"orgId"`
	Protocol string `json:"protocol"` // http | https | tcp
	Host     string `json:"host"`     // name[:port] as configured or redirected to
	// Address is the IP address that Host resolved to. It is empty before that, and if a proxy resolves the name.
	Address string `json:"address,omitempty"`
}

// RunnerEgressDecision answers a RunnerEgressCheck.
type RunnerEgressDecision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// RunnerMaterializeResult summarizes rows materialized and quarantined by OMS/objstore.
type RunnerMaterializeResult struct {
	Status          string        `json:"status"`
	InputRows       int           `json:"inputRows"`
	OutputRows      int           `json:"outputRows"`
	InsertedRows    int           `json:"insertedRows"`
	UpdatedRows     int           `json:"updatedRows"`
	WarningRows     int           `json:"warningRows"`
	QuarantinedRows int           `json:"quarantinedRows"`
	QualityReport   QualityReport `json:"qualityReport"`
}

// RunnerDatasetRequest carries catalog coordinates for dataset lifecycle endpoints on pipeline-runner.
type RunnerDatasetRequest struct {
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

// RunnerClient communicates with the standalone DuckDB + Apache Iceberg pipeline-runner service.
type RunnerClient struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// NewRunnerClient creates a client pointing at baseURL with bearer authentication token.
func NewRunnerClient(baseURL, token string) *RunnerClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil
	}
	return &RunnerClient{
		BaseURL: baseURL,
		Token:   strings.TrimSpace(token),
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

// NewRunnerClientFromEnv reads ONTO_PIPELINE_RUNNER_URL and ONTO_PIPELINE_RUNNER_TOKEN.
func NewRunnerClientFromEnv() *RunnerClient {
	return NewRunnerClient(os.Getenv("ONTO_PIPELINE_RUNNER_URL"), os.Getenv("ONTO_PIPELINE_RUNNER_TOKEN"))
}

func (c *RunnerClient) doJSON(ctx context.Context, method, path string, reqBody, respBody any) error {
	if c == nil || c.BaseURL == "" {
		return ErrRunnerUnavailable
	}
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal runner request: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	cli := c.HTTP
	if cli == nil {
		cli = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRunnerUnavailable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		apiErr := &RunnerAPIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(data))}
		var parsed struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		if json.Unmarshal(data, &parsed) == nil {
			if parsed.Code != "" {
				apiErr.Code = parsed.Code
			}
			if parsed.Message != "" {
				apiErr.Message = parsed.Message
			} else if parsed.Error != "" {
				apiErr.Message = parsed.Error
			}
		}
		return apiErr
	}
	if respBody != nil && len(data) > 0 {
		if err := json.Unmarshal(data, respBody); err != nil {
			return fmt.Errorf("decode runner response: %w", err)
		}
	}
	return nil
}

// Preview runs a short-timeout synchronous preview DAG in DuckDB.
func (c *RunnerClient) Preview(ctx context.Context, req RunnerJobRequest) (*PreviewResult, error) {
	var out PreviewResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/preview", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SubmitJob dispatches an asynchronous pipeline execution job to pipeline-runner.
func (c *RunnerClient) SubmitJob(ctx context.Context, req RunnerJobRequest) (*PipelineRun, error) {
	var out PipelineRun
	if err := c.doJSON(ctx, http.MethodPost, "/v1/jobs", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelJob interrupts an in-flight pipeline execution job.
func (c *RunnerClient) CancelJob(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/jobs/"+url.PathEscape(runID)+"/cancel", nil, nil)
}

// CreateDataset initializes an Iceberg v2 table in the PostgreSQL SQL Catalog + S3 warehouse.
func (c *RunnerClient) CreateDataset(ctx context.Context, req RunnerDatasetRequest) (map[string]any, error) {
	var out map[string]any
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/create", req, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteDataset drops the Iceberg table metadata entry from the catalog.
func (c *RunnerClient) DeleteDataset(ctx context.Context, req RunnerDatasetRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/datasets/drop", req, nil)
}

// DatasetInspectResult holds schema, snapshots, and branches for an Iceberg table.
type DatasetInspectResult struct {
	Schema            []DatasetSchemaField `json:"schema"`
	Snapshots         []DatasetSnapshot    `json:"snapshots"`
	Branches          []DatasetBranch      `json:"branches"`
	CurrentSnapshotID SnapshotID           `json:"currentSnapshotId"`
	WarehouseLocation string               `json:"warehouseLocation,omitempty"`
}

// DatasetMergeResult is the lossless typed result of an Iceberg Fast-Forward branch merge.
type DatasetMergeResult struct {
	Dataset      string     `json:"dataset"`
	FromBranch   string     `json:"fromBranch"`
	TargetBranch string     `json:"targetBranch"`
	SnapshotID   SnapshotID `json:"snapshotId"`
	Strategy     string     `json:"strategy"`
}

// DatasetRollbackResult is the lossless typed result of an Iceberg snapshot rollback.
type DatasetRollbackResult struct {
	Dataset      string     `json:"dataset"`
	TargetBranch string     `json:"targetBranch"`
	SnapshotID   SnapshotID `json:"snapshotId"`
}

func (c *RunnerClient) InspectDataset(ctx context.Context, req RunnerDatasetRequest) (*DatasetInspectResult, error) {
	var out DatasetInspectResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/inspect", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateBranch creates a named Iceberg branch (at snapshotId or current main snapshot).
func (c *RunnerClient) CreateBranch(ctx context.Context, req RunnerDatasetRequest) (*DatasetBranch, error) {
	var out DatasetBranch
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/branches/create", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MergeBranch performs an atomic Fast-Forward merge of FromBranch into TargetBranch (409 BRANCH_DIVERGED if diverged).
func (c *RunnerClient) MergeBranch(ctx context.Context, req RunnerDatasetRequest) (*DatasetMergeResult, error) {
	var out DatasetMergeResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/branches/merge", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RollbackDataset rolls the dataset's target branch back to snapshotId while preserving snapshot history.
func (c *RunnerClient) RollbackDataset(ctx context.Context, req RunnerDatasetRequest) (*DatasetRollbackResult, error) {
	var out DatasetRollbackResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/rollback", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PreviewDataset scans a sample of rows at the given branch or historical snapshotId (Time-Travel).
func (c *RunnerClient) PreviewDataset(ctx context.Context, req RunnerDatasetRequest) (*DatasetPreviewResult, error) {
	var out DatasetPreviewResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/preview", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunnerDatasetWriteRequest commits tabular rows directly into a managed Apache Iceberg v2 dataset.
type RunnerDatasetWriteRequest struct {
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

// RunnerDatasetWriteResult returns the atomic Apache Iceberg snapshot ID and verified row count.
type RunnerDatasetWriteResult struct {
	Dataset     string     `json:"dataset"`
	Namespace   string     `json:"namespace"`
	Branch      string     `json:"branch"`
	SnapshotID  SnapshotID `json:"snapshotId"`
	WrittenRows int64      `json:"writtenRows"`
}

// WriteDatasetRows atomically appends or overwrites rows in a managed Apache Iceberg dataset.
func (c *RunnerClient) WriteDatasetRows(ctx context.Context, req RunnerDatasetWriteRequest) (*RunnerDatasetWriteResult, error) {
	var out RunnerDatasetWriteResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/write", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunnerDatasetQueryRequest asks pipeline-runner to execute a read-only zero-network DuckDB query
// over a managed Apache Iceberg dataset snapshot.
type RunnerDatasetQueryRequest struct {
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

// RunnerDatasetQueryResult returns ordered columns and positional row values from a DuckDB Iceberg query.
type RunnerDatasetQueryResult struct {
	Dataset    string     `json:"dataset"`
	Branch     string     `json:"branch"`
	SnapshotID SnapshotID `json:"snapshotId"`
	Columns    []string   `json:"columns"`
	Rows       [][]any    `json:"rows"`
	DurationMs int64      `json:"durationMs"`
}

// QueryDataset executes a read-only parameterized DuckDB SQL query against a hosted Iceberg dataset snapshot.
func (c *RunnerClient) QueryDataset(ctx context.Context, req RunnerDatasetQueryRequest) (*RunnerDatasetQueryResult, error) {
	var out RunnerDatasetQueryResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/query", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunnerTimeSeriesPoint is one timestamped point returned by pipeline-runner's DuckDB timeseries rollup.
type RunnerTimeSeriesPoint struct {
	Timestamp time.Time `json:"ts"`
	Value     float64   `json:"value"`
}

// RunnerTimeSeriesRollupRequest asks pipeline-runner to perform a zero-network DuckDB vectorized
// timeseries query/rollup against a managed Apache Iceberg dataset.
type RunnerTimeSeriesRollupRequest struct {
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
	Agg             string     `json:"agg,omitempty"`
	LimitPerSeries  int        `json:"limitPerSeries,omitempty"`
}

// RunnerTimeSeriesRollupResult holds per-series points and truncation flags from DuckDB Iceberg rollup.
type RunnerTimeSeriesRollupResult struct {
	Dataset    string                             `json:"dataset"`
	Branch     string                             `json:"branch"`
	SnapshotID SnapshotID                         `json:"snapshotId"`
	Series     map[string][]RunnerTimeSeriesPoint `json:"series"`
	Truncated  map[string]bool                    `json:"truncated,omitempty"`
	DurationMs int64                              `json:"durationMs"`
}

// TimeSeriesRollupDataset runs a vectorized read-only DuckDB timeseries rollup against an Iceberg dataset.
func (c *RunnerClient) TimeSeriesRollupDataset(ctx context.Context, req RunnerTimeSeriesRollupRequest) (*RunnerTimeSeriesRollupResult, error) {
	var out RunnerTimeSeriesRollupResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/datasets/timeseries-rollup", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
