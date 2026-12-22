package idgen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

var (
	ErrRuleNotFound = errors.New("code rule not found")
	ErrRuleDisabled = errors.New("code rule is disabled")
	ErrInvalidRule  = errors.New("invalid code rule")
)

// Store persists code rules and allocates atomic sequence numbers.
type Store interface {
	UpsertRule(ctx context.Context, rule Rule) error
	GetRule(ctx context.Context, ontology, apiName string) (*Rule, error)
	ListRules(ctx context.Context, ontology string) ([]Rule, error)
	NextSeq(ctx context.Context, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error)
	PeekSeq(ctx context.Context, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error)
	ListWatermarks(ctx context.Context, ontology, ruleName string) ([]SequenceWatermark, error)
}

// TxNextSeq is an optional transactional variant used during atomic Action / CoW Scenario commits.
type TxNextSeq interface {
	NextSeqTx(ctx context.Context, tx pgx.Tx, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error)
}

// ValidateRule verifies that a Rule has valid segments and reset policy.
func ValidateRule(r Rule) error {
	if strings.TrimSpace(r.APIName) == "" {
		return fmt.Errorf("%w: apiName is required", ErrInvalidRule)
	}
	if !r.ResetPolicy.Valid() {
		return fmt.Errorf("%w: unsupported resetPolicy %q", ErrInvalidRule, r.ResetPolicy)
	}
	if len(r.Segments) == 0 {
		return fmt.Errorf("%w: segments must not be empty", ErrInvalidRule)
	}
	for i, seg := range r.Segments {
		switch seg.Kind {
		case SegConst:
			if seg.Value == "" {
				return fmt.Errorf("%w: segment[%d] const value is empty", ErrInvalidRule, i)
			}
		case SegField:
			if strings.TrimSpace(seg.Field) == "" {
				return fmt.Errorf("%w: segment[%d] field name is required", ErrInvalidRule, i)
			}
		case SegDate:
			if seg.Format == "" {
				return fmt.Errorf("%w: segment[%d] date format is required", ErrInvalidRule, i)
			}
		case SegSeq:
			if seg.Width < 0 || seg.Width > 18 {
				return fmt.Errorf("%w: segment[%d] seq width out of range [0..18]", ErrInvalidRule, i)
			}
		case SegRand:
			if seg.Width < 1 || seg.Width > 16 {
				return fmt.Errorf("%w: segment[%d] rand width out of range [1..16]", ErrInvalidRule, i)
			}
		case SegChecksum:
			// valid
		default:
			return fmt.Errorf("%w: segment[%d] unknown kind %q", ErrInvalidRule, i, seg.Kind)
		}
	}
	return nil
}

// Engine evaluates business code rules for allocation, dry-run preview, and CoW draft placeholders.
type Engine struct {
	store Store
	now   func() time.Time
}

// NewEngine creates a business code engine backed by store.
func NewEngine(store Store) *Engine {
	return &Engine{store: store, now: time.Now}
}

// Store returns the underlying persistence store.
func (e *Engine) Store() Store { return e.store }

// AllocateResult returns a formatted code together with its scope and period metadata.
type AllocateResult struct {
	Code      string `json:"code"`
	RuleName  string `json:"ruleName"`
	ScopeKey  string `json:"scopeKey"`
	PeriodKey string `json:"periodKey"`
	SeqVal    int64  `json:"seqVal,omitempty"`
	Preview   bool   `json:"preview,omitempty"`
}

// Allocate atomically advances the sequence counter and formats the business code.
func (e *Engine) Allocate(ctx context.Context, ontology, ruleName string, vars map[string]any) (*AllocateResult, error) {
	return e.format(ctx, nil, ontology, ruleName, vars, false)
}

// AllocateTx atomically advances the sequence counter inside an existing PostgreSQL transaction.
func (e *Engine) AllocateTx(ctx context.Context, tx pgx.Tx, ontology, ruleName string, vars map[string]any) (*AllocateResult, error) {
	return e.format(ctx, tx, ontology, ruleName, vars, false)
}

