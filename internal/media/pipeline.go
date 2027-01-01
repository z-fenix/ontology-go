package media

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// DefaultAutoCommitThreshold is the minimum field citation confidence required for automatic Action commit.
	DefaultAutoCommitThreshold = 0.90
	// MinAutoCommitThreshold bounds automatic commit thresholds away from low-confidence hallucinations.
	MinAutoCommitThreshold = 0.50
	// MaxAutoCommitThreshold caps confidence at 1.00.
	MaxAutoCommitThreshold = 1.00
)

// ExtractionPipeline configures automated Vision-to-Object structured extraction for a Media Set.
type ExtractionPipeline struct {
	ID                  string             `json:"id"`
	OrgID               string             `json:"orgId"`
	Ontology            string             `json:"ontology"`
	MediaSetID          string             `json:"mediaSetId"`
	Name                string             `json:"name"`
	Enabled             bool               `json:"enabled"`
	TriggerOnIngest     bool               `json:"triggerOnIngest"`
	TargetObjectType    string             `json:"targetObjectType,omitempty"`
	TargetActionType    string             `json:"targetActionType"`
	ExtractionMode      string             `json:"extractionMode"` // SINGLE | SUBGRAPH
	SubgraphBlueprint   *SubgraphBlueprint `json:"subgraphBlueprint,omitempty"`
	AttachmentParam     string             `json:"attachmentParam,omitempty"`
	ProviderMode        string             `json:"providerMode"` // live | replay
	ModelName           string             `json:"modelName,omitempty"`
	Instructions        string             `json:"instructions,omitempty"`
	AutoCommitEnabled   bool               `json:"autoCommitEnabled"`
	AutoCommitThreshold float64            `json:"autoCommitThreshold"`
	MinEvalF1           float64            `json:"minEvalF1"`
	EvalSuiteID         string             `json:"evalSuiteId,omitempty"`
	ReviewerGroups      []string           `json:"reviewerGroups"`
	ReviewerUsers       []string           `json:"reviewerUsers"`
	CreatedBy           string             `json:"createdBy,omitempty"`
	UpdatedBy           string             `json:"updatedBy,omitempty"`
	CreatedAt           time.Time          `json:"createdAt"`
	UpdatedAt           time.Time          `json:"updatedAt"`
}

// UpsertExtractionPipelineRequest creates or updates an ExtractionPipeline.
type UpsertExtractionPipelineRequest struct {
	Name                string             `json:"name"`
	Enabled             *bool              `json:"enabled,omitempty"`
	TriggerOnIngest     *bool              `json:"triggerOnIngest,omitempty"`
	TargetObjectType    string             `json:"targetObjectType,omitempty"`
	TargetActionType    string             `json:"targetActionType"`
	ExtractionMode      string             `json:"extractionMode,omitempty"` // SINGLE (default) | SUBGRAPH
	SubgraphBlueprint   *SubgraphBlueprint `json:"subgraphBlueprint,omitempty"`
	AttachmentParam     string             `json:"attachmentParam,omitempty"`
	ProviderMode        string             `json:"providerMode,omitempty"` // live (default) | replay
	ModelName           string             `json:"modelName,omitempty"`
	Instructions        string             `json:"instructions,omitempty"`
	AutoCommitEnabled   *bool              `json:"autoCommitEnabled,omitempty"`
	AutoCommitThreshold *float64           `json:"autoCommitThreshold,omitempty"`
	MinEvalF1           *float64           `json:"minEvalF1,omitempty"`
	EvalSuiteID         *string            `json:"evalSuiteId,omitempty"`
	ReviewerGroups      []string           `json:"reviewerGroups,omitempty"`
	ReviewerUsers       []string           `json:"reviewerUsers,omitempty"`
}

// RunExtractionPipelineRequest manually invokes a pipeline against a specific document.
type RunExtractionPipelineRequest struct {
	DocumentID   string `json:"documentId"`
	ProviderMode string `json:"providerMode,omitempty"` // optional override (live | replay)
}

// PipelineRunResult summarizes one execution of an ExtractionPipeline against a Media Document.
type PipelineRunResult struct {
	PipelineID        string           `json:"pipelineId"`
	PipelineName      string           `json:"pipelineName"`
	DocumentID        string           `json:"documentId"`
	Outcome           string           `json:"outcome"` // AUTO_COMMITTED | PENDING_REVIEW | ERROR
	MinConfidence     float64          `json:"minConfidence"`
	Threshold         float64          `json:"threshold"`
	EvalGateBlocked   bool             `json:"evalGateBlocked,omitempty"`
	LatestEvalF1      *float64         `json:"latestEvalF1,omitempty"`
	MinEvalF1         float64          `json:"minEvalF1,omitempty"`
	BoundAttachmentID string           `json:"boundAttachmentId,omitempty"`
	Draft             *ExtractionDraft `json:"draft,omitempty"`
	ActionResult      map[string]any   `json:"actionResult,omitempty"`
	NotifiedCount     int              `json:"notifiedCount,omitempty"`
	Error             string           `json:"error,omitempty"`
}

