package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

const (
	EpisodicScopeUser   = "USER"
	EpisodicScopeObject = "OBJECT"
)

// EpisodicMemory stores cross-session user-level or anchor-object episodic memory
// with monotonic CBAC marking inheritance and optional TTL expiration.
type EpisodicMemory struct {
	ID               string     `json:"id"`
	OrgID            string     `json:"orgId"`
	Ontology         string     `json:"ontology"`
	UserID           string     `json:"userId"`
	Scope            string     `json:"scope"` // USER | OBJECT
	AnchorObjectType string     `json:"anchorObjectType,omitempty"`
	AnchorObjectPK   string     `json:"anchorObjectPk,omitempty"`
	Summary          string     `json:"summary"`
	Content          string     `json:"content"`
	Tags             []string   `json:"tags,omitempty"`
	Markings         []string   `json:"markings,omitempty"`
	Importance       float64    `json:"importance"`
	SourceSessionID  string     `json:"sourceSessionId,omitempty"`
	SourceTurnID     string     `json:"sourceTurnId,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// EpisodicMemoryFilter narrows episodic memory listings and recall.
type EpisodicMemoryFilter struct {
	Ontology         string
	UserID           string
	Scope            string
	AnchorObjectType string
	AnchorObjectPK   string
	Query            string
	CallerMarkings   []string
	IncludeAllUsers  bool
	Limit            int
}

// EpisodicEraseFilter selects episodic memories for admin physical erasure.
type EpisodicEraseFilter struct {
	ID               string
	UserID           string
	Ontology         string
	AnchorObjectType string
	AnchorObjectPK   string
}

// EpisodicMemoryStore persists cross-session episodic memories with PG 19 FORCE RLS.
type EpisodicMemoryStore interface {
	UpsertEpisodicMemory(ctx context.Context, m EpisodicMemory) (*EpisodicMemory, error)
	GetEpisodicMemory(ctx context.Context, id string) (*EpisodicMemory, error)
	ListEpisodicMemories(ctx context.Context, f EpisodicMemoryFilter) ([]EpisodicMemory, error)
	DeleteEpisodicMemory(ctx context.Context, id string) error
	EraseEpisodicMemories(ctx context.Context, f EpisodicEraseFilter) (int64, error)
	PurgeExpiredEpisodicMemories(ctx context.Context) (int64, error)
}

func normalizeEpisodicScope(raw, anchorType, anchorPK string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case EpisodicScopeObject:
		return EpisodicScopeObject
	case EpisodicScopeUser:
		return EpisodicScopeUser
	default:
		if strings.TrimSpace(anchorType) != "" && strings.TrimSpace(anchorPK) != "" {
			return EpisodicScopeObject
		}
		return EpisodicScopeUser
	}
}

func normalizeEpisodicTags(tags []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		v := strings.TrimSpace(t)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func episodicMatchesFilter(m EpisodicMemory, f EpisodicMemoryFilter, now time.Time) bool {
	if m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
		return false
	}
	if !authz.SatisfiesMarkings(f.CallerMarkings, m.Markings) {
		return false
	}
	if f.Ontology != "" && m.Ontology != f.Ontology {
		return false
	}
	if f.Scope != "" && !strings.EqualFold(m.Scope, f.Scope) {
		return false
	}
	if f.AnchorObjectType != "" && m.AnchorObjectType != f.AnchorObjectType {
		return false
	}
	if f.AnchorObjectPK != "" && m.AnchorObjectPK != f.AnchorObjectPK {
		return false
	}
	if !f.IncludeAllUsers && f.UserID != "" {
		if m.Scope == EpisodicScopeUser && m.UserID != f.UserID {
			return false
		}
		if m.Scope == EpisodicScopeObject && m.UserID != f.UserID && (f.AnchorObjectType == "" || f.AnchorObjectPK == "") {
			return false
		}
	}
	if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
		hay := strings.ToLower(m.Summary + "\n" + m.Content + "\n" + strings.Join(m.Tags, " "))
		if !strings.Contains(hay, q) {
			return false
		}
	}
	return true
}

// ---------- PostgreSQL Implementation (PG 19 Strict RLS) ----------

type PGEpisodicMemoryStore struct {
	Pool *pgxpool.Pool
}

func NewPGEpisodicMemoryStore(pool *pgxpool.Pool) *PGEpisodicMemoryStore {
	return &PGEpisodicMemoryStore{Pool: pool}
}

func (s *PGEpisodicMemoryStore) UpsertEpisodicMemory(ctx context.Context, m EpisodicMemory) (*EpisodicMemory, error) {
	if m.ID == "" {
		m.ID = "emem_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	m.OrgID = tenant.OrgFrom(ctx)
	m.Ontology = strings.TrimSpace(m.Ontology)
	m.UserID = strings.TrimSpace(m.UserID)
	m.AnchorObjectType = strings.TrimSpace(m.AnchorObjectType)
	m.AnchorObjectPK = strings.TrimSpace(m.AnchorObjectPK)
	m.Scope = normalizeEpisodicScope(m.Scope, m.AnchorObjectType, m.AnchorObjectPK)
	m.Summary = strings.TrimSpace(m.Summary)
	m.Content = strings.TrimSpace(m.Content)
	m.Tags = normalizeEpisodicTags(m.Tags)
	m.Markings = authz.NormalizeMarkings(m.Markings)
	if m.Markings == nil {
		m.Markings = []string{}
	}
	if m.Importance <= 0 {
		m.Importance = 0.5
	}
	if m.Importance > 1 {
		m.Importance = 1
	}

	var saved EpisodicMemory
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// Enforce monotonic CBAC marking inheritance: preserve every existing marking on update.
		var existingMarks []string
		err := tx.QueryRow(ctx, `SELECT markings FROM agent.episodic_memory WHERE org_id = $1 AND id = $2 FOR UPDATE`, m.OrgID, m.ID).Scan(&existingMarks)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		m.Markings = authz.UnionMarkings(existingMarks, m.Markings)
		if m.Markings == nil {
			m.Markings = []string{}
		}

		return tx.QueryRow(ctx, `
INSERT INTO agent.episodic_memory (
  id, org_id, ontology, user_id, scope, anchor_object_type, anchor_object_pk,
  summary, content, tags, markings, importance, source_session_id, source_turn_id,
  expires_at, created_at, updated_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7,
  $8, $9, $10, $11, $12, $13, $14,
  $15, now(), now()
)
ON CONFLICT (id) DO UPDATE SET
  summary = EXCLUDED.summary,
  content = EXCLUDED.content,
  tags = EXCLUDED.tags,
  markings = EXCLUDED.markings,
  importance = EXCLUDED.importance,
  expires_at = EXCLUDED.expires_at,
  updated_at = now()
RETURNING id, org_id, ontology, user_id, scope, anchor_object_type, anchor_object_pk,
  summary, content, tags, markings, importance, source_session_id, source_turn_id,
  expires_at, created_at, updated_at`,
			m.ID, m.OrgID, m.Ontology, m.UserID, m.Scope, m.AnchorObjectType, m.AnchorObjectPK,
			m.Summary, m.Content, m.Tags, m.Markings, m.Importance, m.SourceSessionID, m.SourceTurnID,
			m.ExpiresAt,
		).Scan(
			&saved.ID, &saved.OrgID, &saved.Ontology, &saved.UserID, &saved.Scope,
			&saved.AnchorObjectType, &saved.AnchorObjectPK,
			&saved.Summary, &saved.Content, &saved.Tags, &saved.Markings,
			&saved.Importance, &saved.SourceSessionID, &saved.SourceTurnID,
			&saved.ExpiresAt, &saved.CreatedAt, &saved.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *PGEpisodicMemoryStore) GetEpisodicMemory(ctx context.Context, id string) (*EpisodicMemory, error) {
	orgID := tenant.OrgFrom(ctx)
	var m EpisodicMemory
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, user_id, scope, anchor_object_type, anchor_object_pk,
  summary, content, tags, markings, importance, source_session_id, source_turn_id,
  expires_at, created_at, updated_at
FROM agent.episodic_memory
WHERE org_id = $1 AND id = $2`, orgID, id).Scan(
			&m.ID, &m.OrgID, &m.Ontology, &m.UserID, &m.Scope,
			&m.AnchorObjectType, &m.AnchorObjectPK,
			&m.Summary, &m.Content, &m.Tags, &m.Markings,
			&m.Importance, &m.SourceSessionID, &m.SourceTurnID,
			&m.ExpiresAt, &m.CreatedAt, &m.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PGEpisodicMemoryStore) ListEpisodicMemories(ctx context.Context, f EpisodicMemoryFilter) ([]EpisodicMemory, error) {
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := make([]EpisodicMemory, 0)
	now := time.Now().UTC()
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, user_id, scope, anchor_object_type, anchor_object_pk,
  summary, content, tags, markings, importance, source_session_id, source_turn_id,
  expires_at, created_at, updated_at
FROM agent.episodic_memory
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND (expires_at IS NULL OR expires_at > now())
ORDER BY importance DESC, updated_at DESC
LIMIT 500`, orgID, f.Ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m EpisodicMemory
			if err := rows.Scan(
				&m.ID, &m.OrgID, &m.Ontology, &m.UserID, &m.Scope,
				&m.AnchorObjectType, &m.AnchorObjectPK,
				&m.Summary, &m.Content, &m.Tags, &m.Markings,
				&m.Importance, &m.SourceSessionID, &m.SourceTurnID,
				&m.ExpiresAt, &m.CreatedAt, &m.UpdatedAt,
			); err != nil {
				return err
			}
			if episodicMatchesFilter(m, f, now) {
				out = append(out, m)
				if len(out) >= limit {
					break
				}
			}
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGEpisodicMemoryStore) DeleteEpisodicMemory(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.episodic_memory WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGEpisodicMemoryStore) EraseEpisodicMemories(ctx context.Context, f EpisodicEraseFilter) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	clauses := []string{"org_id = $1"}
	args := []any{orgID}
	if strings.TrimSpace(f.ID) != "" {
		args = append(args, strings.TrimSpace(f.ID))
		clauses = append(clauses, fmt.Sprintf("id = $%d", len(args)))
	}
	if strings.TrimSpace(f.UserID) != "" {
		args = append(args, strings.TrimSpace(f.UserID))
		clauses = append(clauses, fmt.Sprintf("user_id = $%d", len(args)))
	}
	if strings.TrimSpace(f.Ontology) != "" {
		args = append(args, strings.TrimSpace(f.Ontology))
		clauses = append(clauses, fmt.Sprintf("ontology = $%d", len(args)))
	}
	if strings.TrimSpace(f.AnchorObjectType) != "" {
		args = append(args, strings.TrimSpace(f.AnchorObjectType))
		clauses = append(clauses, fmt.Sprintf("anchor_object_type = $%d", len(args)))
	}
	if strings.TrimSpace(f.AnchorObjectPK) != "" {
		args = append(args, strings.TrimSpace(f.AnchorObjectPK))
		clauses = append(clauses, fmt.Sprintf("anchor_object_pk = $%d", len(args)))
	}
	if len(args) == 1 {
		return 0, fmt.Errorf("at least one erasure selector (id, userId, ontology, or anchor object) is required")
	}
	var n int64
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.episodic_memory WHERE `+strings.Join(clauses, " AND "), args...)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		return nil
	})
	return n, err
}

