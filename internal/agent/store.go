package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// ErrNotFound indicates a requested agent resource does not exist.
var ErrNotFound = errors.New("agent resource not found")

// SessionFilter narrows session listings.
type SessionFilter struct {
	ActorID         string
	Ontology        string
	TaskID          string
	ParentSessionID string
	Limit           int
}

// ApprovalFilter narrows approval listings.
type ApprovalFilter struct {
	Ontology  string
	SessionID string
	TaskID    string
	Status    ApprovalStatus
	Limit     int
	// ScenarioID limits the listing to requests about this sandbox.
	ScenarioID string
	// WaitingFor limits the listing to approved requests that have not been carried out yet and that wait for this
	// owner of their session.
	WaitingFor string
	// VisibleTo limits the listing to what one caller may see; nil lists everything.
	VisibleTo *ApprovalViewer
}

// ApprovalViewer describes who lists approvals: their own requests, the ones their groups may decide (AnyRole:
// every request with an approver role) or All, always without sessions whose markings they do not hold.
type ApprovalViewer struct {
	IDs      []string
	Groups   []string
	AnyRole  bool
	All      bool
	Markings []string
}

func (v *ApprovalViewer) sees(a *Approval, sessionMarkings []string) bool {
	role := a.RequiredApproverRole
	return (v.All || slices.Contains(v.IDs, a.RequesterID) || role != "" && (v.AnyRole || slices.Contains(v.Groups, role))) &&
		authz.SatisfiesMarkings(v.Markings, sessionMarkings)
}

// Store persists sessions, messages, turns, tool calls, approvals, SSE events, spills, and memory.
type Store interface {
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, sessionID string) (*Session, error)
	UpdateSession(ctx context.Context, s *Session) error
	ListSessions(ctx context.Context, f SessionFilter) ([]*Session, error)
	ForkSession(ctx context.Context, sourceID, newID, actorID string, atSeq int) (*Session, error)

	CreateTurn(ctx context.Context, t *Turn) error
	UpdateTurn(ctx context.Context, t *Turn) error
	ListTurns(ctx context.Context, sessionID string) ([]*Turn, error)

	AppendMessage(ctx context.Context, m *Message) error
	ListMessages(ctx context.Context, sessionID string) ([]Message, error)

	SaveToolCall(ctx context.Context, tc *ToolCallRecord) error
	ListToolCalls(ctx context.Context, sessionID string) ([]*ToolCallRecord, error)

	CreateApproval(ctx context.Context, a *Approval) error
	GetApproval(ctx context.Context, approvalID string) (*Approval, error)
	ListApprovals(ctx context.Context, f ApprovalFilter) ([]*Approval, error)
	DecideApproval(ctx context.Context, approvalID string, status ApprovalStatus, decidedBy, note string) (*Approval, error)

	AppendEvent(ctx context.Context, sessionID, eventType string, payload map[string]any) (StreamEvent, error)
	ListEventsAfter(ctx context.Context, sessionID string, afterEventID int64) ([]StreamEvent, error)

	PutSpill(ctx context.Context, sp *ToolSpill) error
	GetSpill(ctx context.Context, spillID string) (*ToolSpill, error)

	UpsertMemory(ctx context.Context, m MemoryEntry) error
	ListMemory(ctx context.Context, userID, ontology string) ([]MemoryEntry, error)
	DeleteMemory(ctx context.Context, userID, ontology, scope, key string) error
}

// ---------- In-Memory Store (for unit tests & ephemeral CLI runs) ----------

type MemoryStore struct {
	mu        sync.RWMutex
	sessions  map[string]*Session
	turns     map[string][]*Turn
	messages  map[string][]Message
	toolCalls map[string][]*ToolCallRecord
	approvals map[string]*Approval
	events    map[string][]StreamEvent
	nextEvtID int64
	spills    map[string]*ToolSpill
	memory    map[string]MemoryEntry
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		sessions:  map[string]*Session{},
		turns:     map[string][]*Turn{},
		messages:  map[string][]Message{},
		toolCalls: map[string][]*ToolCallRecord{},
		approvals: map[string]*Approval{},
		events:    map[string][]StreamEvent{},
		spills:    map[string]*ToolSpill{},
		memory:    map[string]MemoryEntry{},
	}
}

func clonePendingClarification(c *PendingClarification) *PendingClarification {
	if c == nil {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		cp := *c
		return &cp
	}
	var out PendingClarification
	if err := json.Unmarshal(raw, &out); err != nil {
		cp := *c
		return &cp
	}
	return &out
}

