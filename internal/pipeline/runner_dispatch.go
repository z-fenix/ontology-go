package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type callerHeadersCtxKey struct{}

var forwardedCallerHeaders = []string{
	"Authorization",
	"X-Actor",
	"X-Org-Id",
	"X-Actor-Kind",
	"X-On-Behalf-Of",
	"X-Actor-Groups",
	"X-Actor-Roles",
	"X-Actor-Clearance",
	"X-Actor-Markings",
	"X-Onto-Scenario",
	"X-AI-Provider-Mode",
}

// WithCallerHeaders attaches caller authentication & governance headers onto ctx so AIP_LOGIC
// pipeline nodes execute under the caller's exact identity and permissions on agent-service.
func WithCallerHeaders(ctx context.Context, h http.Header) context.Context {
	if h == nil {
		return ctx
	}
	copied := map[string]string{}
	for _, k := range forwardedCallerHeaders {
		if v := strings.TrimSpace(h.Get(k)); v != "" {
			copied[k] = v
		}
	}
	if len(copied) == 0 {
		return ctx
	}
	return context.WithValue(ctx, callerHeadersCtxKey{}, copied)
}

func callerHeadersFrom(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(callerHeadersCtxKey{}).(map[string]string)
	return v
}

func (e *Executor) buildRunnerRequest(
	ctx context.Context,
	ont *spec.CompiledOntology,
	dag *CompiledDAG,
	runID, mode string,
	limit int,
	actor string,
) (RunnerJobRequest, error) {
	if err := CheckPlatformTables(ctx, dag.Def); err != nil {
		return RunnerJobRequest{}, err
	}
	orgID := tenant.OrgFrom(ctx)
	req := RunnerJobRequest{
		RunID:            runID,
		OrgID:            orgID,
		Ontology:         dag.Def.Ontology,
		CatalogNamespace: CatalogNamespaceFor(orgID, dag.Def.Ontology),
		Mode:             mode,
		Limit:            limit,
		TriggeredBy:      actor,
		Definition:       *dag.Def,
		ObjectSources:    map[string]RunnerObjectSourceMeta{},
		Connectors:       map[string]RunnerConnectorSecret{},
		PythonTargets:    map[string]RunnerPythonTarget{},
		CallbackURL:      strings.TrimRight(strings.TrimSpace(e.CallbackBaseURL), "/"),
		CallbackToken:    strings.TrimSpace(e.CallbackToken),
	}

	for _, n := range dag.Order {
		switch n.Kind {
		case NodeSource:
			sk := strings.ToUpper(strings.TrimSpace(n.Config.SourceKind))
			if sk == "" {
				sk = "OBJECT_TYPE"
			}
			switch sk {
			case "OBJECT_TYPE":
				if ont != nil {
					ot := ont.ObjectTypes[n.Config.ObjectType]
					if ot == nil {
						return req, fmt.Errorf("SOURCE node %q references unknown objectType %q", n.ID, n.Config.ObjectType)
					}
					cols := make([]string, 0, len(ot.Properties))
					colNames := make(map[string]string, len(ot.Properties))
					for _, propName := range ot.PropertyOrder {
						if p := ot.Properties[propName]; p != nil && objstore.Stored(p) {
							cols = append(cols, propName)
							colNames[propName] = objstore.ColumnName(p)
						}
					}
					req.ObjectSources[n.Config.ObjectType] = RunnerObjectSourceMeta{
						ObjectType:  ot.APIName,
						TableName:   ot.TableName,
						PKColumn:    ot.PrimaryKey,
						Columns:     cols,
						ColumnNames: colNames,
					}
				}
			case "CONNECTOR":
				name := strings.TrimSpace(n.Config.ConnectorName)
				if _, seen := req.Connectors[name]; !seen {
					if e.Connectors == nil {
						return req, fmt.Errorf("connector resolver is not configured for connector %q", name)
					}
					sec, err := e.Connectors(ctx, ont, name)
					if err != nil {
						return req, fmt.Errorf("resolve connector %q: %w", name, err)
					}
					req.Connectors[name] = sec
				}
			}
		case NodePython, NodeTransform:
			rt := strings.TrimSpace(n.Config.RuntimeName)
			if _, seen := req.PythonTargets[rt]; !seen {
				if e.PythonTargets == nil {
					return req, fmt.Errorf("python runtime resolver is not configured for runtime %q", rt)
				}
				target, err := e.PythonTargets(ctx, dag.Def.Ontology, rt)
				if err != nil {
					return req, fmt.Errorf("resolve python runtime %q: %w", rt, err)
				}
				req.PythonTargets[rt] = target
			}
		case NodeAIPLogic:
			if req.AIPLogicTarget == nil {
				agentURL := strings.TrimRight(strings.TrimSpace(e.AgentBaseURL), "/")
				if agentURL == "" {
					return req, &RunnerAPIError{
						Status:  http.StatusServiceUnavailable,
						Code:    "LLM_PROVIDER_NOT_CONFIGURED",
						Message: "agent-service URL (ONTO_AGENT_URL) is not configured for AIP_LOGIC pipeline nodes",
					}
				}
				hdrs := map[string]string{}
				for k, v := range callerHeadersFrom(ctx) {
					hdrs[k] = v
				}
				authHdr := hdrs["Authorization"]
				if authHdr == "" && strings.TrimSpace(e.AgentServiceToken) != "" {
					authHdr = "Bearer " + strings.TrimSpace(e.AgentServiceToken)
				}
				if hdrs["X-Actor"] == "" && actor != "" {
					hdrs["X-Actor"] = actor
				}
				if hdrs["X-Org-Id"] == "" && orgID != "" {
					hdrs["X-Org-Id"] = orgID
				}
				req.AIPLogicTarget = &RunnerAIPLogicTarget{
					BaseURL:    agentURL,
					AuthHeader: authHdr,
					Actor:      actor,
					OrgID:      orgID,
					Headers:    hdrs,
				}
			}
		}
	}
	return req, nil
}

