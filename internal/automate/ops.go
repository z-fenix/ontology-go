package automate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// RunHistoryEntry mirrors one row of automate.run_history.
type RunHistoryEntry struct {
	ID             string    `json:"id"`
	Ontology       string    `json:"ontology"`
	AutomationName string    `json:"automationName"`
	TriggerKind    string    `json:"triggerKind"` // EVENT | SCHEDULE | OBJECT_SET | TIMESERIES
	Status         string    `json:"status"`      // SUCCEEDED | PENDING_APPROVAL | FAILED | SKIPPED | DRY_RUN
	ObjectType     string    `json:"objectType,omitempty"`
	PK             string    `json:"pk,omitempty"`
	ActionType     string    `json:"actionType,omitempty"`
	ActionRID      string    `json:"actionRid,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	ErrorMessage   string    `json:"errorMessage,omitempty"`
	CausalDepth    int       `json:"causalDepth"`
	DurationMs     int       `json:"durationMs"`
	ExecutedAt     time.Time `json:"executedAt"`
}

// DeadLetterEntry mirrors one row of automate.dead_letter.
type DeadLetterEntry struct {
	ID             string         `json:"id"`
	Ontology       string         `json:"ontology"`
	AutomationName string         `json:"automationName"`
	TriggerKind    string         `json:"triggerKind"`
	ObjectType     string         `json:"objectType,omitempty"`
	PK             string         `json:"pk,omitempty"`
	ActionType     string         `json:"actionType"`
	RenderedParams map[string]any `json:"renderedParams"`
	ErrorMessage   string         `json:"errorMessage"`
	Attempts       int            `json:"attempts"`
	MaxAttempts    int            `json:"maxAttempts"`
	Status         string         `json:"status"` // PENDING | RETRYING | REPLAYED | DISCARDED
	NextRetryAt    *time.Time     `json:"nextRetryAt,omitempty"`
	LastErrorCode  string         `json:"lastErrorCode,omitempty"`
	Retryable      bool           `json:"retryable"`
	CreatedAt      time.Time      `json:"createdAt"`
	ReplayedAt     *time.Time     `json:"replayedAt,omitempty"`
}

// DryRunMatch describes one candidate object or schedule tick that would fire the automation.
type DryRunMatch struct {
	ObjectType     string         `json:"objectType,omitempty"`
	PK             string         `json:"pk,omitempty"`
	MetricValue    *float64       `json:"metricValue,omitempty"`
	RenderedParams map[string]any `json:"renderedParams,omitempty"`
	Note           string         `json:"note,omitempty"`
}

// DryRunResult summarizes simulating an AutomationType without executing any side effects.
type DryRunResult struct {
	Ontology       string        `json:"ontology"`
	AutomationName string        `json:"automationName"`
	TriggerKind    string        `json:"triggerKind"`
	ActionType     string        `json:"actionType"`
	EvaluationMode string        `json:"evaluationMode,omitempty"` // SQL_AGGREGATE | CEL_SCAN
	EvaluatedCount int           `json:"evaluatedCount"`
	MatchedCount   int           `json:"matchedCount"`
	WouldTrigger   bool          `json:"wouldTrigger"`
	Matches        []DryRunMatch `json:"matches"`
	Summary        string        `json:"summary"`
	NextFireTimes  []time.Time   `json:"nextFireTimes,omitempty"`
}

// TriggerKindOf classifies an AutomationType's trigger block.
func TriggerKindOf(at *spec.AutomationType) string {
	switch {
	case at.Trigger.Event != nil:
		return "EVENT"
	case at.Trigger.Schedule != nil:
		return "SCHEDULE"
	case at.Trigger.ObjectSet != nil:
		return "OBJECT_SET"
	case at.Trigger.TimeSeries != nil:
		return "TIMESERIES"
	default:
		return "EVENT"
	}
}

// EvaluateObjectSetTransition checks whether an outbox edit causes an object to enter (ADDED)
// or leave (REMOVED) a CEL-defined ObjectSet.
func EvaluateObjectSetTransition(cc *conditionCache, at *spec.AutomationType, ev Event) (bool, error) {
	return EvaluateObjectSetTransitionInOntology(nil, cc, at, ev)
}

// EvaluateObjectSetTransitionInOntology checks whether an outbox edit causes an object (concrete
// ObjectType or any type implementing trigger.objectSet.interfaceType) to enter or leave a CEL-defined ObjectSet.
func EvaluateObjectSetTransitionInOntology(ont *spec.CompiledOntology, cc *conditionCache, at *spec.AutomationType, ev Event) (bool, error) {
	tr := at.Trigger.ObjectSet
	if tr == nil || !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, ev.ObjectType) {
		return false, nil
	}
	mode := strings.ToUpper(tr.Mode)
	if mode != "ADDED" && mode != "REMOVED" {
		return false, nil
	}
	curMatch := false
	if ev.Op != "DELETE" {
		ok, err := cc.eval(at.APIName, tr.Condition, ev.Object)
		if err != nil {
			return false, err
		}
		curMatch = ok
	}
	prevMatch := false
	if ev.Op != "CREATE" && len(ev.Previous) > 0 {
		ok, err := cc.eval(at.APIName, tr.Condition, ev.Previous)
		if err != nil {
			return false, err
		}
		prevMatch = ok
	}
	if mode == "ADDED" {
		return !prevMatch && curMatch, nil
	}
	return prevMatch && !curMatch, nil
}

// CompareThreshold evaluates val <op> threshold for gt/gte/lt/lte/eq.
func CompareThreshold(val float64, op string, threshold float64) bool {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "gt":
		return val > threshold
	case "gte":
		return val >= threshold
	case "lt":
		return val < threshold
	case "lte":
		return val <= threshold
	case "eq":
		return math.Abs(val-threshold) < 1e-9
	default:
		return false
	}
}

// RecordRunHistory inserts one entry into automate.run_history under tenant RLS.
func RecordRunHistory(ctx context.Context, pool *pgxpool.Pool, entry RunHistoryEntry) error {
	if pool == nil {
		return nil
	}
	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error { return insertRunHistory(ctx, tx, entry) })
}

func insertRunHistory(ctx context.Context, tx pgx.Tx, entry RunHistoryEntry) error {
	if entry.ID == "" {
		entry.ID = newAutoID("arun")
	}
	_, err := tx.Exec(ctx, `
INSERT INTO automate.run_history
  (id, org_id, ontology, automation_name, trigger_kind, status, object_type, pk, action_type, action_rid, summary, error_message, causal_depth, duration_ms)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		entry.ID, tenant.OrgFrom(ctx), entry.Ontology, entry.AutomationName, entry.TriggerKind, entry.Status,
		entry.ObjectType, entry.PK, entry.ActionType, entry.ActionRID, entry.Summary, entry.ErrorMessage,
		entry.CausalDepth, entry.DurationMs,
	)
	if err == nil && entry.Status != "" {
		metrics.CountAutomateRun(entry.Status)
	}
	return err
}