func (m *MemoryStore) CreateSession(ctx context.Context, s *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	if s.OrgID == "" {
		s.OrgID = tenant.OrgFrom(ctx)
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	cp := *s
	cp.ActorGroups = append([]string(nil), s.ActorGroups...)
	cp.Markings = authz.NormalizeMarkings(s.Markings)
	cp.PendingClarification = clonePendingClarification(s.PendingClarification)
	m.sessions[s.SessionID] = &cp
	return nil
}

func (m *MemoryStore) GetSession(ctx context.Context, id string) (*Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok || (s.OrgID != "" && s.OrgID != tenant.OrgFrom(ctx)) {
		return nil, ErrNotFound
	}
	cp := *s
	cp.ActorGroups = append([]string(nil), s.ActorGroups...)
	cp.Markings = append([]string(nil), s.Markings...)
	cp.PendingClarification = clonePendingClarification(s.PendingClarification)
	return &cp, nil
}

func (m *MemoryStore) UpdateSession(ctx context.Context, s *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.sessions[s.SessionID]
	if !ok || (existing.OrgID != "" && existing.OrgID != tenant.OrgFrom(ctx)) {
		return ErrNotFound
	}
	s.UpdatedAt = time.Now().UTC()
	if s.OrgID == "" {
		s.OrgID = existing.OrgID
	}
	cp := *s
	cp.ActorGroups = append([]string(nil), s.ActorGroups...)
	cp.Markings = authz.NormalizeMarkings(s.Markings)
	cp.PendingClarification = clonePendingClarification(s.PendingClarification)
	m.sessions[s.SessionID] = &cp
	return nil
}

func (m *MemoryStore) ListSessions(ctx context.Context, f SessionFilter) ([]*Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var out []*Session
	for _, s := range m.sessions {
		if s.OrgID != "" && s.OrgID != orgID {
			continue
		}
		if f.ActorID != "" && s.ActorID != f.ActorID {
			continue
		}
		if f.Ontology != "" && s.Ontology != f.Ontology {
			continue
		}
		if f.TaskID != "" && s.TaskID != f.TaskID {
			continue
		}
		if f.ParentSessionID != "" && s.ParentSessionID != f.ParentSessionID {
			continue
		}
		cp := *s
		cp.ActorGroups = append([]string(nil), s.ActorGroups...)
		cp.Markings = append([]string(nil), s.Markings...)
		cp.PendingClarification = clonePendingClarification(s.PendingClarification)
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *MemoryStore) ForkSession(ctx context.Context, sourceID, newID, actorID string, atSeq int) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src, ok := m.sessions[sourceID]
	if !ok || (src.OrgID != "" && src.OrgID != tenant.OrgFrom(ctx)) {
		return nil, ErrNotFound
	}
	msgs := m.messages[sourceID]
	if atSeq <= 0 || atSeq > len(msgs) {
		atSeq = len(msgs)
	}
	now := time.Now().UTC()
	cp := *src
	cp.SessionID = newID
	cp.ParentSessionID = ""
	cp.ForkedFromSessionID = sourceID
	cp.ForkedAtSeq = atSeq
	cp.ActorID = actorID
	cp.Status = SessionIdle
	cp.PendingClarification = nil
	cp.Title = src.Title + " (Fork)"
	cp.CreatedAt = now
	cp.UpdatedAt = now
	m.sessions[newID] = &cp

	var cloned []Message
	for _, msg := range msgs {
		if msg.Seq <= atSeq {
			c := msg
			c.MessageID = "msg-" + uuid.NewString()[:12]
			c.SessionID = newID
			cloned = append(cloned, c)
		}
	}
	m.messages[newID] = cloned
	ret := cp
	return &ret, nil
}

func (m *MemoryStore) CreateTurn(_ context.Context, t *Turn) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *t
	m.turns[t.SessionID] = append(m.turns[t.SessionID], &cp)
	return nil
}

func (m *MemoryStore) UpdateTurn(_ context.Context, t *Turn) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.turns[t.SessionID]
	for i, existing := range list {
		if existing.TurnID == t.TurnID {
			cp := *t
			list[i] = &cp
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryStore) ListTurns(_ context.Context, sessionID string) ([]*Turn, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := m.turns[sessionID]
	out := make([]*Turn, len(list))
	for i, t := range list {
		cp := *t
		out[i] = &cp
	}
	return out, nil
}

func (m *MemoryStore) AppendMessage(_ context.Context, msg *Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.messages[msg.SessionID]
	if msg.Seq <= 0 {
		msg.Seq = len(list) + 1
	}
	if msg.MessageID == "" {
		msg.MessageID = "msg-" + uuid.NewString()[:12]
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}
	m.messages[msg.SessionID] = append(list, *msg)
	return nil
}

func (m *MemoryStore) ListMessages(_ context.Context, sessionID string) ([]Message, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := m.messages[sessionID]
	out := make([]Message, len(list))
	copy(out, list)
	return out, nil
}

func (m *MemoryStore) SaveToolCall(_ context.Context, tc *ToolCallRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.toolCalls[tc.SessionID]
	for i, existing := range list {
		if existing.CallID == tc.CallID {
			cp := *tc
			list[i] = &cp
			return nil
		}
	}
	cp := *tc
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.toolCalls[tc.SessionID] = append(list, &cp)
	return nil
}

func (m *MemoryStore) ListToolCalls(_ context.Context, sessionID string) ([]*ToolCallRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := m.toolCalls[sessionID]
	out := make([]*ToolCallRecord, len(list))
	for i, tc := range list {
		cp := *tc
		out[i] = &cp
	}
	return out, nil
}

func (m *MemoryStore) CreateApproval(_ context.Context, a *Approval) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	cp := *a
	m.approvals[a.ApprovalID] = &cp
	return nil
}