// ComputeMinConfidence returns the minimum confidence across all field citations, or 0 when no citations exist.
func ComputeMinConfidence(citations []FieldCitation) float64 {
	if len(citations) == 0 {
		return 0
	}
	minConf := 1.0
	for _, c := range citations {
		v := c.Confidence
		if v < 0 {
			v = 0
		}
		if v > 1 {
			v = 1
		}
		if v < minConf {
			minConf = v
		}
	}
	return minConf
}

func normalizeStringList(items []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out
}

func validatePipelineInput(req UpsertExtractionPipelineRequest, existing *ExtractionPipeline) (ExtractionPipeline, error) {
	var p ExtractionPipeline
	if existing != nil {
		p = *existing
	} else {
		p.Enabled = true
		p.TriggerOnIngest = true
		p.ExtractionMode = ExtractionModeSingle
		p.ProviderMode = VisionModeLive
		p.AutoCommitEnabled = false
		p.AutoCommitThreshold = DefaultAutoCommitThreshold
		p.ReviewerGroups = []string{}
		p.ReviewerUsers = []string{}
	}

	if name := strings.TrimSpace(req.Name); name != "" {
		p.Name = name
	}
	if p.Name == "" {
		return p, apperr.BadRequest("INVALID_PIPELINE", "pipeline name is required")
	}
	if req.Enabled != nil {
		p.Enabled = *req.Enabled
	}
	if req.TriggerOnIngest != nil {
		p.TriggerOnIngest = *req.TriggerOnIngest
	}
	if req.TargetObjectType != "" || existing == nil {
		p.TargetObjectType = strings.TrimSpace(req.TargetObjectType)
	}
	if act := strings.TrimSpace(req.TargetActionType); act != "" {
		p.TargetActionType = act
	}
	if p.TargetActionType == "" {
		return p, apperr.BadRequest("INVALID_PIPELINE", "targetActionType is required")
	}
	if strings.TrimSpace(req.ExtractionMode) != "" {
		em, err := NormalizeExtractionMode(req.ExtractionMode)
		if err != nil {
			return p, err
		}
		p.ExtractionMode = em
	} else if p.ExtractionMode == "" {
		p.ExtractionMode = ExtractionModeSingle
	}
	if req.SubgraphBlueprint != nil {
		p.SubgraphBlueprint = req.SubgraphBlueprint
	}
	if p.ExtractionMode == ExtractionModeSubgraph {
		normBP, err := ValidateSubgraphBlueprint(nil, p.SubgraphBlueprint)
		if err != nil {
			return p, err
		}
		p.SubgraphBlueprint = normBP
	} else {
		p.SubgraphBlueprint = nil
	}
	if req.AttachmentParam != "" || existing == nil {
		p.AttachmentParam = strings.TrimSpace(req.AttachmentParam)
	}
	if pm := strings.ToLower(strings.TrimSpace(req.ProviderMode)); pm != "" {
		if pm != VisionModeLive && pm != VisionModeReplay {
			return p, apperr.BadRequest("INVALID_PROVIDER_MODE", "providerMode must be 'live' or 'replay'")
		}
		p.ProviderMode = pm
	}
	if req.ModelName != "" || existing == nil {
		p.ModelName = strings.TrimSpace(req.ModelName)
	}
	if req.Instructions != "" || existing == nil {
		p.Instructions = strings.TrimSpace(req.Instructions)
	}
	if req.AutoCommitEnabled != nil {
		p.AutoCommitEnabled = *req.AutoCommitEnabled
	}
	if req.AutoCommitThreshold != nil {
		p.AutoCommitThreshold = *req.AutoCommitThreshold
	}
	if p.AutoCommitThreshold < MinAutoCommitThreshold || p.AutoCommitThreshold > MaxAutoCommitThreshold {
		return p, apperr.BadRequest("INVALID_THRESHOLD",
			"autoCommitThreshold %.2f must be between %.2f and %.2f",
			p.AutoCommitThreshold, MinAutoCommitThreshold, MaxAutoCommitThreshold)
	}
	if req.MinEvalF1 != nil {
		p.MinEvalF1 = *req.MinEvalF1
	}
	if p.MinEvalF1 < 0 || p.MinEvalF1 > 1.0 {
		return p, apperr.BadRequest("INVALID_THRESHOLD", "minEvalF1 %.3f must be between 0.0 and 1.0", p.MinEvalF1)
	}
	if req.EvalSuiteID != nil {
		p.EvalSuiteID = strings.TrimSpace(*req.EvalSuiteID)
	}
	if req.ReviewerGroups != nil {
		p.ReviewerGroups = normalizeStringList(req.ReviewerGroups)
	}
	if req.ReviewerUsers != nil {
		p.ReviewerUsers = normalizeStringList(req.ReviewerUsers)
	}
	if p.ReviewerGroups == nil {
		p.ReviewerGroups = []string{}
	}
	if p.ReviewerUsers == nil {
		p.ReviewerUsers = []string{}
	}
	return p, nil
}