func (e *Executor) previewViaRunner(ctx context.Context, ont *spec.CompiledOntology, dag *CompiledDAG, limit int) (*PreviewResult, error) {
	req, err := e.buildRunnerRequest(ctx, ont, dag, "prev_"+uuid.NewString()[:12], "PREVIEW", limit, "preview")
	if err != nil {
		return nil, err
	}
	res, err := e.Runner.Preview(ctx, req)
	if err != nil {
		return nil, err
	}
	// Run REF_INTEGRITY rules in OMS if any EXPECTATIONS node declares them, since pipeline-runner has no direct objstore access.
	if hasRefIntegrityRule(dag) && e.Objects != nil && len(res.PreviewRows) > 0 {
		out, _ := newOutput(ont, dag)
		qo, qerr := newExpectations(dag, "preview", e.refChecker(e.Objects, ont), out).outcome(ctx, res.PreviewRows)
		if qerr == nil {
			res.PreviewRows = qo.ValidRows
			res.QuarantineRows = append(res.QuarantineRows, qo.QuarantineRows...)
			res.QualityReport = qo.Report
		}
	}
	return res, nil
}

func hasRefIntegrityRule(dag *CompiledDAG) bool {
	for _, n := range dag.ExpectationNodes {
		for _, r := range n.Config.Rules {
			if r.Kind == RuleRefIntegrity {
				return true
			}
		}
	}
	return false
}

// StartRunAsync validates and dispatches a pipeline run asynchronously to pipeline-runner.
// Returns immediately with the queued PipelineRun (HTTP 202 semantics).
func (e *Executor) StartRunAsync(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition, actor string) (*PipelineRun, error) {
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return nil, err
	}
	if e.Runner == nil {
		return nil, ErrRunnerUnavailable
	}
	return e.startRunViaRunner(ctx, ont, dag, actor)
}