func (m *MemoryStore) GetApproval(_ context.Context, id string) (*Approval, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.approvals[id]
	if !ok {
		return nil, ErrNotFound
	}
	return m.withExecution(a), nil
}

// withExecution returns a copy of a that tells what came of it.
func (m *MemoryStore) withExecution(a *Approval) *Approval {
	cp := *a
	for _, c := range m.toolCalls[a.SessionID] {
		if c.CallID == a.CallID {
			cp.setExecution(c.Status, c.ResultSummary)
		}
	}
	return &cp
}

func (m *MemoryStore) ListApprovals(_ context.Context, f ApprovalFilter) ([]*Approval, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*Approval
	for _, a := range m.approvals {
		if f.Ontology != "" && a.Ontology != f.Ontology {
			continue
		}
		if f.SessionID != "" && a.SessionID != f.SessionID {
			continue
		}
		if f.TaskID != "" && a.TaskID != f.TaskID {
			continue
		}
		if f.Status != "" && a.Status != f.Status {
			continue
		}
		if f.ScenarioID != "" && strArg(a.Payload, "scenarioId") != f.ScenarioID {
			continue
		}
		if f.WaitingFor != "" {
			s := m.sessions[a.SessionID]
			if a.Status != ApprovalApproved || s == nil || s.ActorID != f.WaitingFor ||
				!slices.ContainsFunc(m.toolCalls[a.SessionID], func(c *ToolCallRecord) bool { return c.CallID == a.CallID && c.Status == "PENDING" }) {
				continue
			}
		}
		if f.VisibleTo != nil {
			var markings []string
			if s := m.sessions[a.SessionID]; s != nil {
				markings = s.Markings
			}
			if !f.VisibleTo.sees(a, markings) {
				continue
			}
		}
		out = append(out, m.withExecution(a))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *MemoryStore) DecideApproval(_ context.Context, id string, status ApprovalStatus, decidedBy, note string) (*Approval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.approvals[id]
	if !ok {
		return nil, ErrNotFound
	}
	if a.Status != ApprovalPending {
		return nil, fmt.Errorf("approval %s is already %s", id, a.Status)
	}
	now := time.Now().UTC()
	a.Status = status
	a.DecidedBy = decidedBy
	a.DecisionNote = note
	a.DecidedAt = &now
	cp := *a
	return &cp, nil
}

func (m *MemoryStore) AppendEvent(_ context.Context, sessionID, eventType string, payload map[string]any) (StreamEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextEvtID++
	ev := StreamEvent{
		EventID:   m.nextEvtID,
		SessionID: sessionID,
		Type:      eventType,
		Payload:   payload,
		CreatedAt: time.Now().UTC(),
	}
	m.events[sessionID] = append(m.events[sessionID], ev)
	return ev, nil
}

func (m *MemoryStore) ListEventsAfter(_ context.Context, sessionID string, afterEventID int64) ([]StreamEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []StreamEvent
	for _, ev := range m.events[sessionID] {
		if ev.EventID > afterEventID {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (m *MemoryStore) PutSpill(_ context.Context, sp *ToolSpill) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *sp
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.spills[sp.SpillID] = &cp
	return nil
}

func (m *MemoryStore) GetSpill(_ context.Context, id string) (*ToolSpill, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sp, ok := m.spills[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *sp
	return &cp, nil
}

func (m *MemoryStore) UpsertMemory(ctx context.Context, e MemoryEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.Scope == "" {
		e.Scope = "user"
	}
	e.UpdatedAt = time.Now().UTC()
	m.memory[tenant.OrgFrom(ctx)+"|"+e.UserID+"|"+e.Ontology+"|"+e.Scope+"|"+e.Key] = e
	return nil
}

func (m *MemoryStore) ListMemory(ctx context.Context, userID, ontology string) ([]MemoryEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	prefix := tenant.OrgFrom(ctx) + "|"
	var out []MemoryEntry
	for k, e := range m.memory {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if e.UserID == userID && (ontology == "" || e.Ontology == ontology) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *MemoryStore) DeleteMemory(ctx context.Context, userID, ontology, scope, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if scope == "" {
		scope = "user"
	}
	delete(m.memory, tenant.OrgFrom(ctx)+"|"+userID+"|"+ontology+"|"+scope+"|"+key)
	return nil
}

// ---------- PostgreSQL Store (migrations/000017_agent_sessions) ----------

type PGStore struct {
	Pool *pgxpool.Pool
}

func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{Pool: pool} }

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (p *PGStore) CreateSession(ctx context.Context, s *Session) error {
	orgID := s.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
		s.OrgID = orgID
	}
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	markings := authz.NormalizeMarkings(s.Markings)
	if markings == nil {
		markings = []string{}
	}
	clarifyJSON := "{}"
	if s.PendingClarification != nil {
		if b, merr := json.Marshal(s.PendingClarification); merr == nil {
			clarifyJSON = string(b)
		}
	}
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.session (
  org_id, session_id, parent_session_id, forked_from_session_id, forked_at_seq,
  ontology, agent_type, agent_version, canary_token, tainted, taint_reason,
  task_id, actor_id, actor_groups, markings, surface, tool_domain,
  permission_mode, subagent_role, model_binding_id, provider_name, model_name,
  active_scenario_id, pending_clarification, status, title,
  total_input_tokens, total_output_tokens, total_cache_read_tokens, total_cost_cny,
  created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24::jsonb,$25,$26,$27,$28,$29,$30,$31,$32)`,
		orgID, s.SessionID, nullStr(s.ParentSessionID), nullStr(s.ForkedFromSessionID), s.ForkedAtSeq,
		s.Ontology, s.AgentType, s.AgentVersion, s.CanaryToken, s.Tainted, s.TaintReason,
		s.TaskID, s.ActorID, joinComma(s.ActorGroups), markings, string(s.Surface), string(s.ToolDomain),
		string(s.PermissionMode), s.SubagentRole, s.ModelBindingID, s.ProviderName, s.ModelName,
		s.ActiveScenarioID, clarifyJSON, string(s.Status), s.Title,
		s.TotalInputTokens, s.TotalOutputTokens, s.TotalCacheReadTokens, s.TotalCostCNY,
		s.CreatedAt, s.UpdatedAt)
	return err
}

func scanSession(row pgx.Row) (*Session, error) {
	var s Session
	var parentID, forkedFrom *string
	var groups, surface, domain, mode, status string
	var markings []string
	var clarifyRaw []byte
	err := row.Scan(
		&s.OrgID, &s.SessionID, &parentID, &forkedFrom, &s.ForkedAtSeq,
		&s.Ontology, &s.AgentType, &s.AgentVersion, &s.CanaryToken, &s.Tainted, &s.TaintReason,
		&s.TaskID, &s.ActorID, &groups, &markings, &surface, &domain,
		&mode, &s.SubagentRole, &s.ModelBindingID, &s.ProviderName, &s.ModelName,
		&s.ActiveScenarioID, &clarifyRaw, &status, &s.Title,
		&s.TotalInputTokens, &s.TotalOutputTokens, &s.TotalCacheReadTokens, &s.TotalCostCNY,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if parentID != nil {
		s.ParentSessionID = *parentID
	}
	if forkedFrom != nil {
		s.ForkedFromSessionID = *forkedFrom
	}
	if len(clarifyRaw) > 0 && string(clarifyRaw) != "{}" && string(clarifyRaw) != "null" {
		var pc PendingClarification
		if json.Unmarshal(clarifyRaw, &pc) == nil && pc.ClarificationID != "" {
			s.PendingClarification = &pc
		}
	}
	s.ActorGroups = splitCSV(groups)
	s.Markings = authz.NormalizeMarkings(markings)
	s.Surface = Surface(surface)
	s.ToolDomain = ToolDomain(domain)
	s.PermissionMode = PermissionMode(mode)
	s.Status = SessionStatus(status)
	return &s, nil
}

const sessionCols = `org_id, session_id, parent_session_id, forked_from_session_id, forked_at_seq,
  ontology, agent_type, agent_version, canary_token, tainted, taint_reason,
  task_id, actor_id, actor_groups, markings, surface, tool_domain,
  permission_mode, subagent_role, model_binding_id, provider_name, model_name,
  active_scenario_id, pending_clarification, status, title,
  total_input_tokens, total_output_tokens, total_cache_read_tokens, total_cost_cny,
  created_at, updated_at`

func (p *PGStore) GetSession(ctx context.Context, sessionID string) (*Session, error) {
	return scanSession(p.Pool.QueryRow(ctx, `SELECT `+sessionCols+` FROM agent.session WHERE org_id = $1 AND session_id = $2`, tenant.OrgFrom(ctx), sessionID))
}

func (p *PGStore) UpdateSession(ctx context.Context, s *Session) error {
	s.UpdatedAt = time.Now().UTC()
	markings := authz.NormalizeMarkings(s.Markings)
	if markings == nil {
		markings = []string{}
	}
	clarifyJSON := "{}"
	if s.PendingClarification != nil {
		if b, merr := json.Marshal(s.PendingClarification); merr == nil {
			clarifyJSON = string(b)
		}
	}
	ct, err := p.Pool.Exec(ctx, `
UPDATE agent.session SET
  permission_mode = $3, model_binding_id = $4, provider_name = $5, model_name = $6,
  active_scenario_id = $7, pending_clarification = $8::jsonb, status = $9, title = $10, markings = $11,
  total_input_tokens = $12, total_output_tokens = $13, total_cache_read_tokens = $14,
  total_cost_cny = $15, tainted = $16, taint_reason = $17, updated_at = $18
WHERE org_id = $1 AND session_id = $2`,
		tenant.OrgFrom(ctx), s.SessionID, string(s.PermissionMode), s.ModelBindingID, s.ProviderName, s.ModelName,
		s.ActiveScenarioID, clarifyJSON, string(s.Status), s.Title, markings,
		s.TotalInputTokens, s.TotalOutputTokens, s.TotalCacheReadTokens,
		s.TotalCostCNY, s.Tainted, s.TaintReason, s.UpdatedAt)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PGStore) ListSessions(ctx context.Context, f SessionFilter) ([]*Session, error) {
	var conds []string
	var args []any
	add := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(expr, len(args)))
	}
	add("org_id = $%d", tenant.OrgFrom(ctx))
	if f.ActorID != "" {
		add("actor_id = $%d", f.ActorID)
	}
	if f.Ontology != "" {
		add("ontology = $%d", f.Ontology)
	}
	if f.TaskID != "" {
		add("task_id = $%d", f.TaskID)
	}
	if f.ParentSessionID != "" {
		add("parent_session_id = $%d", f.ParentSessionID)
	}
	q := `SELECT ` + sessionCols + ` FROM agent.session WHERE ` + strings.Join(conds, " AND ")
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args = append(args, limit)
	q += fmt.Sprintf(` ORDER BY updated_at DESC LIMIT $%d`, len(args))
	rows, err := p.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (p *PGStore) ForkSession(ctx context.Context, sourceID, newID, actorID string, atSeq int) (*Session, error) {
	src, err := p.GetSession(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	msgs, err := p.ListMessages(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if atSeq <= 0 || atSeq > len(msgs) {
		atSeq = len(msgs)
	}
	cp := *src
	cp.SessionID = newID
	cp.ParentSessionID = ""
	cp.ForkedFromSessionID = sourceID
	cp.ForkedAtSeq = atSeq
	cp.ActorID = actorID
	cp.Status = SessionIdle
	cp.PendingClarification = nil
	cp.Title = src.Title + " (Fork)"
	if err := p.CreateSession(ctx, &cp); err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if m.Seq <= atSeq {
			nm := m
			nm.MessageID = "msg-" + uuid.NewString()[:12]
			nm.SessionID = newID
			if err := p.AppendMessage(ctx, &nm); err != nil {
				return nil, err
			}
		}
	}
	return &cp, nil
}

func (p *PGStore) CreateTurn(ctx context.Context, t *Turn) error {
	markings := authz.NormalizeMarkings(t.Markings)
	if markings == nil {
		markings = []string{}
	}
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.turn (org_id, turn_id, session_id, turn_number, status, provider, model, markings,
  input_tokens, output_tokens, cache_read_tokens, cost_cny, error_message, started_at, finished_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		tenant.OrgFrom(ctx), t.TurnID, t.SessionID, t.TurnNumber, t.Status, t.Provider, t.Model, markings,
		t.InputTokens, t.OutputTokens, t.CacheReadTokens, t.CostCNY, t.ErrorMessage, t.StartedAt, t.FinishedAt)
	return err
}

func (p *PGStore) UpdateTurn(ctx context.Context, t *Turn) error {
	markings := authz.NormalizeMarkings(t.Markings)
	if markings == nil {
		markings = []string{}
	}
	_, err := p.Pool.Exec(ctx, `
UPDATE agent.turn SET status=$3, provider=$4, model=$5, markings=$6, input_tokens=$7, output_tokens=$8,
  cache_read_tokens=$9, cost_cny=$10, error_message=$11, finished_at=$12
WHERE org_id=$1 AND turn_id=$2`,
		tenant.OrgFrom(ctx), t.TurnID, t.Status, t.Provider, t.Model, markings, t.InputTokens, t.OutputTokens,
		t.CacheReadTokens, t.CostCNY, t.ErrorMessage, t.FinishedAt)
	return err
}

func (p *PGStore) ListTurns(ctx context.Context, sessionID string) ([]*Turn, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT turn_id, session_id, turn_number, status, provider, model, markings,
  input_tokens, output_tokens, cache_read_tokens, cost_cny, error_message, started_at, finished_at
FROM agent.turn WHERE org_id = $1 AND session_id = $2 ORDER BY turn_number ASC`, tenant.OrgFrom(ctx), sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Turn
	for rows.Next() {
		var t Turn
		var markings []string
		if err := rows.Scan(&t.TurnID, &t.SessionID, &t.TurnNumber, &t.Status, &t.Provider, &t.Model, &markings,
			&t.InputTokens, &t.OutputTokens, &t.CacheReadTokens, &t.CostCNY, &t.ErrorMessage, &t.StartedAt, &t.FinishedAt); err != nil {
			return nil, err
		}
		t.Markings = authz.NormalizeMarkings(markings)
		out = append(out, &t)
	}
	return out, rows.Err()
}

func (p *PGStore) AppendMessage(ctx context.Context, m *Message) error {
	orgID := tenant.OrgFrom(ctx)
	if m.MessageID == "" {
		m.MessageID = "msg-" + uuid.NewString()[:12]
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	if m.Seq <= 0 {
		var next int
		_ = p.Pool.QueryRow(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM agent.message WHERE org_id = $1 AND session_id = $2`, orgID, m.SessionID).Scan(&next)
		m.Seq = next
	}
	raw, _ := json.Marshal(m.Content)
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.message (org_id, message_id, session_id, turn_id, seq, role, content_json, is_compaction_boundary, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9)`,
		orgID, m.MessageID, m.SessionID, m.TurnID, m.Seq, m.Role, string(raw), m.IsCompactionBoundary, m.CreatedAt)
	return err
}

func (p *PGStore) ListMessages(ctx context.Context, sessionID string) ([]Message, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT message_id, session_id, turn_id, seq, role, content_json, is_compaction_boundary, created_at
FROM agent.message WHERE org_id = $1 AND session_id = $2 ORDER BY seq ASC`, tenant.OrgFrom(ctx), sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var raw []byte
		if err := rows.Scan(&m.MessageID, &m.SessionID, &m.TurnID, &m.Seq, &m.Role, &raw, &m.IsCompactionBoundary, &m.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &m.Content)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (p *PGStore) SaveToolCall(ctx context.Context, tc *ToolCallRecord) error {
	if tc.CreatedAt.IsZero() {
		tc.CreatedAt = time.Now().UTC()
	}
	argsRaw, _ := json.Marshal(tc.Arguments)
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.tool_call (org_id, call_id, session_id, turn_id, tool_name, arguments_json, decision, status, result_summary, spill_ref, duration_ms, created_at)
VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10,$11,$12)
ON CONFLICT (call_id) DO UPDATE SET
  decision = EXCLUDED.decision,
  status = EXCLUDED.status,
  result_summary = EXCLUDED.result_summary,
  spill_ref = EXCLUDED.spill_ref,
  duration_ms = EXCLUDED.duration_ms`,
		tenant.OrgFrom(ctx), tc.CallID, tc.SessionID, tc.TurnID, tc.ToolName, string(argsRaw), tc.Decision, tc.Status, tc.ResultSummary, tc.SpillRef, tc.DurationMs, tc.CreatedAt)
	return err
}

func (p *PGStore) ListToolCalls(ctx context.Context, sessionID string) ([]*ToolCallRecord, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT call_id, session_id, turn_id, tool_name, arguments_json, decision, status, result_summary, spill_ref, duration_ms, created_at
FROM agent.tool_call WHERE org_id = $1 AND session_id = $2 ORDER BY created_at ASC`, tenant.OrgFrom(ctx), sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ToolCallRecord
	for rows.Next() {
		var tc ToolCallRecord
		var raw []byte
		if err := rows.Scan(&tc.CallID, &tc.SessionID, &tc.TurnID, &tc.ToolName, &raw, &tc.Decision, &tc.Status, &tc.ResultSummary, &tc.SpillRef, &tc.DurationMs, &tc.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &tc.Arguments)
		out = append(out, &tc)
	}
	return out, rows.Err()
}

func (p *PGStore) CreateApproval(ctx context.Context, a *Approval) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	pRaw, _ := json.Marshal(a.Payload)
	dRaw, _ := json.Marshal(a.Diff)
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.approval (
  org_id, approval_id, session_id, turn_id, call_id, ontology, task_id, requester_id,
  required_approver_role, kind, title, summary, payload_json, diff_json, status,
  decided_by, decision_note, decided_at, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14::jsonb,$15,$16,$17,$18,$19)`,
		tenant.OrgFrom(ctx), a.ApprovalID, a.SessionID, a.TurnID, a.CallID, a.Ontology, a.TaskID, a.RequesterID,
		a.RequiredApproverRole, string(a.Kind), a.Title, a.Summary, string(pRaw), string(dRaw),
		string(a.Status), a.DecidedBy, a.DecisionNote, a.DecidedAt, a.CreatedAt)
	return err
}

func scanApproval(row pgx.Row) (*Approval, error) {
	var a Approval
	var kind, status, callStatus, callSummary string
	var pRaw, dRaw []byte
	err := row.Scan(
		&a.ApprovalID, &a.SessionID, &a.TurnID, &a.CallID, &a.Ontology, &a.TaskID, &a.RequesterID,
		&a.RequiredApproverRole, &kind, &a.Title, &a.Summary, &pRaw, &dRaw, &status,
		&a.DecidedBy, &a.DecisionNote, &a.DecidedAt, &a.CreatedAt, &callStatus, &callSummary,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.Kind = ApprovalKind(kind)
	a.Status = ApprovalStatus(status)
	_ = json.Unmarshal(pRaw, &a.Payload)
	_ = json.Unmarshal(dRaw, &a.Diff)
	a.setExecution(callStatus, callSummary)
	return &a, nil
}

const approvalCols = `approval_id, session_id, turn_id, call_id, ontology, task_id, requester_id,
  required_approver_role, kind, title, summary, payload_json, diff_json, status,
  decided_by, decision_note, decided_at, created_at,
  coalesce((SELECT c.status FROM agent.tool_call c WHERE c.org_id = approval.org_id AND c.session_id = approval.session_id AND c.call_id = approval.call_id), ''),
  coalesce((SELECT c.result_summary FROM agent.tool_call c WHERE c.org_id = approval.org_id AND c.session_id = approval.session_id AND c.call_id = approval.call_id), '')`

func (p *PGStore) GetApproval(ctx context.Context, approvalID string) (*Approval, error) {
	return scanApproval(p.Pool.QueryRow(ctx, `SELECT `+approvalCols+` FROM agent.approval WHERE org_id = $1 AND approval_id = $2`, tenant.OrgFrom(ctx), approvalID))
}

func (p *PGStore) ListApprovals(ctx context.Context, f ApprovalFilter) ([]*Approval, error) {
	var conds []string
	var args []any
	add := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(expr, len(args)))
	}
	add("org_id = $%d", tenant.OrgFrom(ctx))
	if f.Ontology != "" {
		add("ontology = $%d", f.Ontology)
	}
	if f.SessionID != "" {
		add("session_id = $%d", f.SessionID)
	}
	if f.TaskID != "" {
		add("task_id = $%d", f.TaskID)
	}
	if f.Status != "" {
		add("status = $%d", string(f.Status))
	}
	if f.ScenarioID != "" {
		add("payload_json->>'scenarioId' = $%d", f.ScenarioID)
	}
	if f.WaitingFor != "" {
		add("status = $%d", string(ApprovalApproved))
		add(`EXISTS (SELECT 1 FROM agent.session s JOIN agent.tool_call c ON c.org_id = s.org_id AND c.session_id = s.session_id
			WHERE s.org_id = approval.org_id AND s.session_id = approval.session_id AND c.call_id = approval.call_id
			AND c.status = 'PENDING' AND s.actor_id = $%d)`, f.WaitingFor)
	}
	if v := f.VisibleTo; v != nil {
		if !v.All {
			args = append(args, v.IDs, v.AnyRole, append([]string{}, v.Groups...))
			n := len(args)
			conds = append(conds, fmt.Sprintf(
				"(requester_id = ANY($%d) OR required_approver_role <> '' AND ($%d OR required_approver_role = ANY($%d)))", n-2, n-1, n))
		}
		args = append(args, append([]string{}, v.Markings...))
		markParam := fmt.Sprintf("$%d::text[]", len(args))
		conds = append(conds, `NOT EXISTS (SELECT 1 FROM agent.session s WHERE s.org_id = approval.org_id AND s.session_id = approval.session_id
			AND NOT `+authz.DualModeMarkingsSQL("COALESCE(s.markings, '{}'::text[])", markParam)+`)`)
	}
	q := `SELECT ` + approvalCols + ` FROM agent.approval WHERE ` + strings.Join(conds, " AND ")
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args = append(args, limit)
	q += fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d`, len(args))
	rows, err := p.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (p *PGStore) DecideApproval(ctx context.Context, approvalID string, status ApprovalStatus, decidedBy, note string) (*Approval, error) {
	now := time.Now().UTC()
	row := p.Pool.QueryRow(ctx, `
UPDATE agent.approval SET status = $3, decided_by = $4, decision_note = $5, decided_at = $6
WHERE org_id = $1 AND approval_id = $2 AND status = 'PENDING'
RETURNING `+approvalCols, tenant.OrgFrom(ctx), approvalID, string(status), decidedBy, note, now)
	a, err := scanApproval(row)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("approval %s not found or already decided", approvalID)
		}
		return nil, err
	}
	return a, nil
}

func (p *PGStore) AppendEvent(ctx context.Context, sessionID, eventType string, payload map[string]any) (StreamEvent, error) {
	raw, _ := json.Marshal(payload)
	var ev StreamEvent
	ev.SessionID = sessionID
	ev.Type = eventType
	ev.Payload = payload
	err := p.Pool.QueryRow(ctx, `
INSERT INTO agent.event (org_id, session_id, event_type, payload_json)
VALUES ($1, $2, $3, $4::jsonb)
RETURNING event_id, created_at`, tenant.OrgFrom(ctx), sessionID, eventType, string(raw)).Scan(&ev.EventID, &ev.CreatedAt)
	return ev, err
}

func (p *PGStore) ListEventsAfter(ctx context.Context, sessionID string, afterEventID int64) ([]StreamEvent, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT event_id, session_id, event_type, payload_json, created_at
FROM agent.event WHERE org_id = $1 AND session_id = $2 AND event_id > $3 ORDER BY event_id ASC`, tenant.OrgFrom(ctx), sessionID, afterEventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StreamEvent
	for rows.Next() {
		var ev StreamEvent
		var raw []byte
		if err := rows.Scan(&ev.EventID, &ev.SessionID, &ev.Type, &raw, &ev.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &ev.Payload)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (p *PGStore) PutSpill(ctx context.Context, sp *ToolSpill) error {
	if sp.CreatedAt.IsZero() {
		sp.CreatedAt = time.Now().UTC()
	}
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.tool_spill (org_id, spill_id, session_id, tool_name, content, byte_length, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (spill_id) DO NOTHING`,
		tenant.OrgFrom(ctx), sp.SpillID, sp.SessionID, sp.ToolName, sp.Content, sp.ByteLength, sp.CreatedAt)
	return err
}

func (p *PGStore) GetSpill(ctx context.Context, spillID string) (*ToolSpill, error) {
	var sp ToolSpill
	err := p.Pool.QueryRow(ctx, `
SELECT spill_id, session_id, tool_name, content, byte_length, created_at
FROM agent.tool_spill WHERE org_id = $1 AND spill_id = $2`, tenant.OrgFrom(ctx), spillID).Scan(
		&sp.SpillID, &sp.SessionID, &sp.ToolName, &sp.Content, &sp.ByteLength, &sp.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &sp, nil
}

func (p *PGStore) UpsertMemory(ctx context.Context, m MemoryEntry) error {
	if m.Scope == "" {
		m.Scope = "user"
	}
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.memory (org_id, user_id, ontology, scope, key, content, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,now())
ON CONFLICT (org_id, user_id, ontology, scope, key) DO UPDATE SET content = EXCLUDED.content, updated_at = now()`,
		tenant.OrgFrom(ctx), m.UserID, m.Ontology, m.Scope, m.Key, m.Content)
	return err
}

func (p *PGStore) ListMemory(ctx context.Context, userID, ontology string) ([]MemoryEntry, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT user_id, ontology, scope, key, content, updated_at
FROM agent.memory WHERE org_id = $1 AND user_id = $2 AND ($3 = '' OR ontology = $3) ORDER BY key ASC`, tenant.OrgFrom(ctx), userID, ontology)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryEntry
	for rows.Next() {
		var m MemoryEntry
		if err := rows.Scan(&m.UserID, &m.Ontology, &m.Scope, &m.Key, &m.Content, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (p *PGStore) DeleteMemory(ctx context.Context, userID, ontology, scope, key string) error {
	if scope == "" {
		scope = "user"
	}
	_, err := p.Pool.Exec(ctx, `
DELETE FROM agent.memory WHERE org_id=$1 AND user_id=$2 AND ontology=$3 AND scope=$4 AND key=$5`,
		tenant.OrgFrom(ctx), userID, ontology, scope, key)
	return err
}
