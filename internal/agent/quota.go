package agent

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// QuotaScopeKind classifies the dimension to which an AI token/cost quota policy applies.
type QuotaScopeKind string

const (
	QuotaScopeOrg           QuotaScopeKind = "ORG"
	QuotaScopeUser          QuotaScopeKind = "USER"
	QuotaScopeLogicFunction QuotaScopeKind = "LOGIC_FUNCTION"
)

func (k QuotaScopeKind) Valid() bool {
	switch k {
	case QuotaScopeOrg, QuotaScopeUser, QuotaScopeLogicFunction:
		return true
	}
	return false
}

// UsageSourceKind classifies which runtime surface produced an AI usage ledger record.
type UsageSourceKind string

const (
	UsageSourceSession UsageSourceKind = "AGENT_SESSION"
	UsageSourceLogic   UsageSourceKind = "AIP_LOGIC"
	UsageSourceEval    UsageSourceKind = "EVAL_RUN"
)

// QuotaPolicy sets optional daily/monthly token and CNY cost caps for an org, user, or AIP Logic function.
type QuotaPolicy struct {
	ID                  string         `json:"id"`
	OrgID               string         `json:"orgId"`
	ScopeKind           QuotaScopeKind `json:"scopeKind"`
	ScopeID             string         `json:"scopeId"`
	DailyTokenLimit     int64          `json:"dailyTokenLimit"`
	MonthlyTokenLimit   int64          `json:"monthlyTokenLimit"`
	DailyCostLimitCNY   float64        `json:"dailyCostLimitCny"`
	MonthlyCostLimitCNY float64        `json:"monthlyCostLimitCny"`
	Enabled             bool           `json:"enabled"`
	UpdatedAt           time.Time      `json:"updatedAt"`
}

// UsageRecord captures one LLM invocation in agent.usage_ledger.
type UsageRecord struct {
	ID              int64           `json:"id"`
	OrgID           string          `json:"orgId"`
	ActorID         string          `json:"actorId"`
	Ontology        string          `json:"ontology,omitempty"`
	SourceKind      UsageSourceKind `json:"sourceKind"`
	LogicFunction   string          `json:"logicFunction,omitempty"`
	SessionID       string          `json:"sessionId,omitempty"`
	Provider        string          `json:"provider"`
	Model           string          `json:"model"`
	ProviderMode    string          `json:"providerMode"` // live | replay
	InputTokens     int64           `json:"inputTokens"`
	OutputTokens    int64           `json:"outputTokens"`
	CacheReadTokens int64           `json:"cacheReadTokens"`
	CostCNY         float64         `json:"costCny"`
	LatencyMS       int             `json:"latencyMs"`
	CreatedAt       time.Time       `json:"createdAt"`
}