func (e *Executor) startRunViaRunner(ctx context.Context, ont *spec.CompiledOntology, dag *CompiledDAG, actor string) (*PipelineRun, error) {
	now := time.Now().UTC()
	run := &PipelineRun{
		ID:               "prun_" + uuid.NewString()[:16],
		OrgID:            tenant.OrgFrom(ctx),
		PipelineID:       dag.Def.ID,
		Ontology:         dag.Def.Ontology,
		PipelineName:     dag.Def.APIName,
		Mode:             "RUN",
		Status:           "QUEUED",
		TargetObjectType: targetObjectType(dag),
		WatermarkBefore:  dag.Def.WatermarkValue,
		WatermarkAfter:   dag.Def.WatermarkValue,
		TriggeredBy:      actor,
		StartedAt:        now,
		HeartbeatAt:      &now,
		NodeMetrics:      []NodeMetric{},
		IcebergCommits:   []IcebergCommitRef{},
		SourceCursors:    map[string]int64{},
	}

	// Ensure Iceberg datasets targeted by OUTPUT(ICEBERG_DATASET) nodes are registered in pipeline.dataset.
	if e.Datasets != nil {
		for _, outNode := range dag.OutputNodes {
			if strings.ToUpper(strings.TrimSpace(outNode.Config.TargetKind)) == TargetIcebergDataset ||
				(outNode.Config.DatasetName != "" && outNode.Config.TargetObjectType == "") {
				policy := strings.ToUpper(strings.TrimSpace(outNode.Config.SchemaEvolution))
				if policy == "" {
					policy = SchemaEvolutionStrict
				}
				branch := strings.TrimSpace(outNode.Config.DatasetBranch)
				if branch == "" {
					branch = "main"
				}
				_, _ = e.Datasets.UpsertDataset(ctx, DatasetRecord{
					Ontology:              dag.Def.Ontology,
					Name:                  outNode.Config.DatasetName,
					DisplayName:           outNode.Config.DatasetName,
					DefaultBranch:         branch,
					Markings:              outNode.Config.DatasetMarkings,
					SchemaEvolutionPolicy: policy,
					CreatedBy:             actor,
				})
			}
		}
	}

	if e.Store != nil {
		if err := e.Store.InsertRun(ctx, *run); err != nil {
			return nil, fmt.Errorf("record queued pipeline run: %w", err)
		}
	}

	req, err := e.buildRunnerRequest(ctx, ont, dag, run.ID, "RUN", 0, actor)
	if err != nil {
		fin := time.Now().UTC()
		run.Status = "FAILED"
		run.ErrorMessage = err.Error()
		run.FinishedAt = &fin
		run.DurationMs = int(fin.Sub(run.StartedAt).Milliseconds())
		if e.Store != nil {
			_ = e.Store.UpdateRun(context.WithoutCancel(ctx), *run)
		}
		metrics.CountPipelineRun(run.Status, 0)
		return run, err
	}

	submitted, err := e.Runner.SubmitJob(ctx, req)
	if err != nil {
		fin := time.Now().UTC()
		run.Status = "FAILED"
		run.ErrorMessage = err.Error()
		run.FinishedAt = &fin
		run.DurationMs = int(fin.Sub(run.StartedAt).Milliseconds())
		if e.Store != nil {
			_ = e.Store.UpdateRun(context.WithoutCancel(ctx), *run)
		}
		metrics.CountPipelineRun(run.Status, 0)
		return run, err
	}
	if submitted != nil && submitted.Status != "" {
		run.Status = submitted.Status
		run.RunnerID = submitted.RunnerID
	}
	return run, nil
}

// CancelRun marks the run for cancellation and forwards an interrupt signal to pipeline-runner.
func (e *Executor) CancelRun(ctx context.Context, ontology, runID string) (*PipelineRun, error) {
	if e.Store == nil {
		return nil, fmt.Errorf("pipeline store is not configured")
	}
	run, err := e.Store.MarkRunCancelRequested(ctx, ontology, runID)
	if err != nil {
		return nil, err
	}
	if e.Runner != nil {
		if cerr := e.Runner.CancelJob(ctx, runID); cerr != nil {
			slog.WarnContext(ctx, "pipeline: runner cancel signal returned error", "runId", runID, "err", cerr)
		}
	}
	return run, nil
}