func scanExtractionPipeline(row pgx.Row) (ExtractionPipeline, error) {
	var p ExtractionPipeline
	var bpRaw []byte
	err := row.Scan(
		&p.ID, &p.OrgID, &p.Ontology, &p.MediaSetID, &p.Name, &p.Enabled, &p.TriggerOnIngest,
		&p.TargetObjectType, &p.TargetActionType, &p.ExtractionMode, &bpRaw, &p.AttachmentParam, &p.ProviderMode,
		&p.ModelName, &p.Instructions, &p.AutoCommitEnabled, &p.AutoCommitThreshold, &p.MinEvalF1, &p.EvalSuiteID,
		&p.ReviewerGroups, &p.ReviewerUsers, &p.CreatedBy, &p.UpdatedBy, &p.CreatedAt, &p.UpdatedAt,
	)
	if p.ExtractionMode == "" {
		p.ExtractionMode = ExtractionModeSingle
	}
	if len(bpRaw) > 0 && string(bpRaw) != "{}" && string(bpRaw) != "null" {
		var bp SubgraphBlueprint
		if json.Unmarshal(bpRaw, &bp) == nil && len(bp.ChildExtractions) > 0 {
			p.SubgraphBlueprint = &bp
		}
	}
	if p.ReviewerGroups == nil {
		p.ReviewerGroups = []string{}
	}
	if p.ReviewerUsers == nil {
		p.ReviewerUsers = []string{}
	}
	return p, err
}

const extractionPipelineSelectCols = `
id, org_id, ontology, media_set_id, name, enabled, trigger_on_ingest,
target_object_type, target_action_type, extraction_mode, subgraph_blueprint, attachment_param, provider_mode,
model_name, instructions, auto_commit_enabled, auto_commit_threshold, min_eval_f1, eval_suite_id,
reviewer_groups, reviewer_users, created_by, updated_by, created_at, updated_at`