// UsageBucket aggregates token & cost consumption for a single actor or logic function.
type UsageBucket struct {
	Key          string  `json:"key"`
	Calls        int64   `json:"calls"`
	TotalTokens  int64   `json:"totalTokens"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	CostCNY      float64 `json:"costCny"`
}

// UsageSummary summarizes AI token & cost consumption over a rolling time window.
type UsageSummary struct {
	OrgID        string        `json:"orgId"`
	WindowDays   int           `json:"windowDays"`
	TotalCalls   int64         `json:"totalCalls"`
	TotalTokens  int64         `json:"totalTokens"`
	TotalCostCNY float64       `json:"totalCostCny"`
	ByActor      []UsageBucket `json:"byActor"`
	ByFunction   []UsageBucket `json:"byFunction"`
	Recent       []UsageRecord `json:"recent"`
}

// QuotaExceededError signals HTTP 429 AI_QUOTA_EXCEEDED when any enabled quota policy is breached.
type QuotaExceededError struct {
	ScopeKind   QuotaScopeKind `json:"scopeKind"`
	ScopeID     string         `json:"scopeId"`
	Window      string         `json:"window"` // daily | monthly
	Metric      string         `json:"metric"` // tokens | cost_cny
	Used        float64        `json:"used"`
	Limit       float64        `json:"limit"`
	PolicyID    string         `json:"policyId"`
	Description string         `json:"message"`
}

func (e *QuotaExceededError) Error() string {
	if e.Description != "" {
		return e.Description
	}
	return fmt.Sprintf("AI quota exceeded for %s %q (%s %s: used %.4g >= limit %.4g)",
		e.ScopeKind, e.ScopeID, e.Window, e.Metric, e.Used, e.Limit)
}

func (e *QuotaExceededError) HTTPStatus() int { return http.StatusTooManyRequests }

// QuotaStore persists quota policies and AI usage ledger entries.
type QuotaStore interface {
	UpsertPolicy(ctx context.Context, p QuotaPolicy) (*QuotaPolicy, error)
	ListPolicies(ctx context.Context) ([]QuotaPolicy, error)
	DeletePolicy(ctx context.Context, id string) error
	RecordUsage(ctx context.Context, r UsageRecord) error
	CheckQuota(ctx context.Context, actorID, ontology, logicFunction string) error
	SummarizeUsage(ctx context.Context, windowDays, recentLimit int) (*UsageSummary, error)
}

func policyMatchesScope(p QuotaPolicy, orgID, actorID, ontology, logicFn string) bool {
	if !p.Enabled {
		return false
	}
	switch p.ScopeKind {
	case QuotaScopeOrg:
		return p.ScopeID == "*" || p.ScopeID == orgID
	case QuotaScopeUser:
		return actorID != "" && (p.ScopeID == "*" || p.ScopeID == actorID)
	case QuotaScopeLogicFunction:
		if logicFn == "" {
			return false
		}
		if p.ScopeID == "*" || p.ScopeID == logicFn {
			return true
		}
		if ontology != "" && p.ScopeID == ontology+":"+logicFn {
			return true
		}
		return false
	}
	return false
}

func utcDayStart(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func utcMonthStart(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func evaluateQuotaWindow(p QuotaPolicy, window string, usedTokens int64, usedCost float64, tokLimit int64, costLimit float64) *QuotaExceededError {
	if tokLimit > 0 && usedTokens >= tokLimit {
		return &QuotaExceededError{
			ScopeKind:   p.ScopeKind,
			ScopeID:     p.ScopeID,
			Window:      window,
			Metric:      "tokens",
			Used:        float64(usedTokens),
			Limit:       float64(tokLimit),
			PolicyID:    p.ID,
			Description: fmt.Sprintf("AI %s token quota exceeded for %s %q: used %d >= limit %d", window, p.ScopeKind, p.ScopeID, usedTokens, tokLimit),
		}
	}
	if costLimit > 0 && usedCost >= costLimit {
		return &QuotaExceededError{
			ScopeKind:   p.ScopeKind,
			ScopeID:     p.ScopeID,
			Window:      window,
			Metric:      "cost_cny",
			Used:        usedCost,
			Limit:       costLimit,
			PolicyID:    p.ID,
			Description: fmt.Sprintf("AI %s cost quota exceeded for %s %q: used %.4f CNY >= limit %.4f CNY", window, p.ScopeKind, p.ScopeID, usedCost, costLimit),
		}
	}
	return nil
}

// ---------- In-Memory QuotaStore ----------

type MemoryQuotaStore struct {
	mu       sync.RWMutex
	policies map[string]QuotaPolicy // key: orgID|scopeKind|scopeID
	ledger   []UsageRecord
	nextID   int64
}

func NewMemoryQuotaStore() *MemoryQuotaStore {
	return &MemoryQuotaStore{policies: map[string]QuotaPolicy{}}
}

func (m *MemoryQuotaStore) UpsertPolicy(ctx context.Context, p QuotaPolicy) (*QuotaPolicy, error) {
	if !p.ScopeKind.Valid() {
		return nil, fmt.Errorf("invalid scopeKind %q", p.ScopeKind)
	}
	p.ScopeID = strings.TrimSpace(p.ScopeID)
	if p.ScopeID == "" {
		return nil, fmt.Errorf("scopeId is required")
	}
	orgID := tenant.OrgFrom(ctx)
	p.OrgID = orgID
	key := orgID + "|" + string(p.ScopeKind) + "|" + p.ScopeID

	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.policies[key]; ok {
		if p.ID == "" {
			p.ID = existing.ID
		}
	} else if p.ID == "" {
		p.ID = "qp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	p.UpdatedAt = time.Now().UTC()
	m.policies[key] = p
	cp := p
	return &cp, nil
}

func (m *MemoryQuotaStore) ListPolicies(ctx context.Context) ([]QuotaPolicy, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []QuotaPolicy
	for _, p := range m.policies {
		if p.OrgID == orgID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ScopeKind != out[j].ScopeKind {
			return out[i].ScopeKind < out[j].ScopeKind
		}
		return out[i].ScopeID < out[j].ScopeID
	})
	return out, nil
}

func (m *MemoryQuotaStore) DeletePolicy(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, p := range m.policies {
		if p.OrgID == orgID && p.ID == id {
			delete(m.policies, k)
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryQuotaStore) RecordUsage(ctx context.Context, r UsageRecord) error {
	orgID := tenant.OrgFrom(ctx)
	if r.OrgID == "" {
		r.OrgID = orgID
	}
	if r.ProviderMode == "" {
		r.ProviderMode = "live"
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	r.ID = m.nextID
	m.ledger = append(m.ledger, r)
	return nil
}

func (m *MemoryQuotaStore) CheckQuota(ctx context.Context, actorID, ontology, logicFunction string) error {
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	dayStart := utcDayStart(now)
	monthStart := utcMonthStart(now)

	m.mu.RLock()
	defer m.mu.RUnlock()

	for _, p := range m.policies {
		if p.OrgID != orgID || !policyMatchesScope(p, orgID, actorID, ontology, logicFunction) {
			continue
		}
		var dayTok, monthTok int64
		var dayCost, monthCost float64
		for _, r := range m.ledger {
			if r.OrgID != orgID || r.CreatedAt.Before(monthStart) {
				continue
			}
			switch p.ScopeKind {
			case QuotaScopeUser:
				if r.ActorID != actorID {
					continue
				}
			case QuotaScopeLogicFunction:
				if r.LogicFunction != logicFunction {
					continue
				}
				if ontology != "" && r.Ontology != "" && r.Ontology != ontology {
					continue
				}
			}
			tok := r.InputTokens + r.OutputTokens
			monthTok += tok
			monthCost += r.CostCNY
			if !r.CreatedAt.Before(dayStart) {
				dayTok += tok
				dayCost += r.CostCNY
			}
		}
		if err := evaluateQuotaWindow(p, "daily", dayTok, dayCost, p.DailyTokenLimit, p.DailyCostLimitCNY); err != nil {
			return err
		}
		if err := evaluateQuotaWindow(p, "monthly", monthTok, monthCost, p.MonthlyTokenLimit, p.MonthlyCostLimitCNY); err != nil {
			return err
		}
	}
	return nil
}

func (m *MemoryQuotaStore) SummarizeUsage(ctx context.Context, windowDays, recentLimit int) (*UsageSummary, error) {
	if windowDays <= 0 {
		windowDays = 30
	}
	if recentLimit <= 0 {
		recentLimit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	since := time.Now().UTC().AddDate(0, 0, -windowDays)

	m.mu.RLock()
	defer m.mu.RUnlock()
	sum := &UsageSummary{OrgID: orgID, WindowDays: windowDays, ByActor: []UsageBucket{}, ByFunction: []UsageBucket{}, Recent: []UsageRecord{}}
	actors := map[string]*UsageBucket{}
	fns := map[string]*UsageBucket{}
	var matching []UsageRecord
	for _, r := range m.ledger {
		if r.OrgID != orgID || r.CreatedAt.Before(since) {
			continue
		}
		matching = append(matching, r)
		tok := r.InputTokens + r.OutputTokens
		sum.TotalCalls++
		sum.TotalTokens += tok
		sum.TotalCostCNY += r.CostCNY

		ab := actors[r.ActorID]
		if ab == nil {
			ab = &UsageBucket{Key: r.ActorID}
			actors[r.ActorID] = ab
		}
		ab.Calls++
		ab.InputTokens += r.InputTokens
		ab.OutputTokens += r.OutputTokens
		ab.TotalTokens += tok
		ab.CostCNY += r.CostCNY

		if r.LogicFunction != "" {
			fk := r.LogicFunction
			if r.Ontology != "" {
				fk = r.Ontology + ":" + r.LogicFunction
			}
			fb := fns[fk]
			if fb == nil {
				fb = &UsageBucket{Key: fk}
				fns[fk] = fb
			}
			fb.Calls++
			fb.InputTokens += r.InputTokens
			fb.OutputTokens += r.OutputTokens
			fb.TotalTokens += tok
			fb.CostCNY += r.CostCNY
		}
	}
	for _, b := range actors {
		sum.ByActor = append(sum.ByActor, *b)
	}
	for _, b := range fns {
		sum.ByFunction = append(sum.ByFunction, *b)
	}
	sort.Slice(sum.ByActor, func(i, j int) bool { return sum.ByActor[i].TotalTokens > sum.ByActor[j].TotalTokens })
	sort.Slice(sum.ByFunction, func(i, j int) bool { return sum.ByFunction[i].TotalTokens > sum.ByFunction[j].TotalTokens })
	sort.Slice(matching, func(i, j int) bool { return matching[i].ID > matching[j].ID })
	if len(matching) > recentLimit {
		matching = matching[:recentLimit]
	}
	sum.Recent = matching
	return sum, nil
}

// ---------- PostgreSQL QuotaStore (migrations/000022_ai_logic_evals_and_quotas) ----------

type PGQuotaStore struct {
	Pool *pgxpool.Pool
}

func NewPGQuotaStore(pool *pgxpool.Pool) *PGQuotaStore {
	return &PGQuotaStore{Pool: pool}
}

func (s *PGQuotaStore) UpsertPolicy(ctx context.Context, p QuotaPolicy) (*QuotaPolicy, error) {
	if !p.ScopeKind.Valid() {
		return nil, fmt.Errorf("invalid scopeKind %q", p.ScopeKind)
	}
	p.ScopeID = strings.TrimSpace(p.ScopeID)
	if p.ScopeID == "" {
		return nil, fmt.Errorf("scopeId is required")
	}
	if p.ID == "" {
		p.ID = "qp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	orgID := tenant.OrgFrom(ctx)
	var out QuotaPolicy
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
INSERT INTO agent.quota_policy (
  id, org_id, scope_kind, scope_id,
  daily_token_limit, monthly_token_limit,
  daily_cost_limit_cny, monthly_cost_limit_cny,
  enabled, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
ON CONFLICT (org_id, scope_kind, scope_id) DO UPDATE SET
  daily_token_limit = EXCLUDED.daily_token_limit,
  monthly_token_limit = EXCLUDED.monthly_token_limit,
  daily_cost_limit_cny = EXCLUDED.daily_cost_limit_cny,
  monthly_cost_limit_cny = EXCLUDED.monthly_cost_limit_cny,
  enabled = EXCLUDED.enabled,
  updated_at = now()
RETURNING id, org_id, scope_kind, scope_id, daily_token_limit, monthly_token_limit, daily_cost_limit_cny, monthly_cost_limit_cny, enabled, updated_at`,
			p.ID, orgID, string(p.ScopeKind), p.ScopeID,
			p.DailyTokenLimit, p.MonthlyTokenLimit,
			p.DailyCostLimitCNY, p.MonthlyCostLimitCNY,
			p.Enabled,
		).Scan(
			&out.ID, &out.OrgID, &out.ScopeKind, &out.ScopeID,
			&out.DailyTokenLimit, &out.MonthlyTokenLimit,
			&out.DailyCostLimitCNY, &out.MonthlyCostLimitCNY,
			&out.Enabled, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGQuotaStore) ListPolicies(ctx context.Context) ([]QuotaPolicy, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []QuotaPolicy
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, scope_kind, scope_id, daily_token_limit, monthly_token_limit, daily_cost_limit_cny, monthly_cost_limit_cny, enabled, updated_at
FROM agent.quota_policy
WHERE org_id = $1
ORDER BY scope_kind, scope_id`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p QuotaPolicy
			if err := rows.Scan(&p.ID, &p.OrgID, &p.ScopeKind, &p.ScopeID,
				&p.DailyTokenLimit, &p.MonthlyTokenLimit,
				&p.DailyCostLimitCNY, &p.MonthlyCostLimitCNY,
				&p.Enabled, &p.UpdatedAt); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if out == nil {
		out = []QuotaPolicy{}
	}
	return out, err
}

func (s *PGQuotaStore) DeletePolicy(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM agent.quota_policy WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGQuotaStore) RecordUsage(ctx context.Context, r UsageRecord) error {
	orgID := tenant.OrgFrom(ctx)
	if r.ProviderMode == "" {
		r.ProviderMode = "live"
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO agent.usage_ledger (
  org_id, actor_id, ontology, source_kind, logic_function, session_id,
  provider, model, provider_mode, input_tokens, output_tokens, cache_read_tokens,
  cost_cny, latency_ms
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			orgID, r.ActorID, r.Ontology, string(r.SourceKind), r.LogicFunction, r.SessionID,
			r.Provider, r.Model, r.ProviderMode, r.InputTokens, r.OutputTokens, r.CacheReadTokens,
			r.CostCNY, r.LatencyMS,
		)
		return err
	})
}

func (s *PGQuotaStore) CheckQuota(ctx context.Context, actorID, ontology, logicFunction string) error {
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	dayStart := utcDayStart(now)
	monthStart := utcMonthStart(now)

	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, scope_kind, scope_id, daily_token_limit, monthly_token_limit, daily_cost_limit_cny, monthly_cost_limit_cny, enabled, updated_at
FROM agent.quota_policy
WHERE org_id = $1 AND enabled = true`, orgID)
		if err != nil {
			return err
		}
		var policies []QuotaPolicy
		for rows.Next() {
			var p QuotaPolicy
			if err := rows.Scan(&p.ID, &p.OrgID, &p.ScopeKind, &p.ScopeID,
				&p.DailyTokenLimit, &p.MonthlyTokenLimit,
				&p.DailyCostLimitCNY, &p.MonthlyCostLimitCNY,
				&p.Enabled, &p.UpdatedAt); err != nil {
				rows.Close()
				return err
			}
			if policyMatchesScope(p, orgID, actorID, ontology, logicFunction) {
				policies = append(policies, p)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, p := range policies {
			var dayTok, monthTok int64
			var dayCost, monthCost float64
			var q string
			var args []any
			switch p.ScopeKind {
			case QuotaScopeOrg:
				q = `SELECT
  COALESCE(SUM(CASE WHEN created_at >= $2 THEN input_tokens + output_tokens ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN created_at >= $2 THEN cost_cny ELSE 0 END), 0),
  COALESCE(SUM(input_tokens + output_tokens), 0),
  COALESCE(SUM(cost_cny), 0)
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $3`
				args = []any{orgID, dayStart, monthStart}
			case QuotaScopeUser:
				q = `SELECT
  COALESCE(SUM(CASE WHEN created_at >= $2 THEN input_tokens + output_tokens ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN created_at >= $2 THEN cost_cny ELSE 0 END), 0),
  COALESCE(SUM(input_tokens + output_tokens), 0),
  COALESCE(SUM(cost_cny), 0)
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $3 AND actor_id = $4`
				args = []any{orgID, dayStart, monthStart, actorID}
			case QuotaScopeLogicFunction:
				q = `SELECT
  COALESCE(SUM(CASE WHEN created_at >= $2 THEN input_tokens + output_tokens ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN created_at >= $2 THEN cost_cny ELSE 0 END), 0),
  COALESCE(SUM(input_tokens + output_tokens), 0),
  COALESCE(SUM(cost_cny), 0)
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $3 AND logic_function = $4 AND ($5 = '' OR ontology = $5)`
				args = []any{orgID, dayStart, monthStart, logicFunction, ontology}
			}
			if err := tx.QueryRow(ctx, q, args...).Scan(&dayTok, &dayCost, &monthTok, &monthCost); err != nil {
				return err
			}
			if qerr := evaluateQuotaWindow(p, "daily", dayTok, dayCost, p.DailyTokenLimit, p.DailyCostLimitCNY); qerr != nil {
				return qerr
			}
			if qerr := evaluateQuotaWindow(p, "monthly", monthTok, monthCost, p.MonthlyTokenLimit, p.MonthlyCostLimitCNY); qerr != nil {
				return qerr
			}
		}
		return checkAIFinOpsBudgetTx(ctx, tx, orgID, ontology, logicFunction, now)
	})
}

