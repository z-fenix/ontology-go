package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const (
	MemoryStatusProposed = "PROPOSED"
	MemoryStatusVerified = "VERIFIED"
	MemoryStatusRejected = "REJECTED"
)

// MemoryAccessScope configures context-bound CBAC marking, TTL expiry, and verification-status
// filtering for DomainMemory reads and semantic recall without changing DomainGovernanceStore signatures.
type MemoryAccessScope struct {
	Enforce         bool
	CallerMarkings  []string
	ExcludeExpired  bool
	ExcludeRejected bool
	AllowedStatuses []string
}

type memoryAccessKey struct{}

// WithMemoryAccess binds a MemoryAccessScope onto ctx for DomainMemory listing and search.
func WithMemoryAccess(ctx context.Context, scope MemoryAccessScope) context.Context {
	scope.Enforce = true
	scope.CallerMarkings = authz.NormalizeMarkings(scope.CallerMarkings)
	if scope.CallerMarkings == nil {
		scope.CallerMarkings = []string{}
	}
	return context.WithValue(ctx, memoryAccessKey{}, scope)
}

// MemoryAccessFrom retrieves the bound MemoryAccessScope from ctx, if any.
func MemoryAccessFrom(ctx context.Context) (MemoryAccessScope, bool) {
	sc, ok := ctx.Value(memoryAccessKey{}).(MemoryAccessScope)
	return sc, ok && sc.Enforce
}

func normalizeMemoryStatus(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case MemoryStatusProposed:
		return MemoryStatusProposed
	case MemoryStatusRejected:
		return MemoryStatusRejected
	default:
		return MemoryStatusVerified
	}
}

func memoryMatchesScope(m DomainMemory, sc MemoryAccessScope, now time.Time) bool {
	if !sc.Enforce {
		return true
	}
	if !authz.SatisfiesMarkings(sc.CallerMarkings, m.Markings) {
		return false
	}
	if sc.ExcludeExpired && m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
		return false
	}
	st := normalizeMemoryStatus(m.VerificationStatus)
	if len(sc.AllowedStatuses) > 0 {
		matched := false
		for _, want := range sc.AllowedStatuses {
			if st == strings.ToUpper(strings.TrimSpace(want)) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	} else if sc.ExcludeRejected && st == MemoryStatusRejected {
		return false
	}
	return true
}