func (s *PGEpisodicMemoryStore) PurgeExpiredEpisodicMemories(ctx context.Context) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var n int64
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.episodic_memory WHERE org_id = $1 AND expires_at IS NOT NULL AND expires_at <= now()`, orgID)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		return nil
	})
	return n, err
}

// ---------- In-Memory Implementation (Unit Tests & Ephemeral Mode) ----------

type MemoryEpisodicMemoryStore struct {
	mu    sync.RWMutex
	items map[string]EpisodicMemory
}

func NewMemoryEpisodicMemoryStore() *MemoryEpisodicMemoryStore {
	return &MemoryEpisodicMemoryStore{items: map[string]EpisodicMemory{}}
}

func (s *MemoryEpisodicMemoryStore) UpsertEpisodicMemory(ctx context.Context, m EpisodicMemory) (*EpisodicMemory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.ID == "" {
		m.ID = "emem_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	m.OrgID = tenant.OrgFrom(ctx)
	m.Scope = normalizeEpisodicScope(m.Scope, m.AnchorObjectType, m.AnchorObjectPK)
	m.Tags = normalizeEpisodicTags(m.Tags)
	m.Markings = authz.NormalizeMarkings(m.Markings)
	if m.Importance <= 0 {
		m.Importance = 0.5
	}
	now := time.Now().UTC()
	if prev, ok := s.items[m.ID]; ok && prev.OrgID == m.OrgID {
		// Monotonic CBAC marking inheritance: never shrink existing markings.
		m.Markings = authz.UnionMarkings(prev.Markings, m.Markings)
		m.CreatedAt = prev.CreatedAt
	} else {
		m.CreatedAt = now
	}
	if m.Markings == nil {
		m.Markings = []string{}
	}
	m.UpdatedAt = now
	s.items[m.ID] = m
	cp := m
	return &cp, nil
}

func (s *MemoryEpisodicMemoryStore) GetEpisodicMemory(ctx context.Context, id string) (*EpisodicMemory, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	m, ok := s.items[id]
	if !ok || m.OrgID != orgID {
		return nil, ErrNotFound
	}
	cp := m
	return &cp, nil
}

func (s *MemoryEpisodicMemoryStore) ListEpisodicMemories(ctx context.Context, f EpisodicMemoryFilter) ([]EpisodicMemory, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	now := time.Now().UTC()
	var out []EpisodicMemory
	for _, m := range s.items {
		if m.OrgID != orgID {
			continue
		}
		if episodicMatchesFilter(m, f, now) {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Importance != out[j].Importance {
			return out[i].Importance > out[j].Importance
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *MemoryEpisodicMemoryStore) DeleteEpisodicMemory(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	m, ok := s.items[id]
	if !ok || m.OrgID != orgID {
		return ErrNotFound
	}
	delete(s.items, id)
	return nil
}

func (s *MemoryEpisodicMemoryStore) EraseEpisodicMemories(ctx context.Context, f EpisodicEraseFilter) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	if f.ID == "" && f.UserID == "" && f.Ontology == "" && f.AnchorObjectType == "" && f.AnchorObjectPK == "" {
		return 0, fmt.Errorf("at least one erasure selector is required")
	}
	var n int64
	for id, m := range s.items {
		if m.OrgID != orgID {
			continue
		}
		if f.ID != "" && m.ID != f.ID {
			continue
		}
		if f.UserID != "" && m.UserID != f.UserID {
			continue
		}
		if f.Ontology != "" && m.Ontology != f.Ontology {
			continue
		}
		if f.AnchorObjectType != "" && m.AnchorObjectType != f.AnchorObjectType {
			continue
		}
		if f.AnchorObjectPK != "" && m.AnchorObjectPK != f.AnchorObjectPK {
			continue
		}
		delete(s.items, id)
		n++
	}
	return n, nil
}

func (s *MemoryEpisodicMemoryStore) PurgeExpiredEpisodicMemories(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	var n int64
	for id, m := range s.items {
		if m.OrgID == orgID && m.ExpiresAt != nil && !m.ExpiresAt.After(now) {
			delete(s.items, id)
			n++
		}
	}
	return n, nil
}
