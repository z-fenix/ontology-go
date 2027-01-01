package oms

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

const (
	FinOpsScopeOrganization = "ORGANIZATION"
	FinOpsScopeOntology     = "ONTOLOGY"
	FinOpsScopeAgentType    = "AGENT_TYPE"
	FinOpsScopePipeline     = "PIPELINE"

	FinOpsPeriodDaily   = "DAILY"
	FinOpsPeriodMonthly = "MONTHLY"

	FinOpsMetricAICostCNY          = "AI_COST_CNY"
	FinOpsMetricAPICalls           = "API_CALLS"
	FinOpsMetricPipelineDurationMs = "PIPELINE_DURATION_MS"
	FinOpsMetricComputeSeconds     = "COMPUTE_SECONDS"

	FinOpsModeWarnOnly = "WARN_ONLY"
	FinOpsModeHardCap  = "HARD_CAP"

	FinOpsAlertWarn   = "WARN"
	FinOpsAlertBreach = "BREACH"

	minFinOpsOverrideJustificationLen = 8
)

// FinOpsBudget configures a tenant-scoped proactive FinOps budget guardrail.
type FinOpsBudget struct {
	ID                    string     `json:"id"`
	OrgID                 string     `json:"orgId"`
	Name                  string     `json:"name"`
	ScopeKind             string     `json:"scopeKind"` // ORGANIZATION | ONTOLOGY | AGENT_TYPE | PIPELINE
	ScopeID               string     `json:"scopeId"`
	Period                string     `json:"period"` // DAILY | MONTHLY
	Metric                string     `json:"metric"` // AI_COST_CNY | API_CALLS | PIPELINE_DURATION_MS | COMPUTE_SECONDS
	LimitValue            float64    `json:"limitValue"`
	WarnPercent           int        `json:"warnPercent"`
	EnforcementMode       string     `json:"enforcementMode"` // WARN_ONLY | HARD_CAP
	Enabled               bool       `json:"enabled"`
	OverrideLimitValue    *float64   `json:"overrideLimitValue,omitempty"`
	OverrideExpiresAt     *time.Time `json:"overrideExpiresAt,omitempty"`
	OverrideJustification string     `json:"overrideJustification,omitempty"`
	OverrideBy            string     `json:"overrideBy,omitempty"`
	CreatedBy             string     `json:"createdBy,omitempty"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
	// Live computed fields (populated on list/evaluate responses).
	UsedValue        float64 `json:"usedValue"`
	EffectiveLimit   float64 `json:"effectiveLimit"`
	UtilizationRatio float64 `json:"utilizationRatio"`
	OverrideActive   bool    `json:"overrideActive"`
	PeriodKey        string  `json:"periodKey"`
	Status           string  `json:"status"` // OK | WARN | BREACHED | DISABLED
}

// FinOpsBudgetAlert records one deduplicated threshold alert emitted for a budget period.
type FinOpsBudgetAlert struct {
	ID               string    `json:"id"`
	OrgID            string    `json:"orgId"`
	BudgetID         string    `json:"budgetId"`
	BudgetName       string    `json:"budgetName,omitempty"`
	ScopeKind        string    `json:"scopeKind,omitempty"`
	ScopeID          string    `json:"scopeId,omitempty"`
	Metric           string    `json:"metric,omitempty"`
	Period           string    `json:"period,omitempty"`
	PeriodKey        string    `json:"periodKey"`
	Severity         string    `json:"severity"` // WARN | BREACH
	UsedValue        float64   `json:"usedValue"`
	LimitValue       float64   `json:"limitValue"`
	UtilizationRatio float64   `json:"utilizationRatio"`
	NotifiedAt       time.Time `json:"notifiedAt"`
}

// FinOpsEvaluateResult summarizes one proactive budget evaluation sweep.
type FinOpsEvaluateResult struct {
	OrgID         string              `json:"orgId"`
	Evaluated     int                 `json:"evaluated"`
	NewAlerts     int                 `json:"newAlerts"`
	BreachedCount int                 `json:"breachedCount"`
	WarningCount  int                 `json:"warningCount"`
	Budgets       []FinOpsBudget      `json:"budgets"`
	EmittedAlerts []FinOpsBudgetAlert `json:"emittedAlerts"`
}

func validFinOpsScope(s string) bool {
	switch s {
	case FinOpsScopeOrganization, FinOpsScopeOntology, FinOpsScopeAgentType, FinOpsScopePipeline:
		return true
	}
	return false
}

func validFinOpsPeriod(p string) bool {
	return p == FinOpsPeriodDaily || p == FinOpsPeriodMonthly
}

func validFinOpsMetric(m string) bool {
	switch m {
	case FinOpsMetricAICostCNY, FinOpsMetricAPICalls, FinOpsMetricPipelineDurationMs, FinOpsMetricComputeSeconds:
		return true
	}
	return false
}

func validFinOpsMode(m string) bool {
	return m == FinOpsModeWarnOnly || m == FinOpsModeHardCap
}

func finOpsPeriodWindow(period string, now time.Time) (start time.Time, periodKey string) {
	u := now.UTC()
	if period == FinOpsPeriodMonthly {
		start = time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
		return start, u.Format("2006-01")
	}
	start = time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	return start, u.Format("2006-01-02")
}

func (b *FinOpsBudget) computeEffective(now time.Time) (limit float64, overrideActive bool) {
	if b.OverrideLimitValue != nil && *b.OverrideLimitValue > 0 &&
		b.OverrideExpiresAt != nil && b.OverrideExpiresAt.After(now) {
		return *b.OverrideLimitValue, true
	}
	return b.LimitValue, false
}

func scanFinOpsBudget(row pgx.Row) (*FinOpsBudget, error) {
	var b FinOpsBudget
	if err := row.Scan(
		&b.ID, &b.OrgID, &b.Name, &b.ScopeKind, &b.ScopeID,
		&b.Period, &b.Metric, &b.LimitValue, &b.WarnPercent,
		&b.EnforcementMode, &b.Enabled,
		&b.OverrideLimitValue, &b.OverrideExpiresAt, &b.OverrideJustification, &b.OverrideBy,
		&b.CreatedBy, &b.CreatedAt, &b.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &b, nil
}

func measureFinOpsUsageTx(ctx context.Context, tx pgx.Tx, orgID string, b *FinOpsBudget, since time.Time) (float64, error) {
	scopeID := strings.TrimSpace(b.ScopeID)
	if scopeID == "" || scopeID == "*" {
		scopeID = ""
	}
	var used float64
	switch b.Metric {
	case FinOpsMetricAICostCNY:
		switch b.ScopeKind {
		case FinOpsScopeOrganization:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(cost_cny), 0)::double precision
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $2`, orgID, since).Scan(&used)
			return roundFinOps(used), err
		case FinOpsScopeOntology:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(cost_cny), 0)::double precision
