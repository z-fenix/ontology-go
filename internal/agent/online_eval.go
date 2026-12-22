package agent

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// OnlineEvalPolicy configures asynchronous live-traffic sampling, daily budget guardrails,
// and sliding-window quality alert thresholds for an AIP_LOGIC function or versioned AGENT_TYPE.
type OnlineEvalPolicy struct {
	ID               string              `json:"id"`
	OrgID            string              `json:"orgId"`
	Ontology         string              `json:"ontology"`
	Name             string              `json:"name"`
	TargetKind       string              `json:"targetKind"` // AIP_LOGIC | AGENT_TYPE
	TargetName       string              `json:"targetName"`
	Enabled          bool                `json:"enabled"`
	SampleRate       float64             `json:"sampleRate"`      // 0..1
	DailyMaxSamples  int                 `json:"dailyMaxSamples"` // hard daily run cap
	DailyMaxCostCNY  float64             `json:"dailyMaxCostCny"` // hard daily CNY spend cap
	JudgeProvider    string              `json:"judgeProvider,omitempty"`
	JudgeModel       string              `json:"judgeModel,omitempty"`
	ProviderMode     string              `json:"providerMode"` // live (default) | replay
	Criteria         []LLMJudgeCriterion `json:"criteria"`
	MinScore         float64             `json:"minScore"`
	AlertWindowSize  int                 `json:"alertWindowSize"`
	AlertMinAvgScore float64             `json:"alertMinAvgScore"`
	CreatedBy        string              `json:"createdBy,omitempty"`
	CreatedAt        time.Time           `json:"createdAt"`
	UpdatedAt        time.Time           `json:"updatedAt"`
}

// OnlineEvalResult persists one asynchronously judged live production sample.
type OnlineEvalResult struct {
	ID             string                `json:"id"`
	OrgID          string                `json:"orgId"`
	PolicyID       string                `json:"policyId"`
	Ontology       string                `json:"ontology"`
	TargetKind     string                `json:"targetKind"`
	TargetName     string                `json:"targetName"`
	SourceID       string                `json:"sourceId,omitempty"`
	ActorID        string                `json:"actorId,omitempty"`
	JudgeModel     string                `json:"judgeModel,omitempty"`
	ProviderMode   string                `json:"providerMode"`
	Score          float64               `json:"score"`
	Passed         bool                  `json:"passed"`
	CriteriaScores []JudgeCriterionScore `json:"criteriaScores,omitempty"`
	Rationale      string                `json:"rationale,omitempty"`
	InputExcerpt   string                `json:"inputExcerpt,omitempty"`
	OutputExcerpt  string                `json:"outputExcerpt,omitempty"`
	JudgeTokens    int64                 `json:"judgeTokens"`
	JudgeCostCNY   float64               `json:"judgeCostCny"`
	LatencyMS      int                   `json:"latencyMs"`
	ErrorMessage   string                `json:"errorMessage,omitempty"`
	CreatedAt      time.Time             `json:"createdAt"`
}

// OnlineEvalSample carries one candidate live interaction eligible for asynchronous online evaluation.
type OnlineEvalSample struct {
	Ontology      string
	TargetKind    string // AIP_LOGIC | AGENT_TYPE
	TargetName    string
	SourceID      string
	InputPayload  any
	OutputPayload any
	ToolTrace     []LogicToolTrace
	ReplayFixture *LLMJudgeReplayFixture // optional explicit fixture when policy.ProviderMode == replay
}

// OnlineEvalResultFilter filters queried online evaluation records.
type OnlineEvalResultFilter struct {
	Ontology   string
	PolicyID   string
	TargetKind string
	TargetName string
	OnlyFailed bool
	Limit      int
}

// OnlineEvalSummary aggregates quality KPIs over recent online evaluation samples.
type OnlineEvalSummary struct {
	TotalSamples   int     `json:"totalSamples"`
	PassedSamples  int     `json:"passedSamples"`
	PassRate       float64 `json:"passRate"`
	AvgScore       float64 `json:"avgScore"`
	TotalCostCNY   float64 `json:"totalCostCny"`
	AlertTriggered bool    `json:"alertTriggered"`
}