// ListRunHistory lists recent automation executions for the active tenant and ontology.
func ListRunHistory(ctx context.Context, pool *pgxpool.Pool, ontology, automationName string, limit int) ([]RunHistoryEntry, error) {
	if pool == nil {
		return []RunHistoryEntry{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(automationName) != "" {
		query = `
SELECT id, ontology, automation_name, trigger_kind, status, object_type, pk, action_type,
       action_rid, summary, error_message, causal_depth, duration_ms, executed_at
FROM automate.run_history
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3
ORDER BY executed_at DESC LIMIT $4`
		args = []any{orgID, ontology, automationName, limit}
	} else {
		query = `
SELECT id, ontology, automation_name, trigger_kind, status, object_type, pk, action_type,
       action_rid, summary, error_message, causal_depth, duration_ms, executed_at
FROM automate.run_history
WHERE org_id = $1 AND ontology = $2
ORDER BY executed_at DESC LIMIT $3`
		args = []any{orgID, ontology, limit}
	}
	return tenantRows(ctx, pool, query, args, func(row pgx.CollectableRow) (e RunHistoryEntry, err error) {
		err = row.Scan(&e.ID, &e.Ontology, &e.AutomationName, &e.TriggerKind, &e.Status,
			&e.ObjectType, &e.PK, &e.ActionType, &e.ActionRID, &e.Summary, &e.ErrorMessage,
			&e.CausalDepth, &e.DurationMs, &e.ExecutedAt)
		return e, err
	})
}

// tenantRows runs query for the tenant of ctx and returns its rows, never nil.
func tenantRows[T any](ctx context.Context, pool *pgxpool.Pool, query string, args []any, scan pgx.RowToFunc[T]) ([]T, error) {
	out := []T{}
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		out, err = pgx.AppendRows(out, rows, scan)
		return err
	})
	return out, err
}