FROM agent.usage_ledger
WHERE org_id = $1 AND created_at >= $2 AND ($3 = '' OR ontology = $3)`, orgID, since, scopeID).Scan(&used)
			return roundFinOps(used), err
		case FinOpsScopeAgentType:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(ul.cost_cny), 0)::double precision
FROM agent.usage_ledger ul
LEFT JOIN agent.session s ON s.org_id = ul.org_id AND s.session_id = ul.session_id
WHERE ul.org_id = $1 AND ul.created_at >= $2
  AND ($3 = '' OR ul.logic_function = $3 OR COALESCE(s.agent_type, '') = $3)`, orgID, since, scopeID).Scan(&used)
			return roundFinOps(used), err
		default:
			return 0, nil
		}

	case FinOpsMetricAPICalls:
		sinceDate := since.UTC().Format("2006-01-02")
		switch b.ScopeKind {
		case FinOpsScopeOrganization:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(read_count + write_count), 0)::double precision
FROM oms.asset_usage_daily
WHERE org_id = $1 AND usage_date >= $2::date`, orgID, sinceDate).Scan(&used)
			return roundFinOps(used), err
		case FinOpsScopeOntology:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(read_count + write_count), 0)::double precision
FROM oms.asset_usage_daily
WHERE org_id = $1 AND usage_date >= $2::date AND ($3 = '' OR ontology = $3)`, orgID, sinceDate, scopeID).Scan(&used)
			return roundFinOps(used), err
		default:
			return 0, nil
		}

	case FinOpsMetricPipelineDurationMs:
		switch b.ScopeKind {
		case FinOpsScopeOrganization:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(duration_ms), 0)::double precision
FROM pipeline.run
WHERE org_id = $1 AND started_at >= $2`, orgID, since).Scan(&used)
			return roundFinOps(used), err
		case FinOpsScopeOntology:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(duration_ms), 0)::double precision
FROM pipeline.run
WHERE org_id = $1 AND started_at >= $2 AND ($3 = '' OR ontology = $3)`, orgID, since, scopeID).Scan(&used)
			return roundFinOps(used), err
		case FinOpsScopePipeline:
			err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(duration_ms), 0)::double precision