// MaterializeBatch handles the internal callback from pipeline-runner for OBJECT_TYPE OUTPUT nodes.
// It reuses existing Expectations (including REF_INTEGRITY), quarantine dead-letter persistence,
// tombstone protection, attribute-level merge, and edits.outbox event delivery. The watermark stays: pipeline-runner
// saves it with the end of the run, when all outputs are written.
func (e *Executor) MaterializeBatch(ctx context.Context, ont *spec.CompiledOntology, req RunnerMaterializeRequest) (*RunnerMaterializeResult, error) {
	if e.Store == nil {
		return nil, fmt.Errorf("pipeline store is not configured")
	}
	def, err := e.Store.GetDefinition(ctx, req.Ontology, req.PipelineID)
	if err != nil {
		return nil, fmt.Errorf("load pipeline definition %q: %w", req.PipelineID, err)
	}
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return nil, err
	}
	out, err := newOutputForTarget(ont, dag, req.OutputNodeID, req.TargetObjectType)
	if err != nil {
		return nil, err
	}
	objects, err := writtenByRunner(def, req)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	res := &RunnerMaterializeResult{
		Status:    "SUCCEEDED",
		InputRows: len(req.Rows),
	}

	if e.Pool == nil {
		qo, qerr := newExpectationsForOutput(dag, req.OutputNodeID, req.RunID, e.RefChecker, out).outcome(ctx, req.Rows)
		if qerr != nil {
			return nil, qerr
		}
		res.QualityReport = qo.Report
		res.OutputRows = len(qo.ValidRows)
		res.WarningRows = qo.Report.WarningRows
		res.QuarantinedRows = len(qo.QuarantineRows)
		if qo.Report.Blocked {
			res.Status = "BLOCKED_BY_QUALITY"
			res.OutputRows = 0
		}
		if len(qo.QuarantineRows) > 0 {
			_ = e.Store.InsertQuarantineRows(ctx, qo.QuarantineRows)
		}
		return res, nil
	}

	err = tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rules := newExpectationsForOutput(dag, req.OutputNodeID, req.RunID, e.refChecker(objstore.New(tx), ont), out)
		validIdx, quarantined, qerr := rules.evaluate(ctx, req.Rows)
		if qerr != nil {
			return qerr
		}
		if err := insertQuarantineRows(ctx, tx, quarantined); err != nil {
			return fmt.Errorf("persist quarantine rows: %w", err)
		}
		res.QualityReport = rules.finalReport()
		res.WarningRows = res.QualityReport.WarningRows
		res.QuarantinedRows = len(quarantined)
		if res.QualityReport.Blocked {
			res.Status = "BLOCKED_BY_QUALITY"
			return nil
		}
		accepted := make([]map[string]any, 0, len(validIdx))
		var values []string
		for _, idx := range validIdx {
			accepted = append(accepted, req.Rows[idx])
			if objects != nil {
				values = append(values, req.RowWatermarks[idx])
			}
		}
		res.OutputRows = len(accepted)
		if objects != nil && out != nil {
			if !req.LookbackKnown {
				if err := objects.forget(ctx, tx); err != nil {
					return err
				}
			}
			if accepted, err = objects.newest(ctx, tx, out, rowBatch{rows: accepted, values: values}); err != nil {
				return err
			}
			if err := objects.prune(ctx, tx); err != nil {
				return err
			}
		}
		if out != nil && len(accepted) > 0 {
			ins, upd, smQuarantined, merr := e.materializeRowsWithQuarantine(ctx, tx, ont, dag, req.RunID, out, accepted, req.TriggeredBy, now)
			if merr != nil {
				return merr
			}
			if len(smQuarantined) > 0 {
				if qerr := insertQuarantineRows(ctx, tx, smQuarantined); qerr != nil {
					return fmt.Errorf("persist state machine quarantine rows: %w", qerr)
				}
				res.QuarantinedRows += len(smQuarantined)
				res.OutputRows -= len(smQuarantined)
				if res.OutputRows < 0 {
					res.OutputRows = 0
				}
			}
			res.InsertedRows = ins
			res.UpdatedRows = upd
		}
		if err := objstore.ReleaseHeldEvents(ctx, tx); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if e.Datasets != nil && len(req.IcebergCommits) > 0 {
		for _, c := range req.IcebergCommits {
			_ = e.Datasets.UpdateDatasetSnapshot(ctx, req.Ontology, c.Dataset, int64(c.SnapshotID), req.RunID)
			NoteBranchSnapshot(ctx, e.Datasets, req.Ontology, c.Dataset, c.Branch, int64(c.SnapshotID))
			if e.OnDatasetSnapshot != nil && int64(c.SnapshotID) > 0 {
				e.OnDatasetSnapshot(ctx, req.Ontology, c.Dataset, int64(c.SnapshotID))
			}
		}
	}
	metrics.CountPipelineRun(res.Status, res.QuarantinedRows)
	return res, nil
}