// CheckFinOpsBudget enforces enabled HARD_CAP AI_COST_CNY rows in ops.finops_budget for an agent session or logic function.
func (s *PGQuotaStore) CheckFinOpsBudget(ctx context.Context, ontology, agentType string) error {
	if s == nil || s.Pool == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		return checkAIFinOpsBudgetTx(ctx, tx, orgID, ontology, agentType, now)
	})
}

func checkAIFinOpsBudgetTx(ctx context.Context, tx pgx.Tx, orgID, ontology, agentOrFunc string, now time.Time) error {
	dayStart := utcDayStart(now)
	monthStart := utcMonthStart(now)
	rows, err := tx.Query(ctx, `
SELECT id, name, scope_kind, scope_id, period, limit_value, override_limit_value, override_expires_at
FROM ops.finops_budget
WHERE org_id = $1
  AND enabled = true
  AND enforcement_mode = 'HARD_CAP'
  AND metric = 'AI_COST_CNY'
  AND (
    scope_kind = 'ORGANIZATION'
    OR (scope_kind = 'ONTOLOGY' AND (scope_id = '*' OR scope_id = $2))
    OR (scope_kind = 'AGENT_TYPE' AND (scope_id = '*' OR ($3 <> '' AND scope_id = $3)))
  )`, orgID, ontology, agentOrFunc)
	if err != nil {
		// Gracefully skip if ops.finops_budget is absent in isolated unit DBs.
		if strings.Contains(err.Error(), "does not exist") {
			return nil
		}
		return err
	}
	type budgetRow struct {
		id, name, scopeKind, scopeID, period string
		limitVal                             float64
		ovLimit                              *float64
		ovExp                                *time.Time
	}
	var budgets []budgetRow
	for rows.Next() {
		var b budgetRow
		if serr := rows.Scan(&b.id, &b.name, &b.scopeKind, &b.scopeID, &b.period, &b.limitVal, &b.ovLimit, &b.ovExp); serr != nil {
			rows.Close()
			return serr
		}
		budgets = append(budgets, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, b := range budgets {
		effLimit := b.limitVal
		if b.ovLimit != nil && *b.ovLimit > 0 && b.ovExp != nil && b.ovExp.After(now) {
			effLimit = *b.ovLimit
		}
		since := dayStart
		if b.period == "MONTHLY" {
			since = monthStart
		}
		scopeID := strings.TrimSpace(b.scopeID)
		if scopeID == "*" {
			scopeID = ""
		}
		var used float64
		switch b.scopeKind {
		case "ORGANIZATION":
			if qerr := tx.QueryRow(ctx, `SELECT COALESCE(SUM(cost_cny), 0)::double precision FROM agent.usage_ledger WHERE org_id = $1 AND created_at >= $2`, orgID, since).Scan(&used); qerr != nil {
				return qerr
			}
		case "ONTOLOGY":
			if qerr := tx.QueryRow(ctx, `SELECT COALESCE(SUM(cost_cny), 0)::double precision FROM agent.usage_ledger WHERE org_id = $1 AND created_at >= $2 AND ($3 = '' OR ontology = $3)`, orgID, since, scopeID).Scan(&used); qerr != nil {
				return qerr
			}
		case "AGENT_TYPE":
			if qerr := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(ul.cost_cny), 0)::double precision
FROM agent.usage_ledger ul
LEFT JOIN agent.session s ON s.org_id = ul.org_id AND s.session_id = ul.session_id
WHERE ul.org_id = $1 AND ul.created_at >= $2
  AND ($3 = '' OR ul.logic_function = $3 OR COALESCE(s.agent_type, '') = $3)`, orgID, since, scopeID).Scan(&used); qerr != nil {
				return qerr
			}
		}
		if effLimit > 0 && used >= effLimit {
			return &LogicError{
				Status:  http.StatusTooManyRequests,
				Code:    "FINOPS_BUDGET_EXCEEDED",
				Message: fmt.Sprintf("FinOps HARD_CAP budget %q (%s AI_COST_CNY) exceeded: used %.4g >= limit %.4g", b.name, b.period, used, effLimit),
				Details: map[string]any{
					"budgetId":   b.id,
					"budgetName": b.name,
					"scopeKind":  b.scopeKind,
					"scopeId":    b.scopeID,
					"period":     b.period,
					"metric":     "AI_COST_CNY",
					"used":       used,
					"limit":      effLimit,
				},
			}
		}
	}
	return nil
}

func (s *PGQuotaStore) SummarizeUsage(ctx context.Context, windowDays, recentLimit int) (*UsageSummary, error) {
	if windowDays <= 0 {
		windowDays = 30
	}
	if recentLimit <= 0 {
		recentLimit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	since := time.Now().UTC().AddDate(0, 0, -windowDays)
	sum := &UsageSummary{
		OrgID:      orgID,
		WindowDays: windowDays,
		ByActor:    []UsageBucket{},
		ByFunction: []UsageBucket{},
		Recent:     []UsageRecord{},
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
SELECT COUNT(*), COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_cny), 0)
FROM agent.usage_ledger WHERE org_id = $1 AND created_at >= $2`, orgID, since).
			Scan(&sum.TotalCalls, &sum.TotalTokens, &sum.TotalCostCNY); err != nil {
			return err
		}

		arows, err := tx.Query(ctx, `
SELECT actor_id, COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
       COALESCE(SUM(input_tokens+output_tokens),0), COALESCE(SUM(cost_cny),0)
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $2
GROUP BY actor_id
ORDER BY 5 DESC LIMIT 20`, orgID, since)
		if err != nil {
			return err
		}
		for arows.Next() {
			var b UsageBucket
			if err := arows.Scan(&b.Key, &b.Calls, &b.InputTokens, &b.OutputTokens, &b.TotalTokens, &b.CostCNY); err != nil {
				arows.Close()
				return err
			}
			sum.ByActor = append(sum.ByActor, b)
		}
		arows.Close()

		frows, err := tx.Query(ctx, `
SELECT CASE WHEN ontology <> '' THEN ontology || ':' || logic_function ELSE logic_function END,
       COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
       COALESCE(SUM(input_tokens+output_tokens),0), COALESCE(SUM(cost_cny),0)
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $2 AND logic_function <> ''
GROUP BY 1
ORDER BY 5 DESC LIMIT 20`, orgID, since)
		if err != nil {
			return err
		}
		for frows.Next() {
			var b UsageBucket
			if err := frows.Scan(&b.Key, &b.Calls, &b.InputTokens, &b.OutputTokens, &b.TotalTokens, &b.CostCNY); err != nil {
				frows.Close()
				return err
			}
			sum.ByFunction = append(sum.ByFunction, b)
		}
		frows.Close()

		rrows, err := tx.Query(ctx, `
SELECT id, org_id, actor_id, ontology, source_kind, logic_function, session_id,
       provider, model, provider_mode, input_tokens, output_tokens, cache_read_tokens,
       cost_cny, latency_ms, created_at
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $2
ORDER BY id DESC LIMIT $3`, orgID, since, recentLimit)
		if err != nil {
			return err
		}
		defer rrows.Close()
		for rrows.Next() {
			var rec UsageRecord
			if err := rrows.Scan(&rec.ID, &rec.OrgID, &rec.ActorID, &rec.Ontology, &rec.SourceKind, &rec.LogicFunction,
				&rec.SessionID, &rec.Provider, &rec.Model, &rec.ProviderMode, &rec.InputTokens, &rec.OutputTokens,
				&rec.CacheReadTokens, &rec.CostCNY, &rec.LatencyMS, &rec.CreatedAt); err != nil {
				return err
			}
			sum.Recent = append(sum.Recent, rec)
		}
		return rrows.Err()
	})
	return sum, err
}