FROM pipeline.run
WHERE org_id = $1 AND started_at >= $2 AND ($3 = '' OR pipeline_id = $3 OR pipeline_name = $3)`, orgID, since, scopeID).Scan(&used)
			return roundFinOps(used), err
		default:
			return 0, nil
		}

	case FinOpsMetricComputeSeconds:
		var pipeMs, moduleSec float64
		switch b.ScopeKind {
		case FinOpsScopeOrganization:
			if err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(duration_ms), 0)::double precision
FROM pipeline.run
WHERE org_id = $1 AND started_at >= $2`, orgID, since).Scan(&pipeMs); err != nil {
				return 0, err
			}
			if err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(
  accumulated_compute_seconds +
  CASE
    WHEN status IN ('RUNNING', 'DEGRADED') AND last_accounted_at IS NOT NULL
    THEN GREATEST(0, EXTRACT(EPOCH FROM (now() - last_accounted_at))) * GREATEST(desired_replicas, 1)
    ELSE 0
  END
), 0)::double precision
FROM oms.compute_module
WHERE org_id = $1 AND (updated_at >= $2 OR status IN ('RUNNING', 'DEGRADED'))`, orgID, since).Scan(&moduleSec); err != nil {
				return 0, err
			}
		case FinOpsScopeOntology:
			if err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(duration_ms), 0)::double precision
FROM pipeline.run
WHERE org_id = $1 AND started_at >= $2 AND ($3 = '' OR ontology = $3)`, orgID, since, scopeID).Scan(&pipeMs); err != nil {
				return 0, err
			}
			if err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(
  accumulated_compute_seconds +
  CASE
    WHEN status IN ('RUNNING', 'DEGRADED') AND last_accounted_at IS NOT NULL
    THEN GREATEST(0, EXTRACT(EPOCH FROM (now() - last_accounted_at))) * GREATEST(desired_replicas, 1)
    ELSE 0
  END
), 0)::double precision
FROM oms.compute_module
WHERE org_id = $1 AND ($3 = '' OR ontology = $3) AND (updated_at >= $2 OR status IN ('RUNNING', 'DEGRADED'))`, orgID, since, scopeID).Scan(&moduleSec); err != nil {
				return 0, err
			}
		case FinOpsScopePipeline:
			if err := tx.QueryRow(ctx, `
SELECT COALESCE(SUM(duration_ms), 0)::double precision
FROM pipeline.run
WHERE org_id = $1 AND started_at >= $2 AND ($3 = '' OR pipeline_id = $3 OR pipeline_name = $3)`, orgID, since, scopeID).Scan(&pipeMs); err != nil {
				return 0, err
			}
		}
		return roundFinOps(pipeMs/1000.0 + moduleSec), nil
	}
	return 0, nil
}

func hydrateBudgetUsage(b *FinOpsBudget, used float64, now time.Time) {
	_, periodKey := finOpsPeriodWindow(b.Period, now)
	effLimit, ovActive := b.computeEffective(now)
	b.PeriodKey = periodKey
	b.UsedValue = roundFinOps(used)
	b.EffectiveLimit = roundFinOps(effLimit)
	b.OverrideActive = ovActive
	if effLimit > 0 {
		b.UtilizationRatio = math.Round((used/effLimit)*10000) / 10000
	}
	if !b.Enabled {
		b.Status = "DISABLED"
		return
	}
	switch {
	case b.UtilizationRatio >= 1.0:
		b.Status = "BREACHED"
	case b.UtilizationRatio*100.0 >= float64(b.WarnPercent):
		b.Status = "WARN"
	default:
		b.Status = "OK"
	}
}

// CheckPipelineFinOpsHardCap verifies that no enabled HARD_CAP pipeline/compute FinOps budget
// for org/ontology/pipeline has reached its effective limit (honoring unexpired temporary overrides).
func CheckPipelineFinOpsHardCap(ctx context.Context, pool *pgxpool.Pool, ontology, pipelineID, pipelineName string) error {
	if pool == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	return tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
       enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
       created_by, created_at, updated_at
FROM ops.finops_budget
WHERE org_id = $1
  AND enabled = true
  AND enforcement_mode = 'HARD_CAP'
  AND metric IN ('PIPELINE_DURATION_MS', 'COMPUTE_SECONDS')
  AND (
    scope_kind = 'ORGANIZATION'
    OR (scope_kind = 'ONTOLOGY' AND (scope_id = '*' OR scope_id = $2))
    OR (scope_kind = 'PIPELINE' AND (scope_id = '*' OR scope_id = $3 OR ($4 <> '' AND scope_id = $4)))
  )`, orgID, ontology, pipelineID, pipelineName)
		if err != nil {
			return err
		}
		var budgets []FinOpsBudget
		for rows.Next() {
			b, serr := scanFinOpsBudget(rows)
			if serr != nil {
				rows.Close()
				return serr
			}
			budgets = append(budgets, *b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range budgets {
			b := &budgets[i]
			since, periodKey := finOpsPeriodWindow(b.Period, now)
			used, merr := measureFinOpsUsageTx(ctx, tx, orgID, b, since)
			if merr != nil {
				return merr
			}
			effLimit, _ := b.computeEffective(now)
			if effLimit > 0 && used >= effLimit {
				return apperr.New(http.StatusTooManyRequests, "FINOPS_BUDGET_EXCEEDED",
					"FinOps HARD_CAP budget %q (%s %s) exceeded: used %.4g >= limit %.4g",
					b.Name, b.Period, b.Metric, used, effLimit).WithDetails(map[string]any{
					"budgetId":   b.ID,
					"budgetName": b.Name,
					"scopeKind":  b.ScopeKind,
					"scopeId":    b.ScopeID,
					"period":     b.Period,
					"periodKey":  periodKey,
					"metric":     b.Metric,
					"used":       used,
					"limit":      effLimit,
				})
			}
		}
		return nil
	})
}