// writtenByRunner returns the record of the objects that pipeline-runner writes, or nil without a look-back.
func writtenByRunner(def *PipelineDefinition, req RunnerMaterializeRequest) (*written, error) {
	back, err := parseLookback(def.WatermarkLookback)
	if err != nil {
		return nil, err
	}
	if !back.on() || len(req.RowWatermarks) == 0 || req.WatermarkAfter == "" {
		return nil, nil
	}
	if len(req.RowWatermarks) != len(req.Rows) {
		return nil, fmt.Errorf("%d watermark values for %d rows", len(req.RowWatermarks), len(req.Rows))
	}
	switch req.WatermarkType { // it becomes a part of queries
	case "date", "timestamp", "timestamptz", "numeric":
	default:
		return nil, fmt.Errorf("unknown watermark type %q", req.WatermarkType)
	}
	return &written{pipelineID: def.ID, lookback: back, last: req.WatermarkAfter, typ: req.WatermarkType}, nil
}

func newOutputForTarget(ont *spec.CompiledOntology, dag *CompiledDAG, outputNodeID, targetOT string) (*output, error) {
	for _, n := range dag.OutputNodes {
		if (outputNodeID != "" && n.ID == outputNodeID) ||
			(outputNodeID == "" && n.Config.TargetObjectType == targetOT && targetOT != "") {
			if ont == nil {
				return nil, nil
			}
			otName := n.Config.TargetObjectType
			if otName == "" {
				otName = targetOT
			}
			ot := ont.ObjectTypes[otName]
			if ot == nil {
				return nil, fmt.Errorf("target objectType %q not found in ontology %q", otName, ont.APIName)
			}
			pkField := n.Config.PKField
			if pkField == "" {
				pkField = ot.PrimaryKey
			}
			return &output{
				pipelineID: dag.Def.ID,
				ot:         ot,
				pkField:    pkField,
				mapping:    n.Config.ColumnMapping,
				appendOnly: n.Config.WriteMode == WriteModeAppendOnly,
			}, nil
		}
	}
	if targetOT == "" {
		return newOutput(ont, dag)
	}
	if ont == nil || ont.ObjectTypes[targetOT] == nil {
		return nil, fmt.Errorf("target objectType %q not found", targetOT)
	}
	return &output{
		pipelineID: dag.Def.ID,
		ot:         ont.ObjectTypes[targetOT],
		pkField:    ont.ObjectTypes[targetOT].PrimaryKey,
	}, nil
}

// IsRunnerUnavailable reports whether err indicates standalone pipeline-runner is missing or unreachable.
func IsRunnerUnavailable(err error) bool {
	return errors.Is(err, ErrRunnerUnavailable)
}