// OnlineEvalStore persists OnlineEvalPolicies and OnlineEvalResults with strict tenant RLS.
type OnlineEvalStore interface {
	ListOnlinePolicies(ctx context.Context, ontology string) ([]OnlineEvalPolicy, error)
	GetOnlinePolicy(ctx context.Context, id string) (*OnlineEvalPolicy, error)
	UpsertOnlinePolicy(ctx context.Context, p OnlineEvalPolicy) (*OnlineEvalPolicy, error)
	DeleteOnlinePolicy(ctx context.Context, id string) error

	RecordOnlineResult(ctx context.Context, r OnlineEvalResult) error
	ListOnlineResults(ctx context.Context, f OnlineEvalResultFilter) ([]OnlineEvalResult, error)
	DailyOnlineStats(ctx context.Context, policyID string, since time.Time) (count int, costCNY float64, err error)
}

func normalizeOnlinePolicy(p *OnlineEvalPolicy) error {
	p.Name = strings.TrimSpace(p.Name)
	p.Ontology = strings.TrimSpace(p.Ontology)
	p.TargetKind = strings.ToUpper(strings.TrimSpace(p.TargetKind))
	p.TargetName = strings.TrimSpace(p.TargetName)
	if p.Name == "" || p.Ontology == "" || p.TargetName == "" {
		return errors.New("online eval policy requires name, ontology, and targetName")
	}
	if p.TargetKind != "AIP_LOGIC" && p.TargetKind != "AGENT_TYPE" {
		return fmt.Errorf("targetKind must be AIP_LOGIC or AGENT_TYPE; got %q", p.TargetKind)
	}
	if p.SampleRate < 0 || p.SampleRate > 1 {
		return fmt.Errorf("sampleRate must be between 0 and 1; got %v", p.SampleRate)
	}
	if p.DailyMaxSamples < 0 || p.DailyMaxCostCNY < 0 {
		return errors.New("dailyMaxSamples and dailyMaxCostCny must be >= 0")
	}
	if p.DailyMaxSamples == 0 {
		p.DailyMaxSamples = 100
	}
	if p.DailyMaxCostCNY == 0 {
		p.DailyMaxCostCNY = 10.0
	}
	p.ProviderMode = strings.ToLower(strings.TrimSpace(p.ProviderMode))
	if p.ProviderMode == "" {
		p.ProviderMode = ProviderModeLive
	}
	if p.ProviderMode != ProviderModeLive && p.ProviderMode != ProviderModeReplay {
		return fmt.Errorf("providerMode must be live or replay; got %q", p.ProviderMode)
	}
	if p.MinScore <= 0 || p.MinScore > 1 {
		p.MinScore = 0.75
	}
	if p.AlertWindowSize <= 0 {
		p.AlertWindowSize = 20
	}
	if p.AlertMinAvgScore <= 0 || p.AlertMinAvgScore > 1 {
		p.AlertMinAvgScore = 0.70
	}
	if len(p.Criteria) == 0 {
		p.Criteria = []LLMJudgeCriterion{
			{Name: "groundedness", Description: "Claims are grounded in retrieved ontology facts without hallucination.", Weight: 0.5},
			{Name: "helpfulness", Description: "Answer directly addresses the operational question clearly and safely.", Weight: 0.5},
		}
	}
	return nil
}

func cryptoUnitFloat() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}

// MaybeScheduleOnlineEval asynchronously samples live AIP Logic or AgentType executions
// under strict sampleRate + daily count + daily CNY cost guardrails without adding latency.
func (rt *Runtime) MaybeScheduleOnlineEval(ctx context.Context, caller Caller, sample OnlineEvalSample) {
	if rt.OnlineEvals == nil || sample.Ontology == "" || sample.TargetName == "" {
		return
	}
	orgID := tenant.OrgFrom(ctx)
	detached := tenant.WithOrg(context.Background(), orgID)
	go func() {
		runCtx, cancel := context.WithTimeout(detached, 45*time.Second)
		defer cancel()
		policies, err := rt.OnlineEvals.ListOnlinePolicies(runCtx, sample.Ontology)
		if err != nil {
			return
		}
		for _, pol := range policies {
			if !pol.Enabled || pol.TargetKind != sample.TargetKind || pol.TargetName != sample.TargetName {
				continue
			}
			if pol.SampleRate <= 0 {
				continue
			}
			if pol.SampleRate < 1.0 && cryptoUnitFloat() > pol.SampleRate {
				continue
			}
			_, _ = rt.evaluateOnlinePolicy(runCtx, caller, pol, sample)
		}
	}()
}