// CheckComputeFinOpsHardCap verifies that no enabled HARD_CAP COMPUTE_SECONDS budget for
// the organization or ontology has reached its effective limit before starting or scaling a Compute Module.
func CheckComputeFinOpsHardCap(ctx context.Context, pool *pgxpool.Pool, ontology, moduleName string) error {
	if pool == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	return tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
       enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
       created_by, created_at, updated_at
FROM ops.finops_budget
WHERE org_id = $1
  AND enabled = true
  AND enforcement_mode = 'HARD_CAP'
  AND metric = 'COMPUTE_SECONDS'
  AND (
    scope_kind = 'ORGANIZATION'
    OR (scope_kind = 'ONTOLOGY' AND (scope_id = '*' OR scope_id = $2))
  )`, orgID, ontology)
		if err != nil {
			return err
		}
		var budgets []FinOpsBudget
		for rows.Next() {
			b, serr := scanFinOpsBudget(rows)
			if serr != nil {
				rows.Close()
				return serr
			}
			budgets = append(budgets, *b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range budgets {
			b := &budgets[i]
			since, periodKey := finOpsPeriodWindow(b.Period, now)
			used, merr := measureFinOpsUsageTx(ctx, tx, orgID, b, since)
			if merr != nil {
				return merr
			}
			effLimit, _ := b.computeEffective(now)
			if effLimit > 0 && used >= effLimit {
				return apperr.New(http.StatusTooManyRequests, "FINOPS_BUDGET_EXCEEDED",
					"FinOps HARD_CAP budget %q (%s %s) exceeded for compute module %q: used %.4g >= limit %.4g",
					b.Name, b.Period, b.Metric, moduleName, used, effLimit).WithDetails(map[string]any{
					"budgetId":   b.ID,
					"budgetName": b.Name,
					"scopeKind":  b.ScopeKind,
					"scopeId":    b.ScopeID,
					"period":     b.Period,
					"periodKey":  periodKey,
					"metric":     b.Metric,
					"used":       used,
					"limit":      effLimit,
					"moduleName": moduleName,
				})
			}
		}
		return nil
	})
}

// EvaluateFinOpsBudgetsForPool evaluates all enabled FinOps budgets for the org bound to ctx,
// updates onto_finops_budget_utilization_ratio gauges, records deduplicated WARN/BREACH alerts
// in ops.finops_budget_alert, and emits notifications via notifySvc when configured.
func EvaluateFinOpsBudgetsForPool(ctx context.Context, pool *pgxpool.Pool, notifySvc *notify.Service) (*FinOpsEvaluateResult, error) {
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	out := &FinOpsEvaluateResult{
		OrgID:         orgID,
		Budgets:       []FinOpsBudget{},
		EmittedAlerts: []FinOpsBudgetAlert{},
	}
	if pool == nil {
		return out, nil
	}

	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
       enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
       created_by, created_at, updated_at
FROM ops.finops_budget
WHERE org_id = $1
ORDER BY created_at DESC, id ASC`, orgID)
		if err != nil {
			return err
		}
		var budgets []FinOpsBudget
		for rows.Next() {
			b, serr := scanFinOpsBudget(rows)
			if serr != nil {
				rows.Close()
				return serr
			}
			budgets = append(budgets, *b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for i := range budgets {
			b := &budgets[i]
			since, periodKey := finOpsPeriodWindow(b.Period, now)
			used, merr := measureFinOpsUsageTx(ctx, tx, orgID, b, since)
			if merr != nil {
				return merr
			}
			hydrateBudgetUsage(b, used, now)
			out.Budgets = append(out.Budgets, *b)
			if !b.Enabled {
				metrics.DeleteFinOpsBudgetUtilization(orgID, b.ID, b.ScopeKind, b.ScopeID, b.Metric, b.Period)
				continue
			}
			out.Evaluated++
			metrics.SetFinOpsBudgetUtilization(orgID, b.ID, b.ScopeKind, b.ScopeID, b.Metric, b.Period, b.UtilizationRatio)

			var severities []string
			if b.UtilizationRatio >= 1.0 {
				out.BreachedCount++
				severities = append(severities, FinOpsAlertBreach)
			} else if b.UtilizationRatio*100.0 >= float64(b.WarnPercent) {
				out.WarningCount++
				severities = append(severities, FinOpsAlertWarn)
			}
			for _, sev := range severities {
				alertID := "fbalert_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
				var insertedID string
				var notifiedAt time.Time
				ierr := tx.QueryRow(ctx, `
INSERT INTO ops.finops_budget_alert
  (id, org_id, budget_id, period_key, severity, used_value, limit_value, utilization_ratio)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (org_id, budget_id, period_key, severity) DO NOTHING
RETURNING id, notified_at`,
					alertID, orgID, b.ID, periodKey, sev, b.UsedValue, b.EffectiveLimit, b.UtilizationRatio).
					Scan(&insertedID, &notifiedAt)
				if errors.Is(ierr, pgx.ErrNoRows) {
					continue // deduplicated for this period + severity
				}
				if ierr != nil {
					return ierr
				}
				out.NewAlerts++
				out.EmittedAlerts = append(out.EmittedAlerts, FinOpsBudgetAlert{
					ID:               insertedID,
					OrgID:            orgID,
					BudgetID:         b.ID,
					BudgetName:       b.Name,
					ScopeKind:        b.ScopeKind,
					ScopeID:          b.ScopeID,
					Metric:           b.Metric,
					Period:           b.Period,
					PeriodKey:        periodKey,
					Severity:         sev,
					UsedValue:        b.UsedValue,
					LimitValue:       b.EffectiveLimit,
					UtilizationRatio: b.UtilizationRatio,
					NotifiedAt:       notifiedAt,
				})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if notifySvc != nil && len(out.EmittedAlerts) > 0 {
		for _, al := range out.EmittedAlerts {
			sev := notify.SeverityWarning
			if al.Severity == FinOpsAlertBreach {
				sev = notify.SeverityUrgent
			}
			ontName := ""
			if al.ScopeKind == FinOpsScopeOntology && al.ScopeID != "*" {
				ontName = al.ScopeID
			}
			_, _ = notifySvc.Emit(ctx, notify.Event{
				Ontology:        ontName,
				Category:        notify.CategoryActionNotify,
				Severity:        sev,
				Title:           fmt.Sprintf("FinOps Budget %s: %s", al.Severity, al.BudgetName),
				Body:            fmt.Sprintf("Budget %s (%s %s for %s:%s) reached %.1f%% (%.4g / %.4g) in period %s.", al.BudgetName, al.Period, al.Metric, al.ScopeKind, al.ScopeID, al.UtilizationRatio*100, al.UsedValue, al.LimitValue, al.PeriodKey),
				ResourceKind:    "FinOpsBudget",
				ResourceID:      al.BudgetID,
				RecipientGroups: []string{"sys_admin", "platform_admin", "org_admin"},
				DedupeKey:       fmt.Sprintf("finops_budget:%s:%s:%s", al.BudgetID, al.PeriodKey, al.Severity),
				SummaryFields: map[string]string{
					"budget": al.BudgetName,
					"scope":  al.ScopeKind + ":" + al.ScopeID,
					"metric": al.Metric,
					"period": al.PeriodKey,
					"ratio":  fmt.Sprintf("%.1f%%", al.UtilizationRatio*100),
				},
			})
		}
	}
	return out, nil
}

// ---------- OMS HTTP Handlers ----------

func (h *Handler) listFinOpsBudgets(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orgID := tenant.OrgFrom(r.Context())
	now := time.Now().UTC()
	budgets := []FinOpsBudget{}
	err = tenant.WithReadTx(r.Context(), pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `
SELECT id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
       enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
       created_by, created_at, updated_at
FROM ops.finops_budget
WHERE org_id = $1
ORDER BY created_at DESC, id ASC`, orgID)
		if err != nil {
			return err
		}
		var raw []FinOpsBudget
		for rows.Next() {
			b, serr := scanFinOpsBudget(rows)
			if serr != nil {
				rows.Close()
				return serr
			}
			raw = append(raw, *b)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range raw {
			b := &raw[i]
			since, _ := finOpsPeriodWindow(b.Period, now)
			used, merr := measureFinOpsUsageTx(r.Context(), tx, orgID, b, since)
			if merr != nil {
				return merr
			}
			hydrateBudgetUsage(b, used, now)
			if b.Enabled {
				metrics.SetFinOpsBudgetUtilization(orgID, b.ID, b.ScopeKind, b.ScopeID, b.Metric, b.Period, b.UtilizationRatio)
			}
			budgets = append(budgets, *b)
		}
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"budgets": budgets})
}

type upsertFinOpsBudgetBody struct {
	ID                    string     `json:"id,omitempty"`
	Name                  string     `json:"name"`
	ScopeKind             string     `json:"scopeKind"`
	ScopeID               string     `json:"scopeId"`
	Period                string     `json:"period"`
	Metric                string     `json:"metric"`
	LimitValue            float64    `json:"limitValue"`
	WarnPercent           *int       `json:"warnPercent,omitempty"`
	EnforcementMode       string     `json:"enforcementMode"`
	Enabled               *bool      `json:"enabled,omitempty"`
	OverrideLimitValue    *float64   `json:"overrideLimitValue,omitempty"`
	OverrideExpiresAt     *time.Time `json:"overrideExpiresAt,omitempty"`
	OverrideJustification string     `json:"overrideJustification,omitempty"`
	ClearOverride         bool       `json:"clearOverride,omitempty"`
}

func validateBudgetBody(body *upsertFinOpsBudgetBody) error {
	body.Name = strings.TrimSpace(body.Name)
	body.ScopeKind = strings.ToUpper(strings.TrimSpace(body.ScopeKind))
	body.ScopeID = strings.TrimSpace(body.ScopeID)
	body.Period = strings.ToUpper(strings.TrimSpace(body.Period))
	body.Metric = strings.ToUpper(strings.TrimSpace(body.Metric))
	body.EnforcementMode = strings.ToUpper(strings.TrimSpace(body.EnforcementMode))
	if body.ScopeID == "" {
		body.ScopeID = "*"
	}
	if body.EnforcementMode == "" {
		body.EnforcementMode = FinOpsModeWarnOnly
	}
	if body.Name == "" {
		return apperr.BadRequest("INVALID_BUDGET", "name is required")
	}
	if !validFinOpsScope(body.ScopeKind) {
		return apperr.BadRequest("INVALID_BUDGET", "scopeKind must be ORGANIZATION, ONTOLOGY, AGENT_TYPE, or PIPELINE")
	}
	if !validFinOpsPeriod(body.Period) {
		return apperr.BadRequest("INVALID_BUDGET", "period must be DAILY or MONTHLY")
	}
	if !validFinOpsMetric(body.Metric) {
		return apperr.BadRequest("INVALID_BUDGET", "metric must be AI_COST_CNY, API_CALLS, PIPELINE_DURATION_MS, or COMPUTE_SECONDS")
	}
	if body.LimitValue <= 0 {
		return apperr.BadRequest("INVALID_BUDGET", "limitValue must be > 0")
	}
	if !validFinOpsMode(body.EnforcementMode) {
		return apperr.BadRequest("INVALID_BUDGET", "enforcementMode must be WARN_ONLY or HARD_CAP")
	}
	if body.WarnPercent != nil && (*body.WarnPercent < 1 || *body.WarnPercent > 100) {
		return apperr.BadRequest("INVALID_BUDGET", "warnPercent must be between 1 and 100")
	}
	if body.OverrideLimitValue != nil && !body.ClearOverride {
		if *body.OverrideLimitValue <= 0 {
			return apperr.BadRequest("INVALID_BUDGET_OVERRIDE", "overrideLimitValue must be > 0")
		}
		if body.OverrideExpiresAt == nil || !body.OverrideExpiresAt.After(time.Now().UTC()) {
			return apperr.BadRequest("INVALID_BUDGET_OVERRIDE", "overrideExpiresAt must be a future timestamp")
		}
		if len([]rune(strings.TrimSpace(body.OverrideJustification))) < minFinOpsOverrideJustificationLen {
			return apperr.New(http.StatusPreconditionRequired, "OVERRIDE_JUSTIFICATION_REQUIRED",
				"temporary FinOps budget override requires justification of at least %d characters", minFinOpsOverrideJustificationLen)
		}
	}
	return nil
}

func (h *Handler) upsertFinOpsBudget(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var body upsertFinOpsBudgetBody
	if err := httpx.DecodeJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := validateBudgetBody(&body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	warnPct := 80
	if body.WarnPercent != nil {
		warnPct = *body.WarnPercent
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		id = "fbg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	orgID := tenant.OrgFrom(r.Context())
	actor := principalFrom(r).ID
	var overrideBy, overrideJust string
	var overrideLimit *float64
	var overrideExp *time.Time
	if body.OverrideLimitValue != nil && !body.ClearOverride {
		overrideLimit = body.OverrideLimitValue
		overrideExp = body.OverrideExpiresAt
		overrideJust = strings.TrimSpace(body.OverrideJustification)
		overrideBy = actor
	}

	var saved *FinOpsBudget
	now := time.Now().UTC()
	err = tenant.WithTx(r.Context(), pool, func(tx pgx.Tx) error {
		rec, qerr := scanFinOpsBudget(tx.QueryRow(r.Context(), `
INSERT INTO ops.finops_budget
  (id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
   enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
ON CONFLICT (org_id, scope_kind, scope_id, period, metric) DO UPDATE SET
  name = EXCLUDED.name,
  limit_value = EXCLUDED.limit_value,
  warn_percent = EXCLUDED.warn_percent,
  enforcement_mode = EXCLUDED.enforcement_mode,
  enabled = EXCLUDED.enabled,
  override_limit_value = EXCLUDED.override_limit_value,
  override_expires_at = EXCLUDED.override_expires_at,
  override_justification = EXCLUDED.override_justification,
  override_by = EXCLUDED.override_by,
  updated_at = now()
RETURNING id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
          enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
          created_by, created_at, updated_at`,
			id, orgID, body.Name, body.ScopeKind, body.ScopeID, body.Period, body.Metric,
			body.LimitValue, warnPct, body.EnforcementMode, enabled,
			overrideLimit, overrideExp, overrideJust, overrideBy, actor))
		if qerr != nil {
			return qerr
		}
		since, _ := finOpsPeriodWindow(rec.Period, now)
		used, merr := measureFinOpsUsageTx(r.Context(), tx, orgID, rec, since)
		if merr != nil {
			return merr
		}
		hydrateBudgetUsage(rec, used, now)
		saved = rec
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if saved.Enabled {
		metrics.SetFinOpsBudgetUtilization(orgID, saved.ID, saved.ScopeKind, saved.ScopeID, saved.Metric, saved.Period, saved.UtilizationRatio)
	} else {
		metrics.DeleteFinOpsBudgetUtilization(orgID, saved.ID, saved.ScopeKind, saved.ScopeID, saved.Metric, saved.Period)
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"budget": saved})
}

func (h *Handler) updateFinOpsBudget(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BUDGET_ID", "budget id is required"))
		return
	}
	var patch struct {
		Name                  *string    `json:"name,omitempty"`
		LimitValue            *float64   `json:"limitValue,omitempty"`
		WarnPercent           *int       `json:"warnPercent,omitempty"`
		EnforcementMode       *string    `json:"enforcementMode,omitempty"`
		Enabled               *bool      `json:"enabled,omitempty"`
		OverrideLimitValue    *float64   `json:"overrideLimitValue,omitempty"`
		OverrideExpiresAt     *time.Time `json:"overrideExpiresAt,omitempty"`
		OverrideJustification *string    `json:"overrideJustification,omitempty"`
		ClearOverride         bool       `json:"clearOverride,omitempty"`
	}
	if err := httpx.DecodeJSON(r, &patch); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orgID := tenant.OrgFrom(r.Context())
	actor := principalFrom(r).ID
	now := time.Now().UTC()
	var saved *FinOpsBudget

	err = tenant.WithTx(r.Context(), pool, func(tx pgx.Tx) error {
		cur, qerr := scanFinOpsBudget(tx.QueryRow(r.Context(), `
SELECT id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
       enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
       created_by, created_at, updated_at
FROM ops.finops_budget
WHERE org_id = $1 AND id = $2 FOR UPDATE`, orgID, id))
		if errors.Is(qerr, pgx.ErrNoRows) {
			return apperr.NotFound("FinOps budget %q not found", id)
		}
		if qerr != nil {
			return qerr
		}
		if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
			cur.Name = strings.TrimSpace(*patch.Name)
		}
		if patch.LimitValue != nil {
			if *patch.LimitValue <= 0 {
				return apperr.BadRequest("INVALID_BUDGET", "limitValue must be > 0")
			}
			cur.LimitValue = *patch.LimitValue
		}
		if patch.WarnPercent != nil {
			if *patch.WarnPercent < 1 || *patch.WarnPercent > 100 {
				return apperr.BadRequest("INVALID_BUDGET", "warnPercent must be between 1 and 100")
			}
			cur.WarnPercent = *patch.WarnPercent
		}
		if patch.EnforcementMode != nil {
			mode := strings.ToUpper(strings.TrimSpace(*patch.EnforcementMode))
			if !validFinOpsMode(mode) {
				return apperr.BadRequest("INVALID_BUDGET", "enforcementMode must be WARN_ONLY or HARD_CAP")
			}
			cur.EnforcementMode = mode
		}
		if patch.Enabled != nil {
			cur.Enabled = *patch.Enabled
		}
		if patch.ClearOverride {
			cur.OverrideLimitValue = nil
			cur.OverrideExpiresAt = nil
			cur.OverrideJustification = ""
			cur.OverrideBy = ""
		} else if patch.OverrideLimitValue != nil {
			if *patch.OverrideLimitValue <= 0 {
				return apperr.BadRequest("INVALID_BUDGET_OVERRIDE", "overrideLimitValue must be > 0")
			}
			if patch.OverrideExpiresAt == nil || !patch.OverrideExpiresAt.After(now) {
				return apperr.BadRequest("INVALID_BUDGET_OVERRIDE", "overrideExpiresAt must be a future timestamp")
			}
			just := ""
			if patch.OverrideJustification != nil {
				just = strings.TrimSpace(*patch.OverrideJustification)
			}
			if just == "" {
				just = requestJustificationHeader(r)
			}
			if len([]rune(just)) < minFinOpsOverrideJustificationLen {
				return apperr.New(http.StatusPreconditionRequired, "OVERRIDE_JUSTIFICATION_REQUIRED",
					"temporary FinOps budget override requires justification of at least %d characters", minFinOpsOverrideJustificationLen)
			}
			cur.OverrideLimitValue = patch.OverrideLimitValue
			cur.OverrideExpiresAt = patch.OverrideExpiresAt
			cur.OverrideJustification = just
			cur.OverrideBy = actor
		}
		rec, uerr := scanFinOpsBudget(tx.QueryRow(r.Context(), `
UPDATE ops.finops_budget
SET name = $3, limit_value = $4, warn_percent = $5, enforcement_mode = $6, enabled = $7,
    override_limit_value = $8, override_expires_at = $9, override_justification = $10, override_by = $11,
    updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
          enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
          created_by, created_at, updated_at`,
			orgID, cur.ID, cur.Name, cur.LimitValue, cur.WarnPercent, cur.EnforcementMode, cur.Enabled,
			cur.OverrideLimitValue, cur.OverrideExpiresAt, cur.OverrideJustification, cur.OverrideBy))
		if uerr != nil {
			return uerr
		}
		since, _ := finOpsPeriodWindow(rec.Period, now)
		used, merr := measureFinOpsUsageTx(r.Context(), tx, orgID, rec, since)
		if merr != nil {
			return merr
		}
		hydrateBudgetUsage(rec, used, now)
		saved = rec
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if saved.Enabled {
		metrics.SetFinOpsBudgetUtilization(orgID, saved.ID, saved.ScopeKind, saved.ScopeID, saved.Metric, saved.Period, saved.UtilizationRatio)
	} else {
		metrics.DeleteFinOpsBudgetUtilization(orgID, saved.ID, saved.ScopeKind, saved.ScopeID, saved.Metric, saved.Period)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"budget": saved})
}

func (h *Handler) deleteFinOpsBudget(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	orgID := tenant.OrgFrom(r.Context())
	var deleted *FinOpsBudget
	err = tenant.WithTx(r.Context(), pool, func(tx pgx.Tx) error {
		rec, qerr := scanFinOpsBudget(tx.QueryRow(r.Context(), `
DELETE FROM ops.finops_budget
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent,
          enforcement_mode, enabled, override_limit_value, override_expires_at, override_justification, override_by,
          created_by, created_at, updated_at`, orgID, id))
		if errors.Is(qerr, pgx.ErrNoRows) {
			return apperr.NotFound("FinOps budget %q not found", id)
		}
		if qerr != nil {
			return qerr
		}
		deleted = rec
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	metrics.DeleteFinOpsBudgetUtilization(orgID, deleted.ID, deleted.ScopeKind, deleted.ScopeID, deleted.Metric, deleted.Period)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted.ID})
}

func (h *Handler) listFinOpsBudgetAlerts(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, perr := strconv.Atoi(raw); perr == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	budgetID := strings.TrimSpace(r.URL.Query().Get("budgetId"))
	orgID := tenant.OrgFrom(r.Context())
	alerts := []FinOpsBudgetAlert{}
	err = tenant.WithReadTx(r.Context(), pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `
SELECT a.id, a.org_id, a.budget_id, COALESCE(b.name, ''), COALESCE(b.scope_kind, ''), COALESCE(b.scope_id, ''),
       COALESCE(b.metric, ''), COALESCE(b.period, ''), a.period_key, a.severity,
       a.used_value, a.limit_value, a.utilization_ratio, a.notified_at
FROM ops.finops_budget_alert a
LEFT JOIN ops.finops_budget b ON b.org_id = a.org_id AND b.id = a.budget_id
WHERE a.org_id = $1 AND ($2 = '' OR a.budget_id = $2)
ORDER BY a.notified_at DESC, a.id DESC
LIMIT $3`, orgID, budgetID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var al FinOpsBudgetAlert
			if err := rows.Scan(&al.ID, &al.OrgID, &al.BudgetID, &al.BudgetName, &al.ScopeKind, &al.ScopeID,
				&al.Metric, &al.Period, &al.PeriodKey, &al.Severity,
				&al.UsedValue, &al.LimitValue, &al.UtilizationRatio, &al.NotifiedAt); err != nil {
				return err
			}
			alerts = append(alerts, al)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}

func (h *Handler) evaluateFinOpsBudgets(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := EvaluateFinOpsBudgetsForPool(r.Context(), pool, h.notifySvc)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