// Preview renders the next expected code without mutating the sequence watermark.
func (e *Engine) Preview(ctx context.Context, ontology, ruleName string, vars map[string]any) (*AllocateResult, error) {
	return e.format(ctx, nil, ontology, ruleName, vars, true)
}

// DraftCodeForRule creates a non-consuming CoW scenario placeholder matching the rule prefix.
func DraftCodeForRule(rule *Rule, fallbackPrefix string) string {
	prefix := fallbackPrefix
	if rule != nil {
		for _, seg := range rule.Segments {
			if seg.Kind == SegConst && strings.Trim(seg.Value, "-_/") != "" {
				prefix = strings.Trim(seg.Value, "-_/")
				break
			}
		}
	}
	return DraftPlaceholder(prefix)
}

func (e *Engine) format(ctx context.Context, tx pgx.Tx, ontology, ruleName string, vars map[string]any, preview bool) (*AllocateResult, error) {
	if e == nil || e.store == nil {
		return nil, ErrRuleNotFound
	}
	rule, err := e.store.GetRule(ctx, ontology, ruleName)
	if err != nil {
		return nil, err
	}
	if !rule.Enabled {
		return nil, fmt.Errorf("%w: %s", ErrRuleDisabled, ruleName)
	}

	ts := e.now().UTC()
	if tz := strings.TrimSpace(rule.Timezone); tz != "" {
		if loc, lerr := time.LoadLocation(tz); lerr == nil {
			ts = ts.In(loc)
		}
	}

	scopeKey := buildScopeKey(rule.ScopeFields, vars)
	periodKey := buildPeriodKey(rule.ResetPolicy, ts)

	var out strings.Builder
	var seqVal int64
	for _, seg := range rule.Segments {
		switch seg.Kind {
		case SegConst:
			out.WriteString(seg.Value)
		case SegField:
			raw := lookupVar(vars, seg.Field)
			if raw == "" {
				raw = seg.Default
			}
			tok := sanitizeCodeToken(raw)
			if tok == "" {
				tok = "GEN"
			}
			if seg.Upper {
				tok = strings.ToUpper(tok)
			}
			if seg.MaxLen > 0 && len(tok) > seg.MaxLen {
				tok = tok[:seg.MaxLen]
			}
			out.WriteString(tok)
		case SegDate:
			out.WriteString(formatDateSegment(seg.Format, ts))
		case SegSeq:
			start := seg.Start
			if start <= 0 {
				start = 1
			}
			step := seg.Step
			if step <= 0 {
				step = 1
			}
			var val int64
			if preview {
				val, err = e.store.PeekSeq(ctx, ontology, ruleName, scopeKey, periodKey, start, step)
			} else if tx != nil {
				if txStore, ok := e.store.(TxNextSeq); ok {
					val, err = txStore.NextSeqTx(ctx, tx, ontology, ruleName, scopeKey, periodKey, start, step)
				} else {
					val, err = e.store.NextSeq(ctx, ontology, ruleName, scopeKey, periodKey, start, step)
				}
			} else {
				val, err = e.store.NextSeq(ctx, ontology, ruleName, scopeKey, periodKey, start, step)
			}
			if err != nil {
				return nil, err
			}
			seqVal = val
			if seg.Width > 0 {
				out.WriteString(fmt.Sprintf("%0*d", seg.Width, val))
			} else {
				out.WriteString(fmt.Sprintf("%d", val))
			}
		case SegRand:
			if preview {
				out.WriteString(strings.Repeat("X", max(1, seg.Width)))
			} else {
				out.WriteString(randomAlphaNum(seg.Width))
			}
		case SegChecksum:
			out.WriteString(computeCheckChar(out.String()))
		}
	}

	return &AllocateResult{
		Code:      out.String(),
		RuleName:  ruleName,
		ScopeKey:  scopeKey,
		PeriodKey: periodKey,
		SeqVal:    seqVal,
		Preview:   preview,
	}, nil
}