// ExecuteOnlinePolicyNow evaluates one sample synchronously against a specific OnlineEvalPolicy
// (enforcing daily sample/cost guardrails) for operator verification and testing.
func (rt *Runtime) ExecuteOnlinePolicyNow(ctx context.Context, caller Caller, policyID string, sample OnlineEvalSample) (*OnlineEvalResult, error) {
	if rt.OnlineEvals == nil {
		return nil, errors.New("online eval store is not configured")
	}
	pol, err := rt.OnlineEvals.GetOnlinePolicy(ctx, policyID)
	if err != nil {
		return nil, err
	}
	if err := caller.mayUse(pol.Ontology); err != nil {
		return nil, err
	}
	sample.Ontology = pol.Ontology
	sample.TargetKind = pol.TargetKind
	sample.TargetName = pol.TargetName
	return rt.evaluateOnlinePolicy(ctx, caller, *pol, sample)
}

func (rt *Runtime) evaluateOnlinePolicy(ctx context.Context, caller Caller, pol OnlineEvalPolicy, sample OnlineEvalSample) (*OnlineEvalResult, error) {
	dayStart := time.Now().UTC().Truncate(24 * time.Hour)
	dayCount, dayCost, err := rt.OnlineEvals.DailyOnlineStats(ctx, pol.ID, dayStart)
	if err == nil {
		if (pol.DailyMaxSamples > 0 && dayCount >= pol.DailyMaxSamples) ||
			(pol.DailyMaxCostCNY > 0 && dayCost >= pol.DailyMaxCostCNY) {
			metrics.CountAgentOnlineEvalSkipped(pol.Ontology, pol.TargetKind)
			return nil, fmt.Errorf("ONLINE_EVAL_BUDGET_CAP: policy %q reached daily limit (count=%d/%d, cost=%.4f/%.4f)",
				pol.Name, dayCount, pol.DailyMaxSamples, dayCost, pol.DailyMaxCostCNY)
		}
	}

	cfg := &LLMJudgeConfig{
		Provider:      pol.JudgeProvider,
		Model:         pol.JudgeModel,
		MinScore:      pol.MinScore,
		Criteria:      pol.Criteria,
		ReplayFixture: sample.ReplayFixture,
	}
	inBytes, _ := json.Marshal(sample.InputPayload)
	outBytes, _ := json.Marshal(sample.OutputPayload)

	rec := OnlineEvalResult{
		ID:            "oeval_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:         tenant.OrgFrom(ctx),
		PolicyID:      pol.ID,
		Ontology:      pol.Ontology,
		TargetKind:    pol.TargetKind,
		TargetName:    pol.TargetName,
		SourceID:      sample.SourceID,
		ActorID:       caller.ID,
		JudgeModel:    pol.JudgeModel,
		ProviderMode:  pol.ProviderMode,
		InputExcerpt:  truncateStr(string(inBytes), 400),
		OutputExcerpt: truncateStr(string(outBytes), 600),
		CreatedAt:     time.Now().UTC(),
	}

	outcome, jerr := rt.EvaluateWithLLMJudge(ctx, caller, pol.Ontology, pol.TargetKind, pol.TargetName,
		sample.InputPayload, sample.OutputPayload, sample.ToolTrace, cfg, pol.ProviderMode)
	if jerr != nil {
		rec.ErrorMessage = jerr.Error()
		rec.Passed = false
		metrics.ObserveAgentOnlineEval(pol.Ontology, pol.TargetKind, pol.TargetName, 0, false, jerr)
		_ = rt.OnlineEvals.RecordOnlineResult(ctx, rec)
		return &rec, jerr
	}

	rec.JudgeModel = outcome.Model
	rec.ProviderMode = outcome.ProviderMode
	rec.Score = outcome.Score
	rec.Passed = outcome.Passed
	rec.CriteriaScores = outcome.Criteria
	rec.Rationale = outcome.Rationale
	rec.JudgeTokens = outcome.InputTokens + outcome.OutputTokens
	rec.JudgeCostCNY = outcome.CostCNY
	rec.LatencyMS = outcome.LatencyMS

	metrics.ObserveAgentOnlineEval(pol.Ontology, pol.TargetKind, pol.TargetName, outcome.Score, outcome.Passed, nil)
	if err := rt.OnlineEvals.RecordOnlineResult(ctx, rec); err != nil {
		return &rec, err
	}
	return &rec, nil
}