// DomainMemory is a cross-session long-term tenant/ontology/object knowledge record indexed with pgvector.
type DomainMemory struct {
	ID                 string     `json:"id"`
	OrgID              string     `json:"orgId"`
	Ontology           string     `json:"ontology"`
	Scope              string     `json:"scope"` // ONTOLOGY | OBJECT | ORG
	ObjectType         string     `json:"objectType,omitempty"`
	ObjectPK           string     `json:"objectPk,omitempty"`
	Title              string     `json:"title"`
	Content            string     `json:"content"`
	Tags               []string   `json:"tags,omitempty"`
	Markings           []string   `json:"markings,omitempty"`
	VerificationStatus string     `json:"verificationStatus"` // PROPOSED | VERIFIED | REJECTED
	VerifiedBy         string     `json:"verifiedBy,omitempty"`
	VerifiedAt         *time.Time `json:"verifiedAt,omitempty"`
	ExpiresAt          *time.Time `json:"expiresAt,omitempty"`
	Confidence         float64    `json:"confidence"`
	SourceSessionID    string     `json:"sourceSessionId,omitempty"`
	EmbeddingMode      string     `json:"embeddingMode"`
	CreatedBy          string     `json:"createdBy,omitempty"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
	Score              float64    `json:"score,omitempty"`
}

// PromptVersion tracks one immutable version of an AIP Logic function's system prompt & template.
type PromptVersion struct {
	ID             string         `json:"id"`
	OrgID          string         `json:"orgId"`
	Ontology       string         `json:"ontology"`
	FunctionName   string         `json:"functionName"`
	VersionTag     string         `json:"versionTag"`
	Description    string         `json:"description,omitempty"`
	SystemPrompt   string         `json:"systemPrompt,omitempty"`
	PromptTemplate string         `json:"promptTemplate"`
	Model          string         `json:"model,omitempty"`
	Temperature    *float64       `json:"temperature,omitempty"` // nil: that of the function
	IsActive       bool           `json:"isActive"`
	EvalSummary    map[string]any `json:"evalSummary,omitempty"`
	CreatedBy      string         `json:"createdBy,omitempty"`
	CreatedAt      time.Time      `json:"createdAt"`
}

// PromptABCaseDiff compares version A and version B on one EvalCase.
type PromptABCaseDiff struct {
	CaseID          string  `json:"caseId"`
	Description     string  `json:"description,omitempty"`
	PassedA         bool    `json:"passedA"`
	PassedB         bool    `json:"passedB"`
	ScoreA          float64 `json:"scoreA"`
	ScoreB          float64 `json:"scoreB"`
	ScoreDelta      float64 `json:"scoreDelta"`
	TokensA         int64   `json:"tokensA"`
	TokensB         int64   `json:"tokensB"`
	LatencyMsA      int     `json:"latencyMsA"`
	LatencyMsB      int     `json:"latencyMsB"`
	RegressionState string  `json:"regressionState"` // IMPROVED | REGRESSED | TIED
}

// PromptABCompareResult compares two PromptVersion candidates head-to-head on an EvalSuite.
type PromptABCompareResult struct {
	SuiteName      string             `json:"suiteName"`
	Ontology       string             `json:"ontology"`
	FunctionName   string             `json:"functionName"`
	ProviderMode   string             `json:"providerMode"`
	VersionA       PromptVersion      `json:"versionA"`
	VersionB       PromptVersion      `json:"versionB"`
	RunA           *EvalRun           `json:"runA"`
	RunB           *EvalRun           `json:"runB"`
	PassRateDelta  float64            `json:"passRateDelta"`
	AvgScoreDelta  float64            `json:"avgScoreDelta"`
	TokenDelta     int64              `json:"tokenDelta"`
	CostCnyDelta   float64            `json:"costCnyDelta"`
	LatencyMsDelta int                `json:"latencyMsDelta"`
	Winner         string             `json:"winner"` // A | B | TIE
	CaseDiffs      []PromptABCaseDiff `json:"caseDiffs"`
}

// AutonomousRun records one governed background agent execution triggered by AutomationType effect.agentTask.
type AutonomousRun struct {
	ID             string           `json:"id"`
	OrgID          string           `json:"orgId"`
	Ontology       string           `json:"ontology"`
	AutomationName string           `json:"automationName"`
	TriggerKind    string           `json:"triggerKind"`
	ObjectType     string           `json:"objectType,omitempty"`
	ObjectPK       string           `json:"objectPk,omitempty"`
	GuardrailMode  string           `json:"guardrailMode"` // READ_ONLY | APPROVAL_REQUIRED
	Prompt         string           `json:"prompt"`
	Status         string           `json:"status"` // RUNNING | SUCCEEDED | PENDING_APPROVAL | FAILED
	SessionID      string           `json:"sessionId,omitempty"`
	Answer         string           `json:"answer,omitempty"`
	ToolTrace      []map[string]any `json:"toolTrace,omitempty"`
	ApprovalIDs    []string         `json:"approvalIds,omitempty"`
	InputTokens    int64            `json:"inputTokens"`
	OutputTokens   int64            `json:"outputTokens"`
	CostCNY        float64          `json:"costCny"`
	DurationMS     int              `json:"durationMs"`
	ErrorMessage   string           `json:"errorMessage,omitempty"`
	TriggeredBy    string           `json:"triggeredBy"`
	CreatedAt      time.Time        `json:"createdAt"`
	FinishedAt     *time.Time       `json:"finishedAt,omitempty"`
}

// QueryVector is the embedding of a search query. Values is empty when there is none.
type QueryVector struct {
	Values []float32
	Mode   string // the embedding mode that made it
}

// DomainGovernanceStore persists cross-session Domain Memory, Prompt Versions, and Autonomous Runs.
type DomainGovernanceStore interface {
	UpsertDomainMemory(ctx context.Context, m DomainMemory, vec []float32) (*DomainMemory, error)
	ListDomainMemories(ctx context.Context, ontology, objectType, objectPK string, limit int) ([]DomainMemory, error)
	// SearchDomainMemories finds memories that contain query or are close to its vector. Vectors are compared
	// only with those of the same embedding mode.
	SearchDomainMemories(ctx context.Context, ontology, query string, qVec QueryVector, objectType, objectPK string, topK int) ([]DomainMemory, error)
	// GetDomainMemory returns ErrNotFound when the organization has no such memory.
	GetDomainMemory(ctx context.Context, id string) (*DomainMemory, error)
	VerifyDomainMemory(ctx context.Context, id, status, verifiedBy string) (*DomainMemory, error)
	DeleteDomainMemory(ctx context.Context, id string) error

	UpsertPromptVersion(ctx context.Context, pv PromptVersion) (*PromptVersion, error)
	ListPromptVersions(ctx context.Context, ontology, functionName string) ([]PromptVersion, error)
	GetPromptVersion(ctx context.Context, id string) (*PromptVersion, error)
	ActivatePromptVersion(ctx context.Context, id string) (*PromptVersion, error)
	UpdatePromptEvalSummary(ctx context.Context, id string, summary map[string]any) error
	DeletePromptVersion(ctx context.Context, id string) error

	SaveAutonomousRun(ctx context.Context, run AutonomousRun) (*AutonomousRun, error)
	// ListAutonomousRuns lists the latest runs, only those triggered by someone in triggeredBy unless it is nil.
	ListAutonomousRuns(ctx context.Context, ontology, automationName string, triggeredBy []string, limit int) ([]AutonomousRun, error)
}

// ---------- PostgreSQL Implementation (PG 19 Strict RLS + pgvector HNSW) ----------

type PGDomainGovernanceStore struct {
	Pool *pgxpool.Pool
}

func NewPGDomainGovernanceStore(pool *pgxpool.Pool) *PGDomainGovernanceStore {
	return &PGDomainGovernanceStore{Pool: pool}
}

func (s *PGDomainGovernanceStore) UpsertDomainMemory(ctx context.Context, m DomainMemory, vec []float32) (*DomainMemory, error) {
	if m.ID == "" {
		m.ID = "dmem_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	m.OrgID = tenant.OrgFrom(ctx)
	if m.Scope == "" {
		if m.ObjectType != "" && m.ObjectPK != "" {
			m.Scope = "OBJECT"
		} else {
			m.Scope = "ONTOLOGY"
		}
	}
	if m.Confidence <= 0 || m.Confidence > 1 {
		m.Confidence = 0.9
	}
	if m.EmbeddingMode != media.EmbeddingModeLive {
		m.EmbeddingMode = media.EmbeddingModeDeterministic
	}
	tags := m.Tags
	if tags == nil {
		tags = []string{}
	}
	marks := authz.NormalizeMarkings(m.Markings)
	if marks == nil {
		marks = []string{}
	}
	vStatus := normalizeMemoryStatus(m.VerificationStatus)
	var vecArg any
	if len(vec) > 0 {
		vecArg = pgvector.NewVector(fitDim1024(vec))
	}
	var out DomainMemory
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO agent.domain_memory
  (id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
   verification_status, verified_by, verified_at, expires_at, confidence,
   source_session_id, embedding, embedding_mode, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, now(), now())
ON CONFLICT (id) DO UPDATE SET
  title = EXCLUDED.title,
  content = EXCLUDED.content,
  tags = EXCLUDED.tags,
  markings = EXCLUDED.markings,
  verification_status = EXCLUDED.verification_status,
  verified_by = EXCLUDED.verified_by,
  verified_at = EXCLUDED.verified_at,
  expires_at = EXCLUDED.expires_at,
  confidence = EXCLUDED.confidence,
  embedding = EXCLUDED.embedding,
  embedding_mode = EXCLUDED.embedding_mode,
  updated_at = now()
WHERE agent.domain_memory.org_id = EXCLUDED.org_id
RETURNING id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
          verification_status, verified_by, verified_at, expires_at, confidence,
          source_session_id, embedding_mode, created_by, created_at, updated_at`,
			m.ID, m.OrgID, m.Ontology, m.Scope, m.ObjectType, m.ObjectPK,
			strings.TrimSpace(m.Title), strings.TrimSpace(m.Content), tags, marks,
			vStatus, m.VerifiedBy, m.VerifiedAt, m.ExpiresAt, m.Confidence,
			m.SourceSessionID, vecArg, m.EmbeddingMode, m.CreatedBy,
		).Scan(&out.ID, &out.OrgID, &out.Ontology, &out.Scope, &out.ObjectType, &out.ObjectPK,
			&out.Title, &out.Content, &out.Tags, &out.Markings,
			&out.VerificationStatus, &out.VerifiedBy, &out.VerifiedAt, &out.ExpiresAt,
			&out.Confidence, &out.SourceSessionID,
			&out.EmbeddingMode, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGDomainGovernanceStore) ListDomainMemories(ctx context.Context, ontology, objectType, objectPK string, limit int) ([]DomainMemory, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	sc, enforce := MemoryAccessFrom(ctx)
	callerMarks := sc.CallerMarkings
	if callerMarks == nil {
		callerMarks = []string{}
	}
	allowedStatuses := sc.AllowedStatuses
	if allowedStatuses == nil {
		allowedStatuses = []string{}
	}
	out := []DomainMemory{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
       verification_status, verified_by, verified_at, expires_at, confidence,
       source_session_id, embedding_mode, created_by, created_at, updated_at
FROM agent.domain_memory
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR object_type = $3)
  AND ($4 = '' OR object_pk = $4)
  AND (NOT $6 OR `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$7::text[]")+`)
  AND (NOT $8 OR expires_at IS NULL OR expires_at > now())
  AND (NOT $6 OR (
    CASE
      WHEN cardinality($9::text[]) > 0 THEN verification_status = ANY($9::text[])
      WHEN $10 THEN verification_status <> 'REJECTED'
      ELSE true
    END
  ))
ORDER BY updated_at DESC
LIMIT $5`, orgID, ontology, objectType, objectPK, limit, enforce, callerMarks, enforce && sc.ExcludeExpired, allowedStatuses, sc.ExcludeRejected)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m DomainMemory
			if err := rows.Scan(&m.ID, &m.OrgID, &m.Ontology, &m.Scope, &m.ObjectType, &m.ObjectPK,
				&m.Title, &m.Content, &m.Tags, &m.Markings,
				&m.VerificationStatus, &m.VerifiedBy, &m.VerifiedAt, &m.ExpiresAt,
				&m.Confidence, &m.SourceSessionID,
				&m.EmbeddingMode, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGDomainGovernanceStore) SearchDomainMemories(ctx context.Context, ontology, query string, qVec QueryVector, objectType, objectPK string, topK int) ([]DomainMemory, error) {
	if topK <= 0 || topK > 30 {
		topK = 8
	}
	orgID := tenant.OrgFrom(ctx)
	sc, enforce := MemoryAccessFrom(ctx)
	callerMarks := sc.CallerMarkings
	if callerMarks == nil {
		callerMarks = []string{}
	}
	allowedStatuses := sc.AllowedStatuses
	if allowedStatuses == nil {
		allowedStatuses = []string{}
	}
	likePat := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(query)) + "%"
	out := []DomainMemory{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if len(qVec.Values) > 0 {
			qv := pgvector.NewVector(fitDim1024(qVec.Values))
			rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
       verification_status, verified_by, verified_at, expires_at, confidence,
       source_session_id, embedding_mode, created_by, created_at, updated_at,
       (CASE WHEN embedding IS NOT NULL AND embedding_mode = $8 THEN GREATEST(0.0, 1.0 - (embedding <=> $1)) * 0.7 ELSE 0.0 END
        + CASE WHEN (title ILIKE $6 ESCAPE '\' OR content ILIKE $6 ESCAPE '\') THEN 0.3 ELSE 0.0 END) AS score
FROM agent.domain_memory
WHERE org_id = $2
  AND ($3 = '' OR ontology = $3)
  AND ($4 = '' OR object_type = $4)
  AND ($5 = '' OR object_pk = $5)
  AND ((embedding IS NOT NULL AND embedding_mode = $8) OR title ILIKE $6 ESCAPE '\' OR content ILIKE $6 ESCAPE '\')
  AND (NOT $9 OR `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$10::text[]")+`)
  AND (NOT $11 OR expires_at IS NULL OR expires_at > now())
  AND (NOT $9 OR (
    CASE
      WHEN cardinality($12::text[]) > 0 THEN verification_status = ANY($12::text[])
      WHEN $13 THEN verification_status <> 'REJECTED'
      ELSE true
    END
  ))
ORDER BY score DESC, updated_at DESC
LIMIT $7`, qv, orgID, ontology, objectType, objectPK, likePat, topK, qVec.Mode, enforce, callerMarks, enforce && sc.ExcludeExpired, allowedStatuses, sc.ExcludeRejected)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var m DomainMemory
				if err := rows.Scan(&m.ID, &m.OrgID, &m.Ontology, &m.Scope, &m.ObjectType, &m.ObjectPK,
					&m.Title, &m.Content, &m.Tags, &m.Markings,
					&m.VerificationStatus, &m.VerifiedBy, &m.VerifiedAt, &m.ExpiresAt,
					&m.Confidence, &m.SourceSessionID,
					&m.EmbeddingMode, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt, &m.Score); err != nil {
					return err
				}
				out = append(out, m)
			}
			return rows.Err()
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
       verification_status, verified_by, verified_at, expires_at, confidence,
       source_session_id, embedding_mode, created_by, created_at, updated_at,
       (ts_rank_cd(tsv, plainto_tsquery('simple', $1))
        + CASE WHEN (title ILIKE $6 ESCAPE '\' OR content ILIKE $6 ESCAPE '\') THEN 0.5 ELSE 0.0 END) AS score
FROM agent.domain_memory
WHERE org_id = $2
  AND ($3 = '' OR ontology = $3)
  AND ($4 = '' OR object_type = $4)
  AND ($5 = '' OR object_pk = $5)
  AND (tsv @@ plainto_tsquery('simple', $1) OR title ILIKE $6 ESCAPE '\' OR content ILIKE $6 ESCAPE '\')
  AND (NOT $8 OR `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$9::text[]")+`)
  AND (NOT $10 OR expires_at IS NULL OR expires_at > now())
  AND (NOT $8 OR (
    CASE
      WHEN cardinality($11::text[]) > 0 THEN verification_status = ANY($11::text[])
      WHEN $12 THEN verification_status <> 'REJECTED'
      ELSE true
    END
  ))
ORDER BY score DESC, updated_at DESC
LIMIT $7`, query, orgID, ontology, objectType, objectPK, likePat, topK, enforce, callerMarks, enforce && sc.ExcludeExpired, allowedStatuses, sc.ExcludeRejected)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m DomainMemory
			if err := rows.Scan(&m.ID, &m.OrgID, &m.Ontology, &m.Scope, &m.ObjectType, &m.ObjectPK,
				&m.Title, &m.Content, &m.Tags, &m.Markings,
				&m.VerificationStatus, &m.VerifiedBy, &m.VerifiedAt, &m.ExpiresAt,
				&m.Confidence, &m.SourceSessionID,
				&m.EmbeddingMode, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt, &m.Score); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGDomainGovernanceStore) GetDomainMemory(ctx context.Context, id string) (*DomainMemory, error) {
	var m DomainMemory
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
       verification_status, verified_by, verified_at, expires_at, confidence,
       source_session_id, embedding_mode, created_by, created_at, updated_at
FROM agent.domain_memory WHERE org_id = $1 AND id = $2`, tenant.OrgFrom(ctx), id).Scan(
			&m.ID, &m.OrgID, &m.Ontology, &m.Scope, &m.ObjectType, &m.ObjectPK, &m.Title, &m.Content, &m.Tags, &m.Markings,
			&m.VerificationStatus, &m.VerifiedBy, &m.VerifiedAt, &m.ExpiresAt, &m.Confidence,
			&m.SourceSessionID, &m.EmbeddingMode, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PGDomainGovernanceStore) VerifyDomainMemory(ctx context.Context, id, status, verifiedBy string) (*DomainMemory, error) {
	vStatus := normalizeMemoryStatus(status)
	var m DomainMemory
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE agent.domain_memory
SET verification_status = $3, verified_by = $4, verified_at = now(), updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, ontology, scope, object_type, object_pk, title, content, tags, markings,
          verification_status, verified_by, verified_at, expires_at, confidence,
          source_session_id, embedding_mode, created_by, created_at, updated_at`,
			tenant.OrgFrom(ctx), id, vStatus, strings.TrimSpace(verifiedBy),
		).Scan(&m.ID, &m.OrgID, &m.Ontology, &m.Scope, &m.ObjectType, &m.ObjectPK, &m.Title, &m.Content, &m.Tags, &m.Markings,
			&m.VerificationStatus, &m.VerifiedBy, &m.VerifiedAt, &m.ExpiresAt, &m.Confidence,
			&m.SourceSessionID, &m.EmbeddingMode, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PGDomainGovernanceStore) DeleteDomainMemory(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.domain_memory WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errors.New("domain memory not found")
		}
		return nil
	})
}

func (s *PGDomainGovernanceStore) UpsertPromptVersion(ctx context.Context, pv PromptVersion) (*PromptVersion, error) {
	if pv.ID == "" {
		pv.ID = "prv_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	pv.OrgID = tenant.OrgFrom(ctx)
	if pv.VersionTag == "" {
		pv.VersionTag = "v1"
	}
	sumJSON := []byte("{}")
	if len(pv.EvalSummary) > 0 {
		if b, err := json.Marshal(pv.EvalSummary); err == nil {
			sumJSON = b
		}
	}
	var out PromptVersion
	var rawSum []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if pv.IsActive {
			// One version of a function is active at a time.
			if _, err := tx.Exec(ctx, `UPDATE agent.prompt_version SET is_active = false WHERE org_id = $1 AND ontology = $2 AND function_name = $3`, pv.OrgID, pv.Ontology, pv.FunctionName); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `
INSERT INTO agent.prompt_version
  (id, org_id, ontology, function_name, version_tag, description, system_prompt, prompt_template,
   model, temperature, is_active, eval_summary, created_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, now())
ON CONFLICT (org_id, ontology, function_name, version_tag) DO UPDATE SET
  description = EXCLUDED.description,
  system_prompt = EXCLUDED.system_prompt,
  prompt_template = EXCLUDED.prompt_template,
  model = EXCLUDED.model,
  temperature = EXCLUDED.temperature,
  is_active = EXCLUDED.is_active
RETURNING id, org_id, ontology, function_name, version_tag, description, system_prompt, prompt_template,
          model, temperature, is_active, eval_summary, created_by, created_at`,
			pv.ID, pv.OrgID, pv.Ontology, pv.FunctionName, pv.VersionTag,
			pv.Description, pv.SystemPrompt, pv.PromptTemplate, pv.Model, pv.Temperature,
			pv.IsActive, string(sumJSON), pv.CreatedBy,
		).Scan(&out.ID, &out.OrgID, &out.Ontology, &out.FunctionName, &out.VersionTag,
			&out.Description, &out.SystemPrompt, &out.PromptTemplate, &out.Model, &out.Temperature,
			&out.IsActive, &rawSum, &out.CreatedBy, &out.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(rawSum) > 0 {
		_ = json.Unmarshal(rawSum, &out.EvalSummary)
	}
	return &out, nil
}

func (s *PGDomainGovernanceStore) ListPromptVersions(ctx context.Context, ontology, functionName string) ([]PromptVersion, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []PromptVersion{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, function_name, version_tag, description, system_prompt, prompt_template,
       model, temperature, is_active, eval_summary, created_by, created_at
FROM agent.prompt_version
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR function_name = $3)
ORDER BY function_name ASC, created_at DESC`, orgID, ontology, functionName)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pv PromptVersion
			var rawSum []byte
			if err := rows.Scan(&pv.ID, &pv.OrgID, &pv.Ontology, &pv.FunctionName, &pv.VersionTag,
				&pv.Description, &pv.SystemPrompt, &pv.PromptTemplate, &pv.Model, &pv.Temperature,
				&pv.IsActive, &rawSum, &pv.CreatedBy, &pv.CreatedAt); err != nil {
				return err
			}
			if len(rawSum) > 0 {
				_ = json.Unmarshal(rawSum, &pv.EvalSummary)
			}
			out = append(out, pv)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGDomainGovernanceStore) GetPromptVersion(ctx context.Context, id string) (*PromptVersion, error) {
	orgID := tenant.OrgFrom(ctx)
	var pv PromptVersion
	var rawSum []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, function_name, version_tag, description, system_prompt, prompt_template,
       model, temperature, is_active, eval_summary, created_by, created_at
FROM agent.prompt_version
WHERE org_id = $1 AND id = $2`, orgID, id).Scan(&pv.ID, &pv.OrgID, &pv.Ontology, &pv.FunctionName, &pv.VersionTag,
			&pv.Description, &pv.SystemPrompt, &pv.PromptTemplate, &pv.Model, &pv.Temperature,
			&pv.IsActive, &rawSum, &pv.CreatedBy, &pv.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(rawSum) > 0 {
		_ = json.Unmarshal(rawSum, &pv.EvalSummary)
	}
	return &pv, nil
}

func (s *PGDomainGovernanceStore) ActivatePromptVersion(ctx context.Context, id string) (*PromptVersion, error) {
	orgID := tenant.OrgFrom(ctx)
	var out PromptVersion
	var rawSum []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var ont, fn string
		if err := tx.QueryRow(ctx, `SELECT ontology, function_name FROM agent.prompt_version WHERE org_id = $1 AND id = $2`, orgID, id).Scan(&ont, &fn); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent.prompt_version SET is_active = false WHERE org_id = $1 AND ontology = $2 AND function_name = $3`, orgID, ont, fn); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