func scanDeadLetter(row pgx.CollectableRow) (d DeadLetterEntry, err error) {
	var raw []byte
	if err := row.Scan(&d.ID, &d.Ontology, &d.AutomationName, &d.TriggerKind,
		&d.ObjectType, &d.PK, &d.ActionType, &raw, &d.ErrorMessage,
		&d.Attempts, &d.MaxAttempts, &d.Status, &d.NextRetryAt, &d.LastErrorCode, &d.Retryable,
		&d.CreatedAt, &d.ReplayedAt); err != nil {
		return d, err
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 1
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &d.RenderedParams)
	}
	return d, nil
}

// RecordDeadLetter inserts a failed automation action invocation into automate.dead_letter.
func RecordDeadLetter(ctx context.Context, pool *pgxpool.Pool, entry DeadLetterEntry) (*DeadLetterEntry, error) {
	if pool == nil {
		return &entry, nil
	}
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error { return insertDeadLetter(ctx, tx, &entry) })
	if err != nil {
		return nil, err
	}
	return &entry, nil
}

func insertDeadLetter(ctx context.Context, tx pgx.Tx, entry *DeadLetterEntry) error {
	if entry.ID == "" {
		entry.ID = newAutoID("adlq")
	}
	if entry.Status == "" {
		entry.Status = "PENDING"
	}
	if entry.Attempts <= 0 {
		entry.Attempts = 1
	}
	if entry.MaxAttempts <= 0 {
		entry.MaxAttempts = 1
	}
	rawParams, err := json.Marshal(entry.RenderedParams)
	if err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO automate.dead_letter
  (id, org_id, ontology, automation_name, trigger_kind, object_type, pk, action_type, rendered_params,
   error_message, attempts, max_attempts, status, next_retry_at, last_error_code, retryable)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
RETURNING created_at`,
		entry.ID, tenant.OrgFrom(ctx), entry.Ontology, entry.AutomationName, entry.TriggerKind,
		entry.ObjectType, entry.PK, entry.ActionType, rawParams, entry.ErrorMessage,
		entry.Attempts, entry.MaxAttempts, entry.Status, entry.NextRetryAt, entry.LastErrorCode, entry.Retryable,
	).Scan(&entry.CreatedAt); err != nil {
		return err
	}
	metrics.CountAutomateDLQ()
	return nil
}

// ListDeadLetters returns dead-letter entries for the active tenant and ontology.
func ListDeadLetters(ctx context.Context, pool *pgxpool.Pool, ontology, status string, limit int) ([]DeadLetterEntry, error) {
	if pool == nil {
		return []DeadLetterEntry{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(status) != "" {
		query = `
SELECT id, ontology, automation_name, trigger_kind, object_type, pk, action_type,
       rendered_params, error_message, attempts, max_attempts, status,
       next_retry_at, last_error_code, retryable, created_at, replayed_at
FROM automate.dead_letter
WHERE org_id = $1 AND ontology = $2 AND status = $3
ORDER BY created_at DESC LIMIT $4`
		args = []any{orgID, ontology, strings.ToUpper(status), limit}
	} else {
		query = `
SELECT id, ontology, automation_name, trigger_kind, object_type, pk, action_type,
       rendered_params, error_message, attempts, max_attempts, status,
       next_retry_at, last_error_code, retryable, created_at, replayed_at
FROM automate.dead_letter
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC LIMIT $3`
		args = []any{orgID, ontology, limit}
	}
	return tenantRows(ctx, pool, query, args, scanDeadLetter)
}

// GetDeadLetter loads one dead-letter entry by ID under tenant RLS.
func GetDeadLetter(ctx context.Context, pool *pgxpool.Pool, ontology, id string) (*DeadLetterEntry, error) {
	found, err := tenantRows(ctx, pool, `
SELECT id, ontology, automation_name, trigger_kind, object_type, pk, action_type,
       rendered_params, error_message, attempts, max_attempts, status,
       next_retry_at, last_error_code, retryable, created_at, replayed_at
FROM automate.dead_letter
WHERE org_id = $1 AND ontology = $2 AND id = $3`, []any{tenant.OrgFrom(ctx), ontology, id}, scanDeadLetter)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, pgx.ErrNoRows
	}
	return &found[0], nil
}

// UpdateDeadLetterStatus marks one DLQ entry REPLAYED, DISCARDED, or increments failed attempt.
func UpdateDeadLetterStatus(ctx context.Context, pool *pgxpool.Pool, ontology, id, status, errMsg string) error {
	orgID := tenant.OrgFrom(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	var q string
	var args []any
	if status == "REPLAYED" {
		q = `UPDATE automate.dead_letter SET status = 'REPLAYED', attempts = attempts + 1, error_message = '', last_error_code = '', next_retry_at = NULL, replayed_at = now() WHERE org_id = $1 AND ontology = $2 AND id = $3`
		args = []any{orgID, ontology, id}
	} else if status == "DISCARDED" {
		q = `UPDATE automate.dead_letter SET status = 'DISCARDED', next_retry_at = NULL WHERE org_id = $1 AND ontology = $2 AND id = $3`
		args = []any{orgID, ontology, id}
	} else {
		q = `UPDATE automate.dead_letter SET status = 'PENDING', attempts = attempts + 1, error_message = $1, next_retry_at = NULL WHERE org_id = $2 AND ontology = $3 AND id = $4`
		args = []any{errMsg, orgID, ontology, id}
	}
	ct, err := tx.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return tx.Commit(ctx)
}

// DryRunObjects simulates an AutomationType against a slice of candidate objects without invoking side effects.
func DryRunObjects(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, candidates []*objstore.Object, series SeriesReader) (*DryRunResult, error) {
	return DryRunWithStore(ctx, ont, at, nil, candidates, series)
}

// DryRunWithStore simulates an AutomationType, pushing OBJECT_SET THRESHOLD rules down to
// objects.Aggregate SQL COUNT(*) whenever the CEL condition translates to objstore.Where.
func DryRunWithStore(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, objects *objstore.Store, candidates []*objstore.Object, series SeriesReader) (*DryRunResult, error) {
	cc, err := newConditionCache()
	if err != nil {
		return nil, err
	}
	kind := TriggerKindOf(at)
	actionLabel := at.Action.Type
	if actionLabel == "" && at.Effect != nil && at.Effect.AgentTask != nil {
		actionLabel = "agentTask:" + at.Effect.AgentTask.GuardrailMode
	}
	res := &DryRunResult{
		Ontology:       ont.APIName,
		AutomationName: at.APIName,
		TriggerKind:    kind,
		ActionType:     actionLabel,
		Matches:        []DryRunMatch{},
	}

	switch kind {
	case "SCHEDULE":
		parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
		sched, perr := parser.Parse(at.Trigger.Schedule.Cron)
		if perr != nil {
			return nil, perr
		}
		loc := time.UTC
		if at.Trigger.Schedule.Timezone != "" {
			if l, lerr := time.LoadLocation(at.Trigger.Schedule.Timezone); lerr == nil {
				loc = l
			}
		}
		cur := time.Now().In(loc)
		for i := 0; i < 3; i++ {
			cur = sched.Next(cur)
			res.NextFireTimes = append(res.NextFireTimes, cur.UTC())
		}
		params, _ := renderParams(at.Action.Parameters, map[string]any{"now": time.Now().UTC().Format(time.RFC3339)})
		res.EvaluatedCount = 1
		res.MatchedCount = 1
		res.WouldTrigger = at.Enabled
		res.Matches = append(res.Matches, DryRunMatch{
			RenderedParams: params,
			Note:           fmt.Sprintf("Cron %q next fire at %s", at.Trigger.Schedule.Cron, res.NextFireTimes[0].Format(time.RFC3339)),
		})
		res.Summary = fmt.Sprintf("Schedule %q active; next trigger at %s", at.Trigger.Schedule.Cron, res.NextFireTimes[0].Format(time.RFC3339))
		return res, nil

	case "EVENT":
		tr := at.Trigger.Event
		subjectLabel := tr.ObjectType
		if subjectLabel == "" {
			subjectLabel = "@" + tr.InterfaceType
		}
		for _, obj := range candidates {
			objType := obj.Ref.Type
			if objType == "" {
				objType = tr.ObjectType
			}
			res.EvaluatedCount++
			ev := Event{ObjectType: objType, PK: obj.Ref.PK, Op: tr.On, Source: objstore.OutboxSourceAction, Object: obj.Props}
			ok, cerr := cc.evalEvent(at.APIName, tr.Condition, ev)
			if cerr != nil {
				return nil, cerr
			}
			if ok {
				res.MatchedCount++
				params, _ := renderParams(at.Action.Parameters, eventVars(ev))
				bindPolymorphicActionParams(ont, at, objType, obj.Ref.PK, params)
				if len(res.Matches) < 25 {
					res.Matches = append(res.Matches, DryRunMatch{
						ObjectType:     objType,
						PK:             obj.Ref.PK,
						RenderedParams: params,
					})
				}
			}
		}
		res.WouldTrigger = res.MatchedCount > 0
		res.Summary = fmt.Sprintf("Matched %d / %d %s objects against event condition", res.MatchedCount, res.EvaluatedCount, subjectLabel)
		return res, nil

	case "OBJECT_SET":
		tr := at.Trigger.ObjectSet
		subjectLabel := tr.ObjectType
		if subjectLabel == "" {
			subjectLabel = "@" + tr.InterfaceType
		}
		targetTypes := targetObjectTypesFor(ont, tr.ObjectType, tr.InterfaceType)
		if tr.Mode == "THRESHOLD" && objects != nil && len(targetTypes) > 0 {
			canPushdown := true
			wheres := make(map[string]*objstore.Where, len(targetTypes))
			for _, tn := range targetTypes {
				ot := ont.ObjectTypes[tn]
				if ot == nil || ot.IsVirtual() {
					canPushdown = false
					break
				}
				w, ok := TranslateConditionToWhere(ot, tr.Condition)
				if !ok {
					canPushdown = false
					break
				}
				wheres[tn] = w
			}
			if canPushdown {
				matched := 0
				evaluated := 0
				for _, tn := range targetTypes {
					rows, _, aggErr := objects.Aggregate(ctx, ont, tn, objstore.AggQuery{
						Where:   wheres[tn],
						Metrics: []objstore.Metric{{Op: "count", Name: "n"}},
					})
					if aggErr != nil {
						return nil, aggErr
					}
					totalRows, _, _ := objects.Aggregate(ctx, ont, tn, objstore.AggQuery{
						Metrics: []objstore.Metric{{Op: "count", Name: "n"}},
					})
					matched += extractAggCount(rows)
					evaluated += extractAggCount(totalRows)
				}
				if evaluated < matched {
					evaluated = matched
				}
				res.EvaluationMode = EvalModeSQLAggregate
				res.EvaluatedCount = evaluated
				res.MatchedCount = matched
				if tr.ThresholdValue != nil {
					res.WouldTrigger = CompareThreshold(float64(matched), tr.ThresholdOp, float64(*tr.ThresholdValue))
					res.Summary = fmt.Sprintf("SQL COUNT(*) ObjectSet size %d (threshold %s %d) -> trigger=%v",
						matched, tr.ThresholdOp, *tr.ThresholdValue, res.WouldTrigger)
				}
				for _, tn := range targetTypes {
					if len(res.Matches) >= 25 {
						break
					}
					if sample, _, sErr := objects.Search(ctx, ont, tn, objstore.SearchQuery{Where: wheres[tn], Limit: 25 - len(res.Matches)}); sErr == nil {
						for _, obj := range sample {
							ev := Event{ObjectType: tn, PK: obj.Ref.PK, Op: "MODIFY", Object: obj.Props}
							params, _ := renderParams(at.Action.Parameters, eventVars(ev))
							bindPolymorphicActionParams(ont, at, tn, obj.Ref.PK, params)
							res.Matches = append(res.Matches, DryRunMatch{
								ObjectType:     tn,
								PK:             obj.Ref.PK,
								RenderedParams: params,
								Note:           "ObjectSet member (THRESHOLD/SQL_AGGREGATE)",
							})
						}
					}
				}
				return res, nil
			}
		}
		res.EvaluationMode = EvalModeCELScan
		var set setEvaluation
		for _, obj := range candidates {
			objType := obj.Ref.Type
			if objType == "" {
				objType = tr.ObjectType
			}
			if set.add(cc, at, obj.Props) {
				ev := Event{ObjectType: objType, PK: obj.Ref.PK, Op: "MODIFY", Object: obj.Props}
				params, _ := renderParams(at.Action.Parameters, eventVars(ev))
				bindPolymorphicActionParams(ont, at, objType, obj.Ref.PK, params)
				if len(res.Matches) < 25 {
					res.Matches = append(res.Matches, DryRunMatch{
						ObjectType:     objType,
						PK:             obj.Ref.PK,
						RenderedParams: params,
						Note:           "ObjectSet member (" + tr.Mode + ")",
					})
				}
			}
		}
		if err := set.check(); err != nil {
			return nil, err
		}
		res.EvaluatedCount, res.MatchedCount = set.evaluated, set.matched
		if tr.Mode == "THRESHOLD" && tr.ThresholdValue != nil {
			res.WouldTrigger = set.reached(tr)
			res.Summary = fmt.Sprintf("ObjectSet size %d (threshold %s %d) -> trigger=%v",
				res.MatchedCount, tr.ThresholdOp, *tr.ThresholdValue, res.WouldTrigger)
		} else {
			res.WouldTrigger = res.MatchedCount > 0
			res.Summary = fmt.Sprintf("ObjectSet (%s) contains %d / %d matching %s objects",
				tr.Mode, res.MatchedCount, res.EvaluatedCount, subjectLabel)
		}
		return res, nil

	case "TIMESERIES":
		tr := at.Trigger.TimeSeries
		unread, unreadErr := 0, error(nil)
		for _, obj := range candidates {
			res.EvaluatedCount++
			val, hasVal, ferr := series.metric(ctx, ont, obj, tr)
			if ferr != nil {
				unread++
				unreadErr = ferr
			}
			if ferr != nil || !hasVal {
				continue
			}
			if CompareThreshold(val, tr.Op, tr.Threshold) {
				res.MatchedCount++
				ev := Event{ObjectType: tr.ObjectType, PK: obj.Ref.PK, Op: "MODIFY", Object: obj.Props}
				vars := eventVars(ev)
				vars["metricValue"] = val
				params, _ := renderParams(at.Action.Parameters, vars)
				vCopy := math.Round(val*100) / 100
				if len(res.Matches) < 25 {
					res.Matches = append(res.Matches, DryRunMatch{
						ObjectType:     tr.ObjectType,
						PK:             obj.Ref.PK,
						MetricValue:    &vCopy,
						RenderedParams: params,
						Note:           fmt.Sprintf("%s(%s)=%.2f %s %.2f", tr.Agg, tr.Property, vCopy, tr.Op, tr.Threshold),
					})
				}
			}
		}
		res.WouldTrigger = res.MatchedCount > 0
		res.Summary = fmt.Sprintf("Evaluated %d %s series; %d breached %s(%s) %s %.2f",
			res.EvaluatedCount, tr.ObjectType, res.MatchedCount, tr.Agg, tr.Property, tr.Op, tr.Threshold)
		if unread > 0 {
			res.Summary += fmt.Sprintf("; %d could not be read: %v", unread, unreadErr)
		}
		return res, nil
	}
	return res, errors.New("unsupported trigger kind")
}

func newAutoID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