// ComputeOnlineEvalSummary computes rolling pass-rate, average score, cost, and alert flag.
func ComputeOnlineEvalSummary(results []OnlineEvalResult, minAvgAlert float64) OnlineEvalSummary {
	sum := OnlineEvalSummary{TotalSamples: len(results)}
	if len(results) == 0 {
		return sum
	}
	var scoreTotal float64
	for _, r := range results {
		if r.Passed {
			sum.PassedSamples++
		}
		scoreTotal += r.Score
		sum.TotalCostCNY += r.JudgeCostCNY
	}
	sum.PassRate = round4(float64(sum.PassedSamples) / float64(len(results)))
	sum.AvgScore = round4(scoreTotal / float64(len(results)))
	sum.TotalCostCNY = round4(sum.TotalCostCNY)
	if minAvgAlert <= 0 {
		minAvgAlert = 0.70
	}
	if sum.TotalSamples >= 3 && sum.AvgScore < minAvgAlert {
		sum.AlertTriggered = true
	}
	return sum
}

// ---------- In-Memory OnlineEvalStore ----------

type MemoryOnlineEvalStore struct {
	mu       sync.RWMutex
	policies map[string]OnlineEvalPolicy
	results  []OnlineEvalResult
}

func NewMemoryOnlineEvalStore() *MemoryOnlineEvalStore {
	return &MemoryOnlineEvalStore{policies: map[string]OnlineEvalPolicy{}}
}