UPDATE agent.prompt_version SET is_active = true
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, ontology, function_name, version_tag, description, system_prompt, prompt_template,
          model, temperature, is_active, eval_summary, created_by, created_at`, orgID, id).
			Scan(&out.ID, &out.OrgID, &out.Ontology, &out.FunctionName, &out.VersionTag,
				&out.Description, &out.SystemPrompt, &out.PromptTemplate, &out.Model, &out.Temperature,
				&out.IsActive, &rawSum, &out.CreatedBy, &out.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(rawSum) > 0 {
		_ = json.Unmarshal(rawSum, &out.EvalSummary)
	}
	return &out, nil
}

func (s *PGDomainGovernanceStore) UpdatePromptEvalSummary(ctx context.Context, id string, summary map[string]any) error {
	orgID := tenant.OrgFrom(ctx)
	b, _ := json.Marshal(summary)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent.prompt_version SET eval_summary = $3::jsonb WHERE org_id = $1 AND id = $2`, orgID, id, string(b))
		return err
	})
}

func (s *PGDomainGovernanceStore) DeletePromptVersion(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.prompt_version WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errors.New("prompt version not found")
		}
		return nil
	})
}

func (s *PGDomainGovernanceStore) SaveAutonomousRun(ctx context.Context, run AutonomousRun) (*AutonomousRun, error) {
	if run.ID == "" {
		run.ID = "arun_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	run.OrgID = tenant.OrgFrom(ctx)
	traceJSON, _ := json.Marshal(run.ToolTrace)
	if len(traceJSON) == 0 || string(traceJSON) == "null" {
		traceJSON = []byte("[]")
	}
	approvals := run.ApprovalIDs
	if approvals == nil {
		approvals = []string{}
	}
	var out AutonomousRun
	var rawTrace []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO agent.autonomous_run
  (id, org_id, ontology, automation_name, trigger_kind, object_type, object_pk, guardrail_mode,
   prompt, status, session_id, answer, tool_trace, approval_ids, input_tokens, output_tokens,
   cost_cny, duration_ms, error_message, triggered_by, created_at, finished_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14,$15,$16,$17,$18,$19,$20,now(),$21)
ON CONFLICT (id) DO UPDATE SET
  status = EXCLUDED.status,
  session_id = EXCLUDED.session_id,
  answer = EXCLUDED.answer,
  tool_trace = EXCLUDED.tool_trace,
  approval_ids = EXCLUDED.approval_ids,
  input_tokens = EXCLUDED.input_tokens,
  output_tokens = EXCLUDED.output_tokens,
  cost_cny = EXCLUDED.cost_cny,
  duration_ms = EXCLUDED.duration_ms,
  error_message = EXCLUDED.error_message,
  finished_at = EXCLUDED.finished_at
RETURNING id, org_id, ontology, automation_name, trigger_kind, object_type, object_pk, guardrail_mode,
          prompt, status, session_id, answer, tool_trace, approval_ids, input_tokens, output_tokens,
          cost_cny, duration_ms, error_message, triggered_by, created_at, finished_at`,
			run.ID, run.OrgID, run.Ontology, run.AutomationName, run.TriggerKind, run.ObjectType, run.ObjectPK,
			run.GuardrailMode, run.Prompt, run.Status, run.SessionID, run.Answer, string(traceJSON), approvals,
			run.InputTokens, run.OutputTokens, run.CostCNY, run.DurationMS, run.ErrorMessage, run.TriggeredBy, run.FinishedAt,
		).Scan(&out.ID, &out.OrgID, &out.Ontology, &out.AutomationName, &out.TriggerKind, &out.ObjectType, &out.ObjectPK,
			&out.GuardrailMode, &out.Prompt, &out.Status, &out.SessionID, &out.Answer, &rawTrace, &out.ApprovalIDs,
			&out.InputTokens, &out.OutputTokens, &out.CostCNY, &out.DurationMS, &out.ErrorMessage, &out.TriggeredBy,
			&out.CreatedAt, &out.FinishedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(rawTrace) > 0 {
		_ = json.Unmarshal(rawTrace, &out.ToolTrace)
	}
	return &out, nil
}

func (s *PGDomainGovernanceStore) ListAutonomousRuns(ctx context.Context, ontology, automationName string, triggeredBy []string, limit int) ([]AutonomousRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	out := []AutonomousRun{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, automation_name, trigger_kind, object_type, object_pk, guardrail_mode,
       prompt, status, session_id, answer, tool_trace, approval_ids, input_tokens, output_tokens,
       cost_cny, duration_ms, error_message, triggered_by, created_at, finished_at
FROM agent.autonomous_run
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR automation_name = $3)
  AND ($4::text[] IS NULL OR triggered_by = ANY($4))
ORDER BY created_at DESC
LIMIT $5`, orgID, ontology, automationName, triggeredBy, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r AutonomousRun
			var rawTrace []byte
			if err := rows.Scan(&r.ID, &r.OrgID, &r.Ontology, &r.AutomationName, &r.TriggerKind, &r.ObjectType, &r.ObjectPK,
				&r.GuardrailMode, &r.Prompt, &r.Status, &r.SessionID, &r.Answer, &rawTrace, &r.ApprovalIDs,
				&r.InputTokens, &r.OutputTokens, &r.CostCNY, &r.DurationMS, &r.ErrorMessage, &r.TriggeredBy,
				&r.CreatedAt, &r.FinishedAt); err != nil {
				return err
			}
			if len(rawTrace) > 0 {
				_ = json.Unmarshal(rawTrace, &r.ToolTrace)
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// ---------- In-Memory Store (for Unit Tests & Ephemeral Dev Mode) ----------

type memMemItem struct {
	mem DomainMemory
	vec []float32
}

type MemoryDomainGovernanceStore struct {
	mu       sync.RWMutex
	memories map[string]memMemItem
	prompts  map[string]PromptVersion
	runs     []AutonomousRun
}

func NewMemoryDomainGovernanceStore() *MemoryDomainGovernanceStore {
	return &MemoryDomainGovernanceStore{
		memories: map[string]memMemItem{},
		prompts:  map[string]PromptVersion{},
	}
}

func (s *MemoryDomainGovernanceStore) UpsertDomainMemory(ctx context.Context, m DomainMemory, vec []float32) (*DomainMemory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.ID == "" {
		m.ID = "dmem_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	m.OrgID = tenant.OrgFrom(ctx)
	if m.EmbeddingMode != media.EmbeddingModeLive {
		m.EmbeddingMode = media.EmbeddingModeDeterministic
	}
	m.Markings = authz.NormalizeMarkings(m.Markings)
	m.VerificationStatus = normalizeMemoryStatus(m.VerificationStatus)
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	s.memories[m.ID] = memMemItem{mem: m, vec: vec}
	cp := m
	return &cp, nil
}

func (s *MemoryDomainGovernanceStore) ListDomainMemories(ctx context.Context, ontology, objectType, objectPK string, limit int) ([]DomainMemory, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	sc, _ := MemoryAccessFrom(ctx)
	now := time.Now().UTC()
	var out []DomainMemory
	for _, it := range s.memories {
		m := it.mem
		if m.OrgID != orgID {
			continue
		}
		if ontology != "" && m.Ontology != ontology {
			continue
		}
		if objectType != "" && m.ObjectType != objectType {
			continue
		}
		if objectPK != "" && m.ObjectPK != objectPK {
			continue
		}
		if !memoryMatchesScope(m, sc, now) {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryDomainGovernanceStore) SearchDomainMemories(ctx context.Context, ontology, query string, qVec QueryVector, objectType, objectPK string, topK int) ([]DomainMemory, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	sc, _ := MemoryAccessFrom(ctx)
	now := time.Now().UTC()
	lowQ := strings.ToLower(strings.TrimSpace(query))
	var out []DomainMemory
	for _, it := range s.memories {
		m := it.mem
		if m.OrgID != orgID {
			continue
		}
		if ontology != "" && m.Ontology != ontology {
			continue
		}
		if objectType != "" && m.ObjectType != objectType {
			continue
		}
		if objectPK != "" && m.ObjectPK != objectPK {
			continue
		}
		if !memoryMatchesScope(m, sc, now) {
			continue
		}
		scScore := 0.0
		near := len(qVec.Values) > 0 && len(it.vec) == len(qVec.Values) && m.EmbeddingMode == qVec.Mode
		if near {
			scScore = cosineSim(qVec.Values, it.vec) * 0.7
		}
		if lowQ != "" && (strings.Contains(strings.ToLower(m.Title), lowQ) || strings.Contains(strings.ToLower(m.Content), lowQ)) {
			scScore += 0.3
		}
		if scScore > 0 || near {
			m.Score = scScore
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if topK > 0 && len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

func (s *MemoryDomainGovernanceStore) GetDomainMemory(ctx context.Context, id string) (*DomainMemory, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.memories[id]
	if !ok || it.mem.OrgID != tenant.OrgFrom(ctx) {
		return nil, ErrNotFound
	}
	cp := it.mem
	return &cp, nil
}

func (s *MemoryDomainGovernanceStore) VerifyDomainMemory(ctx context.Context, id, status, verifiedBy string) (*DomainMemory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.memories[id]
	if !ok || it.mem.OrgID != tenant.OrgFrom(ctx) {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	it.mem.VerificationStatus = normalizeMemoryStatus(status)
	it.mem.VerifiedBy = strings.TrimSpace(verifiedBy)
	it.mem.VerifiedAt = &now
	it.mem.UpdatedAt = now
	s.memories[id] = it
	cp := it.mem
	return &cp, nil
}

func (s *MemoryDomainGovernanceStore) DeleteDomainMemory(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if it, ok := s.memories[id]; !ok || it.mem.OrgID != tenant.OrgFrom(ctx) {
		return errors.New("domain memory not found")
	}
	delete(s.memories, id)
	return nil
}

func (s *MemoryDomainGovernanceStore) UpsertPromptVersion(ctx context.Context, pv PromptVersion) (*PromptVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pv.ID == "" {
		pv.ID = "prv_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	pv.OrgID = tenant.OrgFrom(ctx)
	if pv.VersionTag == "" {
		pv.VersionTag = "v1"
	}
	if pv.CreatedAt.IsZero() {
		pv.CreatedAt = time.Now().UTC()
	}
	for k, v := range s.prompts {
		switch {
		case v.OrgID != pv.OrgID || v.Ontology != pv.Ontology || v.FunctionName != pv.FunctionName:
		case v.VersionTag == pv.VersionTag:
			pv.ID = k
		case pv.IsActive:
			v.IsActive = false
			s.prompts[k] = v
		}
	}
	s.prompts[pv.ID] = pv
	cp := pv
	return &cp, nil
}

func (s *MemoryDomainGovernanceStore) ListPromptVersions(ctx context.Context, ontology, functionName string) ([]PromptVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var out []PromptVersion
	for _, pv := range s.prompts {
		if pv.OrgID != orgID {
			continue
		}
		if ontology != "" && pv.Ontology != ontology {
			continue
		}
		if functionName != "" && pv.FunctionName != functionName {
			continue
		}
		out = append(out, pv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *MemoryDomainGovernanceStore) GetPromptVersion(ctx context.Context, id string) (*PromptVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pv, ok := s.prompts[id]
	if !ok || pv.OrgID != tenant.OrgFrom(ctx) {
		return nil, errors.New("prompt version not found")
	}
	cp := pv
	return &cp, nil
}

func (s *MemoryDomainGovernanceStore) ActivatePromptVersion(ctx context.Context, id string) (*PromptVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	target, ok := s.prompts[id]
	if !ok || target.OrgID != orgID {
		return nil, errors.New("prompt version not found")
	}
	for k, v := range s.prompts {
		if v.OrgID == orgID && v.Ontology == target.Ontology && v.FunctionName == target.FunctionName {
			v.IsActive = (k == id)
			s.prompts[k] = v
		}
	}
	res := s.prompts[id]
	return &res, nil
}

func (s *MemoryDomainGovernanceStore) UpdatePromptEvalSummary(ctx context.Context, id string, summary map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	pv, ok := s.prompts[id]
	if !ok || pv.OrgID != tenant.OrgFrom(ctx) {
		return errors.New("prompt version not found")
	}
	pv.EvalSummary = summary
	s.prompts[id] = pv
	return nil
}

func (s *MemoryDomainGovernanceStore) DeletePromptVersion(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	pv, ok := s.prompts[id]
	if !ok || pv.OrgID != tenant.OrgFrom(ctx) {
		return errors.New("prompt version not found")
	}
	delete(s.prompts, id)
	return nil
}

func (s *MemoryDomainGovernanceStore) SaveAutonomousRun(ctx context.Context, run AutonomousRun) (*AutonomousRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.ID == "" {
		run.ID = "arun_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	run.OrgID = tenant.OrgFrom(ctx)
	if run.CreatedAt.IsZero() {
		run.CreatedAt = time.Now().UTC()
	}
	for i := range s.runs {
		if s.runs[i].ID == run.ID {
			s.runs[i] = run
			cp := run
			return &cp, nil
		}
	}
	s.runs = append([]AutonomousRun{run}, s.runs...)
	cp := run
	return &cp, nil
}

func (s *MemoryDomainGovernanceStore) ListAutonomousRuns(ctx context.Context, ontology, automationName string, triggeredBy []string, limit int) ([]AutonomousRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var out []AutonomousRun
	for _, r := range s.runs {
		if r.OrgID != orgID {
			continue
		}
		if ontology != "" && r.Ontology != ontology {
			continue
		}
		if automationName != "" && r.AutomationName != automationName {
			continue
		}
		if triggeredBy != nil && !slices.Contains(triggeredBy, r.TriggeredBy) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ---------- Runtime High-Level Operations: Prompt A/B Eval & Autonomous Runner ----------

// ComparePromptVersions runs suite head-to-head against PromptVersion A and PromptVersion B
// and computes pass-rate, score, token, cost, and latency deltas.
func (rt *Runtime) ComparePromptVersions(ctx context.Context, caller Caller, suite EvalSuite, verA, verB PromptVersion, providerMode, model string) (*PromptABCompareResult, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	runA, err := rt.RunEvalSuite(ctx, caller, suite, EvalRunOptions{
		ProviderMode:           providerMode,
		Model:                  firstNonEmptyStr(verA.Model, model),
		PromptVersion:          verA.VersionTag,
		SystemPromptOverride:   verA.SystemPrompt,
		PromptTemplateOverride: verA.PromptTemplate,
		Temperature:            verA.Temperature,
	})
	if err != nil {
		return nil, fmt.Errorf("eval prompt A (%s): %w", verA.VersionTag, err)
	}
	runB, err := rt.RunEvalSuite(ctx, caller, suite, EvalRunOptions{
		ProviderMode:           providerMode,
		Model:                  firstNonEmptyStr(verB.Model, model),
		PromptVersion:          verB.VersionTag,
		SystemPromptOverride:   verB.SystemPrompt,
		PromptTemplateOverride: verB.PromptTemplate,
		Temperature:            verB.Temperature,
	})
	if err != nil {
		return nil, fmt.Errorf("eval prompt B (%s): %w", verB.VersionTag, err)
	}

	if rt.DomainGov != nil {
		if verA.ID != "" {
			_ = rt.DomainGov.UpdatePromptEvalSummary(ctx, verA.ID, map[string]any{
				"suiteName": suite.Name, "passRate": runA.PassRate, "avgScore": runA.AvgScore, "totalTokens": runA.TotalTokens,
			})
		}
		if verB.ID != "" {
			_ = rt.DomainGov.UpdatePromptEvalSummary(ctx, verB.ID, map[string]any{
				"suiteName": suite.Name, "passRate": runB.PassRate, "avgScore": runB.AvgScore, "totalTokens": runB.TotalTokens,
			})
		}
	}

	byCaseB := map[string]EvalCaseResult{}
	for _, r := range runB.Results {
		byCaseB[r.CaseID] = r
	}
	var diffs []PromptABCaseDiff
	for _, ra := range runA.Results {
		rb := byCaseB[ra.CaseID]
		delta := rb.Score - ra.Score
		state := "TIED"
		if (rb.Passed && !ra.Passed) || delta > 0.001 {
			state = "IMPROVED"
		} else if (!rb.Passed && ra.Passed) || delta < -0.001 {
			state = "REGRESSED"
		}
		diffs = append(diffs, PromptABCaseDiff{
			CaseID:          ra.CaseID,
			Description:     ra.Description,
			PassedA:         ra.Passed,
			PassedB:         rb.Passed,
			ScoreA:          ra.Score,
			ScoreB:          rb.Score,
			ScoreDelta:      math.Round(delta*1000) / 1000,
			TokensA:         ra.InputTokens + ra.OutputTokens,
			TokensB:         rb.InputTokens + rb.OutputTokens,
			LatencyMsA:      ra.LatencyMS,
			LatencyMsB:      rb.LatencyMS,
			RegressionState: state,
		})
	}

	passDelta := runB.PassRate - runA.PassRate
	scoreDelta := runB.AvgScore - runA.AvgScore
	tokA := runA.TotalTokens
	tokB := runB.TotalTokens
	winner := "TIE"
	if passDelta > 0.001 || (math.Abs(passDelta) <= 0.001 && scoreDelta > 0.001) {
		winner = "B"
	} else if passDelta < -0.001 || (math.Abs(passDelta) <= 0.001 && scoreDelta < -0.001) {
		winner = "A"
	}

	return &PromptABCompareResult{
		SuiteName:      suite.Name,
		Ontology:       suite.Ontology,
		FunctionName:   suite.TargetName,
		ProviderMode:   runA.ProviderMode,
		VersionA:       verA,
		VersionB:       verB,
		RunA:           runA,
		RunB:           runB,
		PassRateDelta:  math.Round(passDelta*1000) / 1000,
		AvgScoreDelta:  math.Round(scoreDelta*1000) / 1000,
		TokenDelta:     tokB - tokA,
		CostCnyDelta:   math.Round((runB.TotalCostCNY-runA.TotalCostCNY)*10000) / 10000,
		LatencyMsDelta: runB.P95LatencyMS - runA.P95LatencyMS,
		Winner:         winner,
		CaseDiffs:      diffs,
	}, nil
}

// AutonomousRunRequest triggers one governed background agent execution.
type AutonomousRunRequest struct {
	Ontology       string `json:"ontology"`
	AutomationName string `json:"automationName,omitempty"`
	TriggerKind    string `json:"triggerKind,omitempty"`
	ObjectType     string `json:"objectType,omitempty"`
	ObjectPK       string `json:"objectPk,omitempty"`
	GuardrailMode  string `json:"guardrailMode,omitempty"` // READ_ONLY (default) | APPROVAL_REQUIRED
	Prompt         string `json:"prompt,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Model          string `json:"model,omitempty"`
	SaveMemory     bool   `json:"saveMemory,omitempty"`
}

// ExecuteAutonomousTask runs a background agent session strictly bounded by guardrailMode
// (READ_ONLY -> PermissionMode Plan; APPROVAL_REQUIRED -> PermissionMode Default with CoW Scenario + human approval).
func (rt *Runtime) ExecuteAutonomousTask(ctx context.Context, caller Caller, req AutonomousRunRequest) (*AutonomousRun, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	start := time.Now()
	ontName := strings.TrimSpace(req.Ontology)
	if ontName == "" {
		ontName = "mro"
	}
	if err := caller.mayUse(ontName); err != nil {
		return nil, err
	}
	guardrail := strings.ToUpper(strings.TrimSpace(req.GuardrailMode))
	prompt := strings.TrimSpace(req.Prompt)
	triggerKind := strings.ToUpper(strings.TrimSpace(req.TriggerKind))
	if triggerKind == "" {
		triggerKind = "MANUAL"
	}
	autoName := strings.TrimSpace(req.AutomationName)

	// If automationName references a compiled AutomationType with effect.agentTask, inherit its defaults.
	if autoName != "" && rt.Ontologies != nil {
		if ont, err := rt.Ontologies.Active(ctx); err == nil && ont != nil {
			if auto := ont.Automations[autoName]; auto != nil && auto.Effect != nil && auto.Effect.AgentTask != nil {
				if prompt == "" {
					prompt = auto.Effect.AgentTask.Prompt
				}
				if guardrail == "" {
					guardrail = auto.Effect.AgentTask.GuardrailMode
				}
				if !req.SaveMemory {
					req.SaveMemory = auto.Effect.AgentTask.SaveMemory
				}
				if req.Provider == "" {
					req.Provider = auto.Effect.AgentTask.Provider
				}
				if req.Model == "" {
					req.Model = auto.Effect.AgentTask.Model
				}
			}
		}
	}
	if guardrail != "APPROVAL_REQUIRED" {
		guardrail = "READ_ONLY"
	}
	if prompt == "" {
		return nil, errors.New("prompt is required for autonomous agent task")
	}
	if autoName == "" {
		autoName = "manual_autonomous_task"
	}
	if req.ObjectPK != "" {
		prompt = strings.ReplaceAll(prompt, "{{pk}}", req.ObjectPK)
	}

	permMode := ModePlan // STRICT READ-ONLY guardrail
	if guardrail == "APPROVAL_REQUIRED" {
		permMode = ModeDefault // Mutations MUST stage in CoW Scenario and pause for human approval
	}

	sess, err := rt.CreateSession(ctx, caller, CreateSessionInput{
		Ontology:       ontName,
		Title:          fmt.Sprintf("[Autonomous] %s", autoName),
		Surface:        SurfaceAutomation,
		PermissionMode: permMode,
		ToolDomain:     DomainBusiness,
		Provider:       req.Provider,
		Model:          req.Model,
	})
	if err != nil {
		return nil, err
	}

	updatedSess, sendErr := rt.SendMessage(ctx, caller, sess.SessionID, prompt, permMode, req.Provider, req.Model, false)
	fin := time.Now().UTC()
	run := AutonomousRun{
		ID:             "arun_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:          tenant.OrgFrom(ctx),
		Ontology:       ontName,
		AutomationName: autoName,
		TriggerKind:    triggerKind,
		ObjectType:     req.ObjectType,
		ObjectPK:       req.ObjectPK,
		GuardrailMode:  guardrail,
		Prompt:         prompt,
		SessionID:      sess.SessionID,
		Status:         "SUCCEEDED",
		DurationMS:     int(time.Since(start).Milliseconds()),
		TriggeredBy:    caller.ID,
		CreatedAt:      start.UTC(),
		FinishedAt:     &fin,
	}
	if sendErr != nil {
		run.Status = "FAILED"
		run.ErrorMessage = sendErr.Error()
	}
	if updatedSess != nil {
		run.InputTokens = updatedSess.TotalInputTokens
		run.OutputTokens = updatedSess.TotalOutputTokens
		run.CostCNY = updatedSess.TotalCostCNY
		if updatedSess.Status == SessionWaitingApproval {
			run.Status = "PENDING_APPROVAL"
		}
	}

	// Collect assistant answer, tool trace, and any generated human approval IDs.
	if msgs, err := rt.Store.ListMessages(ctx, sess.SessionID); err == nil {
		for _, msg := range msgs {
			for _, blk := range msg.Content {
				switch blk.Type {
				case "text":
					if msg.Role == "assistant" && strings.TrimSpace(blk.Text) != "" {
						run.Answer = blk.Text
					}
				case "tool_result":
					preview := blk.ToolOutput
					if len(preview) > 280 {
						preview = preview[:280] + "…"
					}
					run.ToolTrace = append(run.ToolTrace, map[string]any{
						"tool":    blk.ToolName,
						"isError": blk.IsError,
						"output":  preview,
					})
				}
			}
		}
	}
	if aps, err := rt.Store.ListApprovals(ctx, ApprovalFilter{SessionID: sess.SessionID}); err == nil {
		for _, ap := range aps {
			run.ApprovalIDs = append(run.ApprovalIDs, ap.ApprovalID)
		}
	}

	// Optionally persist distilled findings into cross-session Domain Memory.
	if req.SaveMemory && run.Status == "SUCCEEDED" && strings.TrimSpace(run.Answer) != "" && rt.DomainGov != nil {
		summary := run.Answer
		if len([]rune(summary)) > 1000 {
			summary = string([]rune(summary)[:1000]) + "…"
		}
		vec, err := rt.embed(ctx, "", autoName+" "+summary)
		if err != nil {
			slog.WarnContext(ctx, "memory saved without a vector, so only its words can be searched", "automation", autoName, "err", err)
		}
		_, _ = rt.DomainGov.UpsertDomainMemory(ctx, DomainMemory{
			Ontology:           ontName,
			ObjectType:         req.ObjectType,
			ObjectPK:           req.ObjectPK,
			Title:              fmt.Sprintf("自主任务洞察：%s", autoName),
			Content:            summary,
			Tags:               []string{"autonomous", autoName},
			Markings:           authz.NormalizeMarkings(caller.Markings),
			VerificationStatus: MemoryStatusProposed,
			Confidence:         0.85,
			SourceSessionID:    sess.SessionID,
			EmbeddingMode:      vec.Mode,
			CreatedBy:          caller.ID,
		}, vec.Values)
	}

	if rt.DomainGov != nil {
		return rt.DomainGov.SaveAutonomousRun(ctx, run)
	}
	return &run, nil
}

// embed returns the vector of text in the given embedding mode, or in the configured one when mode is empty.
func (rt *Runtime) embed(ctx context.Context, mode, text string) (QueryVector, error) {
	if rt.Embedder == nil {
		return QueryVector{Mode: mode}, nil
	}
	emb, mode, err := rt.Embedder.Resolve(mode)
	if err != nil {
		return QueryVector{Mode: mode}, err
	}
	vecs, err := emb.Embed(ctx, []string{text})
	if err != nil || len(vecs) == 0 {
		return QueryVector{Mode: mode}, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embed text: %v", err)
	}
	return QueryVector{Values: vecs[0], Mode: mode}, nil
}

func fitDim1024(v []float32) []float32 {
	if len(v) == media.DefaultEmbeddingDim {
		return v
	}
	out := make([]float32, media.DefaultEmbeddingDim)
	copy(out, v)
	return out
}

func cosineSim(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