// ListExtractionPipelines returns all configured extraction pipelines for a Media Set in the active tenant.
func (s *Store) ListExtractionPipelines(ctx context.Context, ontology, mediaSetID string) ([]ExtractionPipeline, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []ExtractionPipeline{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+extractionPipelineSelectCols+`
FROM media.extraction_pipeline
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3
ORDER BY created_at ASC`, orgID, ontology, mediaSetID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, serr := scanExtractionPipeline(rows)
			if serr != nil {
				return serr
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// ListEnabledIngestPipelines returns enabled pipelines configured to run automatically on document ingest.
func (s *Store) ListEnabledIngestPipelines(ctx context.Context, ontology, mediaSetID string) ([]ExtractionPipeline, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []ExtractionPipeline{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+extractionPipelineSelectCols+`
FROM media.extraction_pipeline
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3
  AND enabled = TRUE AND trigger_on_ingest = TRUE
ORDER BY created_at ASC`, orgID, ontology, mediaSetID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, serr := scanExtractionPipeline(rows)
			if serr != nil {
				return serr
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// GetExtractionPipeline retrieves one extraction pipeline by ID.
func (s *Store) GetExtractionPipeline(ctx context.Context, ontology, mediaSetID, pipelineID string) (*ExtractionPipeline, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionPipeline
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanExtractionPipeline(tx.QueryRow(ctx, `
SELECT `+extractionPipelineSelectCols+`
FROM media.extraction_pipeline
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4`,
			orgID, ontology, mediaSetID, pipelineID))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EXTRACTION_PIPELINE_NOT_FOUND", "extraction pipeline %q not found", pipelineID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateExtractionPipeline creates a new Document-to-Object ExtractionPipeline on a Media Set.
func (s *Store) CreateExtractionPipeline(ctx context.Context, ontology, mediaSetID, actorID string, req UpsertExtractionPipelineRequest) (*ExtractionPipeline, error) {
	orgID := tenant.OrgFrom(ctx)
	p, err := validatePipelineInput(req, nil)
	if err != nil {
		return nil, err
	}
	p.ID = "epipe_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	p.OrgID = orgID
	p.Ontology = ontology
	p.MediaSetID = mediaSetID
	p.CreatedBy = actorID
	p.UpdatedBy = actorID

	var out ExtractionPipeline
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM media.media_set WHERE org_id = $1 AND ontology = $2 AND id = $3)`,
			orgID, ontology, mediaSetID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", mediaSetID)
		}
		bpJSON := "{}"
		if p.SubgraphBlueprint != nil {
			if b, merr := json.Marshal(p.SubgraphBlueprint); merr == nil {
				bpJSON = string(b)
			}
		}
		var serr error
		out, serr = scanExtractionPipeline(tx.QueryRow(ctx, `
INSERT INTO media.extraction_pipeline
  (id, org_id, ontology, media_set_id, name, enabled, trigger_on_ingest,
   target_object_type, target_action_type, extraction_mode, subgraph_blueprint, attachment_param, provider_mode,
   model_name, instructions, auto_commit_enabled, auto_commit_threshold, min_eval_f1, eval_suite_id,
   reviewer_groups, reviewer_users, created_by, updated_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
RETURNING `+extractionPipelineSelectCols,
			p.ID, p.OrgID, p.Ontology, p.MediaSetID, p.Name, p.Enabled, p.TriggerOnIngest,
			p.TargetObjectType, p.TargetActionType, p.ExtractionMode, bpJSON, p.AttachmentParam, p.ProviderMode,
			p.ModelName, p.Instructions, p.AutoCommitEnabled, p.AutoCommitThreshold, p.MinEvalF1, p.EvalSuiteID,
			p.ReviewerGroups, p.ReviewerUsers, p.CreatedBy, p.UpdatedBy,
		))
		return serr
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, apperr.New(http.StatusConflict, "EXTRACTION_PIPELINE_EXISTS",
				"extraction pipeline %q already exists in media set %q", p.Name, mediaSetID)
		}
		return nil, err
	}
	return &out, nil
}

// UpdateExtractionPipeline updates an existing ExtractionPipeline.
func (s *Store) UpdateExtractionPipeline(ctx context.Context, ontology, mediaSetID, pipelineID, actorID string, req UpsertExtractionPipelineRequest) (*ExtractionPipeline, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionPipeline
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, serr := scanExtractionPipeline(tx.QueryRow(ctx, `
SELECT `+extractionPipelineSelectCols+`
FROM media.extraction_pipeline
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4
FOR UPDATE`, orgID, ontology, mediaSetID, pipelineID))
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "EXTRACTION_PIPELINE_NOT_FOUND", "extraction pipeline %q not found", pipelineID)
		}
		if serr != nil {
			return serr
		}
		next, verr := validatePipelineInput(req, &cur)
		if verr != nil {
			return verr
		}
		bpJSON := "{}"
		if next.SubgraphBlueprint != nil {
			if b, merr := json.Marshal(next.SubgraphBlueprint); merr == nil {
				bpJSON = string(b)
			}
		}
		out, serr = scanExtractionPipeline(tx.QueryRow(ctx, `
UPDATE media.extraction_pipeline
SET name = $5,
    enabled = $6,
    trigger_on_ingest = $7,
    target_object_type = $8,
    target_action_type = $9,
    extraction_mode = $10,
    subgraph_blueprint = $11::jsonb,
    attachment_param = $12,
    provider_mode = $13,
    model_name = $14,
    instructions = $15,
    auto_commit_enabled = $16,
    auto_commit_threshold = $17,
    min_eval_f1 = $18,
    eval_suite_id = $19,
    reviewer_groups = $20,
    reviewer_users = $21,
    updated_by = $22,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4
RETURNING `+extractionPipelineSelectCols,
			orgID, ontology, mediaSetID, pipelineID,
			next.Name, next.Enabled, next.TriggerOnIngest, next.TargetObjectType, next.TargetActionType,
			next.ExtractionMode, bpJSON, next.AttachmentParam, next.ProviderMode, next.ModelName, next.Instructions,
			next.AutoCommitEnabled, next.AutoCommitThreshold, next.MinEvalF1, next.EvalSuiteID,
			next.ReviewerGroups, next.ReviewerUsers, actorID,
		))
		return serr
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, apperr.New(http.StatusConflict, "EXTRACTION_PIPELINE_EXISTS",
				"extraction pipeline %q already exists in media set %q", req.Name, mediaSetID)
		}
		return nil, err
	}
	return &out, nil
}

// DeleteExtractionPipeline deletes an ExtractionPipeline by ID.
func (s *Store) DeleteExtractionPipeline(ctx context.Context, ontology, mediaSetID, pipelineID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM media.extraction_pipeline
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4`,
			orgID, ontology, mediaSetID, pipelineID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "EXTRACTION_PIPELINE_NOT_FOUND", "extraction pipeline %q not found", pipelineID)
		}
		return nil
	})
}