func (m *MemoryOnlineEvalStore) ListOnlinePolicies(ctx context.Context, ontology string) ([]OnlineEvalPolicy, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	out := []OnlineEvalPolicy{}
	for _, p := range m.policies {
		if p.OrgID != "" && p.OrgID != orgID {
			continue
		}
		if ontology != "" && p.Ontology != ontology {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryOnlineEvalStore) GetOnlinePolicy(ctx context.Context, id string) (*OnlineEvalPolicy, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.policies[id]
	if !ok || (p.OrgID != "" && p.OrgID != tenant.OrgFrom(ctx)) {
		return nil, ErrNotFound
	}
	return &p, nil
}

func (m *MemoryOnlineEvalStore) UpsertOnlinePolicy(ctx context.Context, p OnlineEvalPolicy) (*OnlineEvalPolicy, error) {
	if err := normalizeOnlinePolicy(&p); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	p.OrgID = tenant.OrgFrom(ctx)
	if p.ID == "" {
		// Reuse existing ID on same (org, ontology, name)
		for _, ex := range m.policies {
			if ex.OrgID == p.OrgID && ex.Ontology == p.Ontology && ex.Name == p.Name {
				p.ID = ex.ID
				p.CreatedAt = ex.CreatedAt
				break
			}
		}
		if p.ID == "" {
			p.ID = "oep_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14]
		}
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	m.policies[p.ID] = p
	return &p, nil
}

func (m *MemoryOnlineEvalStore) DeleteOnlinePolicy(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.policies[id]
	if !ok || (p.OrgID != "" && p.OrgID != tenant.OrgFrom(ctx)) {
		return ErrNotFound
	}
	delete(m.policies, id)
	return nil
}

func (m *MemoryOnlineEvalStore) RecordOnlineResult(ctx context.Context, r OnlineEvalResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.ID == "" {
		r.ID = "oeval_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if r.OrgID == "" {
		r.OrgID = tenant.OrgFrom(ctx)
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	m.results = append(m.results, r)
	return nil
}

func (m *MemoryOnlineEvalStore) ListOnlineResults(ctx context.Context, f OnlineEvalResultFilter) ([]OnlineEvalResult, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	out := []OnlineEvalResult{}
	for _, r := range m.results {
		if r.OrgID != "" && r.OrgID != orgID {
			continue
		}
		if f.Ontology != "" && r.Ontology != f.Ontology {
			continue
		}
		if f.PolicyID != "" && r.PolicyID != f.PolicyID {
			continue
		}
		if f.TargetKind != "" && r.TargetKind != f.TargetKind {
			continue
		}
		if f.TargetName != "" && r.TargetName != f.TargetName {
			continue
		}
		if f.OnlyFailed && r.Passed {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryOnlineEvalStore) DailyOnlineStats(ctx context.Context, policyID string, since time.Time) (int, float64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var cnt int
	var cost float64
	for _, r := range m.results {
		if r.OrgID == orgID && r.PolicyID == policyID && !r.CreatedAt.Before(since) {
			cnt++
			cost += r.JudgeCostCNY
		}
	}
	return cnt, cost, nil
}

// ---------- PostgreSQL OnlineEvalStore ----------

type PGOnlineEvalStore struct {
	Pool *pgxpool.Pool
}

func NewPGOnlineEvalStore(pool *pgxpool.Pool) *PGOnlineEvalStore {
	return &PGOnlineEvalStore{Pool: pool}
}

func (s *PGOnlineEvalStore) ListOnlinePolicies(ctx context.Context, ontology string) ([]OnlineEvalPolicy, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []OnlineEvalPolicy{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, name, target_kind, target_name, enabled, sample_rate,
       daily_max_samples, daily_max_cost_cny, judge_provider, judge_model, provider_mode,
       criteria, min_score, alert_window_size, alert_min_avg_score, created_by, created_at, updated_at
FROM agent.online_eval_policy
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY updated_at DESC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p OnlineEvalPolicy
			var critRaw []byte
			if err := rows.Scan(
				&p.ID, &p.OrgID, &p.Ontology, &p.Name, &p.TargetKind, &p.TargetName, &p.Enabled, &p.SampleRate,
				&p.DailyMaxSamples, &p.DailyMaxCostCNY, &p.JudgeProvider, &p.JudgeModel, &p.ProviderMode,
				&critRaw, &p.MinScore, &p.AlertWindowSize, &p.AlertMinAvgScore, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt,
			); err != nil {
				return err
			}
			_ = json.Unmarshal(critRaw, &p.Criteria)
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGOnlineEvalStore) GetOnlinePolicy(ctx context.Context, id string) (*OnlineEvalPolicy, error) {
	orgID := tenant.OrgFrom(ctx)
	var p OnlineEvalPolicy
	var critRaw []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, name, target_kind, target_name, enabled, sample_rate,
       daily_max_samples, daily_max_cost_cny, judge_provider, judge_model, provider_mode,
       criteria, min_score, alert_window_size, alert_min_avg_score, created_by, created_at, updated_at
FROM agent.online_eval_policy
WHERE org_id = $1 AND id = $2`, orgID, id).Scan(
			&p.ID, &p.OrgID, &p.Ontology, &p.Name, &p.TargetKind, &p.TargetName, &p.Enabled, &p.SampleRate,
			&p.DailyMaxSamples, &p.DailyMaxCostCNY, &p.JudgeProvider, &p.JudgeModel, &p.ProviderMode,
			&critRaw, &p.MinScore, &p.AlertWindowSize, &p.AlertMinAvgScore, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(critRaw, &p.Criteria)
	return &p, nil
}

func (s *PGOnlineEvalStore) UpsertOnlinePolicy(ctx context.Context, p OnlineEvalPolicy) (*OnlineEvalPolicy, error) {
	if err := normalizeOnlinePolicy(&p); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	if p.ID == "" {
		p.ID = "oep_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14]
	}
	critJ, _ := json.Marshal(p.Criteria)
	var out OnlineEvalPolicy
	var critRaw []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO agent.online_eval_policy (
  id, org_id, ontology, name, target_kind, target_name, enabled, sample_rate,
  daily_max_samples, daily_max_cost_cny, judge_provider, judge_model, provider_mode,
  criteria, min_score, alert_window_size, alert_min_avg_score, created_by
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,$15,$16,$17,$18)
ON CONFLICT (org_id, ontology, name) DO UPDATE SET
  target_kind = EXCLUDED.target_kind,
  target_name = EXCLUDED.target_name,
  enabled = EXCLUDED.enabled,
  sample_rate = EXCLUDED.sample_rate,
  daily_max_samples = EXCLUDED.daily_max_samples,
  daily_max_cost_cny = EXCLUDED.daily_max_cost_cny,
  judge_provider = EXCLUDED.judge_provider,
  judge_model = EXCLUDED.judge_model,
  provider_mode = EXCLUDED.provider_mode,
  criteria = EXCLUDED.criteria,
  min_score = EXCLUDED.min_score,
  alert_window_size = EXCLUDED.alert_window_size,
  alert_min_avg_score = EXCLUDED.alert_min_avg_score,
  updated_at = now()
RETURNING id, org_id, ontology, name, target_kind, target_name, enabled, sample_rate,
          daily_max_samples, daily_max_cost_cny, judge_provider, judge_model, provider_mode,
          criteria, min_score, alert_window_size, alert_min_avg_score, created_by, created_at, updated_at`,
			p.ID, orgID, p.Ontology, p.Name, p.TargetKind, p.TargetName, p.Enabled, p.SampleRate,
			p.DailyMaxSamples, p.DailyMaxCostCNY, p.JudgeProvider, p.JudgeModel, p.ProviderMode,
			string(critJ), p.MinScore, p.AlertWindowSize, p.AlertMinAvgScore, p.CreatedBy,
		).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.Name, &out.TargetKind, &out.TargetName, &out.Enabled, &out.SampleRate,
			&out.DailyMaxSamples, &out.DailyMaxCostCNY, &out.JudgeProvider, &out.JudgeModel, &out.ProviderMode,
			&critRaw, &out.MinScore, &out.AlertWindowSize, &out.AlertMinAvgScore, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(critRaw, &out.Criteria)
	return &out, nil
}

func (s *PGOnlineEvalStore) DeleteOnlinePolicy(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.online_eval_policy WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGOnlineEvalStore) RecordOnlineResult(ctx context.Context, r OnlineEvalResult) error {
	orgID := r.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	if r.ID == "" {
		r.ID = "oeval_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	critJ, _ := json.Marshal(r.CriteriaScores)
	if len(critJ) == 0 || string(critJ) == "null" {
		critJ = []byte("[]")
	}
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO agent.online_eval_result (
  id, org_id, policy_id, ontology, target_kind, target_name, source_id, actor_id,
  judge_model, provider_mode, score, passed, criteria_scores, rationale,
  input_excerpt, output_excerpt, judge_tokens, judge_cost_cny, latency_ms, error_message, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14,$15,$16,$17,$18,$19,$20,$21)`,
			r.ID, orgID, r.PolicyID, r.Ontology, r.TargetKind, r.TargetName, r.SourceID, r.ActorID,
			r.JudgeModel, r.ProviderMode, r.Score, r.Passed, string(critJ), r.Rationale,
			r.InputExcerpt, r.OutputExcerpt, r.JudgeTokens, r.JudgeCostCNY, r.LatencyMS, r.ErrorMessage, r.CreatedAt)
		return err
	})
}

func (s *PGOnlineEvalStore) ListOnlineResults(ctx context.Context, f OnlineEvalResultFilter) ([]OnlineEvalResult, error) {
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []OnlineEvalResult{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, policy_id, ontology, target_kind, target_name, source_id, actor_id,
       judge_model, provider_mode, score, passed, criteria_scores, rationale,
       input_excerpt, output_excerpt, judge_tokens, judge_cost_cny, latency_ms, error_message, created_at
FROM agent.online_eval_result
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR policy_id = $3)
  AND ($4 = '' OR target_kind = $4)
  AND ($5 = '' OR target_name = $5)
  AND (NOT $6 OR passed = FALSE)
ORDER BY created_at DESC
LIMIT $7`, orgID, f.Ontology, f.PolicyID, f.TargetKind, f.TargetName, f.OnlyFailed, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r OnlineEvalResult
			var critRaw []byte
			if err := rows.Scan(
				&r.ID, &r.OrgID, &r.PolicyID, &r.Ontology, &r.TargetKind, &r.TargetName, &r.SourceID, &r.ActorID,
				&r.JudgeModel, &r.ProviderMode, &r.Score, &r.Passed, &critRaw, &r.Rationale,
				&r.InputExcerpt, &r.OutputExcerpt, &r.JudgeTokens, &r.JudgeCostCNY, &r.LatencyMS, &r.ErrorMessage, &r.CreatedAt,
			); err != nil {
				return err
			}
			_ = json.Unmarshal(critRaw, &r.CriteriaScores)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGOnlineEvalStore) DailyOnlineStats(ctx context.Context, policyID string, since time.Time) (int, float64, error) {
	orgID := tenant.OrgFrom(ctx)
	var cnt int
	var cost float64
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT COUNT(*), COALESCE(SUM(judge_cost_cny), 0)
FROM agent.online_eval_result
WHERE org_id = $1 AND policy_id = $2 AND created_at >= $3`, orgID, policyID, since).Scan(&cnt, &cost)
	})
	return cnt, cost, err
}