func buildScopeKey(fields []string, vars map[string]any) string {
	if len(fields) == 0 {
		return "default"
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		v := strings.ToUpper(sanitizeCodeToken(lookupVar(vars, f)))
		if v == "" {
			v = "DEFAULT"
		}
		parts = append(parts, v)
	}
	return strings.Join(parts, ":")
}

func buildPeriodKey(policy ResetPolicy, t time.Time) string {
	switch policy {
	case ResetDaily:
		return t.Format("20060102")
	case ResetMonthly:
		return t.Format("200601")
	case ResetYearly:
		return t.Format("2006")
	default:
		return "ALL"
	}
}

func formatDateSegment(format string, t time.Time) string {
	switch strings.ToUpper(strings.TrimSpace(format)) {
	case "YYYY":
		return t.Format("2006")
	case "YY":
		return t.Format("06")
	case "YYYYMM":
		return t.Format("200601")
	case "YYMM":
		return t.Format("0601")
	case "YYYYMMDD":
		return t.Format("20060102")
	case "YYMMDD":
		return t.Format("060102")
	case "YYYY-MM-DD":
		return t.Format("2006-01-02")
	default:
		return t.Format("20060102")
	}
}

func lookupVar(vars map[string]any, key string) string {
	if vars == nil {
		return ""
	}
	v, ok := vars[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// ============================================================================
// In-Memory Store (for unit tests and in-memory runtimes)
// ============================================================================

type MemStore struct {
	mu    sync.Mutex
	rules map[string]Rule
	seqs  map[string]*SequenceWatermark
}

func NewMemStore() *MemStore {
	return &MemStore{
		rules: map[string]Rule{},
		seqs:  map[string]*SequenceWatermark{},
	}
}

func ruleKey(orgID, ont, api string) string { return orgID + "::" + ont + "::" + api }
func seqKey(orgID, ont, rule, scope, period string) string {
	return orgID + "::" + ont + "::" + rule + "::" + scope + "::" + period
}

func ruleBranchKey(orgID, ont, branch, apiName string) string {
	if branch == "" {
		branch = tenant.DefaultBranch
	}
	return orgID + "::" + ont + "::" + branch + "::" + apiName
}

func (m *MemStore) UpsertRule(ctx context.Context, r Rule) error {
	if err := ValidateRule(r); err != nil {
		return err
	}
	if r.ResetPolicy == "" {
		r.ResetPolicy = ResetNever
	}
	if r.Timezone == "" {
		r.Timezone = "Asia/Shanghai"
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now().UTC()
	}
	orgID := tenant.OrgFrom(ctx)
	branch := strings.TrimSpace(r.Branch)
	if branch == "" {
		branch = tenant.BranchFrom(ctx)
	}
	r.Branch = branch
	m.mu.Lock()
	defer m.mu.Unlock()
	if branch != tenant.DefaultBranch && r.BaseHash == "" {
		if mainRule, ok := m.rules[ruleBranchKey(orgID, r.Ontology, tenant.DefaultBranch, r.APIName)]; ok {
			r.BaseHash = mainRule.ContentHash()
		}
	}
	m.rules[ruleBranchKey(orgID, r.Ontology, branch, r.APIName)] = r
	return nil
}

func (m *MemStore) GetRule(ctx context.Context, ontology, apiName string) (*Rule, error) {
	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if branch != tenant.DefaultBranch {
		if r, ok := m.rules[ruleBranchKey(orgID, ontology, branch, apiName)]; ok {
			if r.DeletedInBranch {
				return nil, fmt.Errorf("%w: %s/%s", ErrRuleNotFound, ontology, apiName)
			}
			cp := r
			return &cp, nil
		}
	}
	r, ok := m.rules[ruleBranchKey(orgID, ontology, tenant.DefaultBranch, apiName)]
	if !ok || r.DeletedInBranch {
		return nil, fmt.Errorf("%w: %s/%s", ErrRuleNotFound, ontology, apiName)
	}
	cp := r
	return &cp, nil
}

func (m *MemStore) ListRules(ctx context.Context, ontology string) ([]Rule, error) {
	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	prefix := orgID + "::"
	m.mu.Lock()
	defer m.mu.Unlock()
	byKey := map[string]Rule{}
	for k, r := range m.rules {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if ontology != "" && r.Ontology != ontology {
			continue
		}
		rb := r.Branch
		if rb == "" {
			rb = tenant.DefaultBranch
		}
		key := r.Ontology + "::" + r.APIName
		if branch == tenant.DefaultBranch {
			if rb == tenant.DefaultBranch && !r.DeletedInBranch {
				byKey[key] = r
			}
			continue
		}
		if rb == branch {
			byKey[key] = r
		} else if rb == tenant.DefaultBranch {
			if _, exists := byKey[key]; !exists {
				byKey[key] = r
			}
		}
	}
	out := make([]Rule, 0, len(byKey))
	for _, r := range byKey {
		if !r.DeletedInBranch {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *MemStore) NextSeq(ctx context.Context, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	k := seqKey(orgID, ontology, ruleName, scopeKey, periodKey)
	wm, ok := m.seqs[k]
	if !ok {
		wm = &SequenceWatermark{
			Ontology:   ontology,
			RuleName:   ruleName,
			ScopeKey:   scopeKey,
			PeriodKey:  periodKey,
			CurrentVal: start,
			UpdatedAt:  time.Now().UTC(),
		}
		m.seqs[k] = wm
		return wm.CurrentVal, nil
	}
	wm.CurrentVal += step
	wm.UpdatedAt = time.Now().UTC()
	return wm.CurrentVal, nil
}

func (m *MemStore) PeekSeq(ctx context.Context, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	k := seqKey(orgID, ontology, ruleName, scopeKey, periodKey)
	wm, ok := m.seqs[k]
	if !ok {
		return start, nil
	}
	return wm.CurrentVal + step, nil
}

func (m *MemStore) ListWatermarks(ctx context.Context, ontology, ruleName string) ([]SequenceWatermark, error) {
	orgID := tenant.OrgFrom(ctx)
	prefix := orgID + "::"
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SequenceWatermark
	for k, wm := range m.seqs {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if (ontology == "" || wm.Ontology == ontology) && (ruleName == "" || wm.RuleName == ruleName) {
			out = append(out, *wm)
		}
	}
	return out, nil
}

// ============================================================================
// PostgreSQL Store (atomic UPSERT RETURNING sequence allocation)
// ============================================================================

type PGStore struct {
	pool *pgxpool.Pool
}

func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (p *PGStore) UpsertRule(ctx context.Context, r Rule) error {
	if err := ValidateRule(r); err != nil {
		return err
	}
	if r.ResetPolicy == "" {
		r.ResetPolicy = ResetNever
	}
	if r.Timezone == "" {
		r.Timezone = "Asia/Shanghai"
	}
	if r.Source == "" {
		r.Source = "spec"
	}
	if r.UpdatedBy == "" {
		r.UpdatedBy = "system"
	}
	i18nJSON, _ := json.Marshal(r.I18n)
	if r.I18n == nil {
		i18nJSON = []byte("{}")
	}
	scopeJSON, _ := json.Marshal(r.ScopeFields)
	if r.ScopeFields == nil {
		scopeJSON = []byte("[]")
	}
	segJSON, err := json.Marshal(r.Segments)
	if err != nil {
		return err
	}
	orgID := tenant.OrgFrom(ctx)
	branch := strings.TrimSpace(r.Branch)
	if branch == "" {
		branch = tenant.BranchFrom(ctx)
	}
	baseHash := r.BaseHash
	if branch != tenant.DefaultBranch && baseHash == "" {
		if mainRule, merr := p.GetRule(tenant.WithBranch(ctx, tenant.DefaultBranch), r.Ontology, r.APIName); merr == nil && mainRule != nil {
			baseHash = mainRule.ContentHash()
		}
	}
	_, err = p.pool.Exec(ctx, `
		INSERT INTO oms.code_rule
			(org_id, ontology, branch, api_name, display_name, description, i18n, reset_policy, timezone, scope_fields, segments, enabled, source, deleted_in_branch, base_hash, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, now())
		ON CONFLICT (org_id, ontology, branch, api_name) DO UPDATE SET
			display_name      = EXCLUDED.display_name,
			description       = EXCLUDED.description,
			i18n              = EXCLUDED.i18n,
			reset_policy      = EXCLUDED.reset_policy,
			timezone          = EXCLUDED.timezone,
			scope_fields      = EXCLUDED.scope_fields,
			segments          = EXCLUDED.segments,
			enabled           = EXCLUDED.enabled,
			source            = EXCLUDED.source,
			deleted_in_branch = EXCLUDED.deleted_in_branch,
			base_hash         = CASE WHEN oms.code_rule.base_hash <> '' THEN oms.code_rule.base_hash ELSE EXCLUDED.base_hash END,
			updated_by        = EXCLUDED.updated_by,
			updated_at        = now()`,
		orgID, r.Ontology, branch, r.APIName, r.DisplayName, r.Description, i18nJSON, string(r.ResetPolicy),
		r.Timezone, scopeJSON, segJSON, r.Enabled, r.Source, r.DeletedInBranch, baseHash, r.UpdatedBy)
	return err
}

func (p *PGStore) GetRule(ctx context.Context, ontology, apiName string) (*Rule, error) {
	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	var r Rule
	var i18nRaw, scopeRaw, segRaw []byte
	var policy string
	err := p.pool.QueryRow(ctx, `
		SELECT ontology, branch, api_name, display_name, description, i18n, reset_policy, timezone, scope_fields, segments, enabled, source, deleted_in_branch, base_hash, updated_by, updated_at
		FROM oms.code_rule
		WHERE org_id = $1 AND ontology = $2 AND api_name = $3 AND branch IN ($4, 'main')
		ORDER BY CASE WHEN branch = $4 THEN 0 ELSE 1 END
		LIMIT 1`, orgID, ontology, apiName, branch).Scan(
		&r.Ontology, &r.Branch, &r.APIName, &r.DisplayName, &r.Description, &i18nRaw, &policy, &r.Timezone,
		&scopeRaw, &segRaw, &r.Enabled, &r.Source, &r.DeletedInBranch, &r.BaseHash, &r.UpdatedBy, &r.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) || r.DeletedInBranch {
		return nil, fmt.Errorf("%w: %s/%s", ErrRuleNotFound, ontology, apiName)
	}
	if err != nil {
		return nil, err
	}
	r.ResetPolicy = ResetPolicy(policy)
	_ = json.Unmarshal(i18nRaw, &r.I18n)
	_ = json.Unmarshal(scopeRaw, &r.ScopeFields)
	_ = json.Unmarshal(segRaw, &r.Segments)
	return &r, nil
}

func (p *PGStore) ListRules(ctx context.Context, ontology string) ([]Rule, error) {
	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	var (
		rows pgx.Rows
		err  error
	)
	if branch == tenant.DefaultBranch {
		rows, err = p.pool.Query(ctx, `
			SELECT ontology, branch, api_name, display_name, description, i18n, reset_policy, timezone, scope_fields, segments, enabled, source, deleted_in_branch, base_hash, updated_by, updated_at
			FROM oms.code_rule WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND deleted_in_branch = false ORDER BY api_name`, orgID, ontology)
	} else {
		rows, err = p.pool.Query(ctx, `
			SELECT ontology, branch, api_name, display_name, description, i18n, reset_policy, timezone, scope_fields, segments, enabled, source, deleted_in_branch, base_hash, updated_by, updated_at
			FROM oms.code_rule
			WHERE org_id = $1 AND ontology = $2 AND branch IN ($3, 'main')
			ORDER BY api_name, CASE WHEN branch = $3 THEN 0 ELSE 1 END`, orgID, ontology, branch)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	seen := map[string]bool{}
	for rows.Next() {
		var r Rule
		var i18nRaw, scopeRaw, segRaw []byte
		var policy string
		if err := rows.Scan(
			&r.Ontology, &r.Branch, &r.APIName, &r.DisplayName, &r.Description, &i18nRaw, &policy, &r.Timezone,
			&scopeRaw, &segRaw, &r.Enabled, &r.Source, &r.DeletedInBranch, &r.BaseHash, &r.UpdatedBy, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if seen[r.APIName] {
			continue
		}
		seen[r.APIName] = true
		if r.DeletedInBranch {
			continue
		}
		r.ResetPolicy = ResetPolicy(policy)
		_ = json.Unmarshal(i18nRaw, &r.I18n)
		_ = json.Unmarshal(scopeRaw, &r.ScopeFields)
		_ = json.Unmarshal(segRaw, &r.Segments)
		out = append(out, r)
	}
	return out, rows.Err()
}

const nextSeqSQL = `
	INSERT INTO oms.code_sequence (org_id, ontology, rule_name, scope_key, period_key, current_val, updated_at)
	VALUES ($1, $2, $3, $4, $5, $6, now())
	ON CONFLICT (org_id, ontology, rule_name, scope_key, period_key)
	DO UPDATE SET current_val = oms.code_sequence.current_val + $7, updated_at = now()
	RETURNING current_val`

func (p *PGStore) NextSeq(ctx context.Context, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var val int64
	err := p.pool.QueryRow(ctx, nextSeqSQL, orgID, ontology, ruleName, scopeKey, periodKey, start, step).Scan(&val)
	return val, err
}

func (p *PGStore) NextSeqTx(ctx context.Context, tx pgx.Tx, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var val int64
	err := tx.QueryRow(ctx, nextSeqSQL, orgID, ontology, ruleName, scopeKey, periodKey, start, step).Scan(&val)
	return val, err
}

func (p *PGStore) PeekSeq(ctx context.Context, ontology, ruleName, scopeKey, periodKey string, start, step int64) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var cur int64
	err := p.pool.QueryRow(ctx, `
		SELECT current_val FROM oms.code_sequence
		WHERE org_id = $1 AND ontology = $2 AND rule_name = $3 AND scope_key = $4 AND period_key = $5`,
		orgID, ontology, ruleName, scopeKey, periodKey).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return start, nil
	}
	if err != nil {
		return 0, err
	}
	return cur + step, nil
}

func (p *PGStore) ListWatermarks(ctx context.Context, ontology, ruleName string) ([]SequenceWatermark, error) {
	orgID := tenant.OrgFrom(ctx)
	var (
		rows pgx.Rows
		err  error
	)
	if ruleName != "" {
		rows, err = p.pool.Query(ctx, `
			SELECT ontology, rule_name, scope_key, period_key, current_val, updated_at
			FROM oms.code_sequence
			WHERE org_id = $1 AND ontology = $2 AND rule_name = $3
			ORDER BY updated_at DESC LIMIT 100`, orgID, ontology, ruleName)
	} else {
		rows, err = p.pool.Query(ctx, `
			SELECT ontology, rule_name, scope_key, period_key, current_val, updated_at
			FROM oms.code_sequence
			WHERE org_id = $1 AND ontology = $2
			ORDER BY rule_name, updated_at DESC LIMIT 200`, orgID, ontology)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SequenceWatermark
	for rows.Next() {
		var wm SequenceWatermark
		if err := rows.Scan(&wm.Ontology, &wm.RuleName, &wm.ScopeKey, &wm.PeriodKey, &wm.CurrentVal, &wm.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, wm)
	}
	return out, rows.Err()
}
