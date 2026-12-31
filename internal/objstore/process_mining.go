package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxProcessCases bounds the number of visible objects evaluated in a single process mining query.
	MaxProcessCases = 50000
	// MaxProcessEvents bounds the number of state snapshot events scanned in a single process mining query.
	MaxProcessEvents = 500000
	// DefaultProcessTopVariants is the default maximum number of path variants returned.
	DefaultProcessTopVariants = 10
	// MaxProcessTopVariants bounds the maximum number of path variants returned.
	MaxProcessTopVariants = 50
	// MaxProcessStages caps how many interlinked object stages can be chained in one process mining query.
	MaxProcessStages = 6
	// MaxProcessRootCauseDimensions caps how many attribution dimensions can be requested in one query.
	MaxProcessRootCauseDimensions = 10
	// MaxRootCauseValuesPerDimension bounds attribution rows emitted per dimension.
	MaxRootCauseValuesPerDimension = 25
)

// ErrProcessWindowTooLarge is returned when a process mining query exceeds MaxProcessCases or MaxProcessEvents.
var ErrProcessWindowTooLarge = errors.New("process mining query exceeds window limits")

// ProcessStageSpec declares one object stage in an interlinked multi-object process mining query.
type ProcessStageSpec struct {
	ObjectType     string   `json:"objectType"`
	StateProperty  string   `json:"stateProperty,omitempty"`
	LinkFromPrev   string   `json:"linkFromPrev,omitempty"`
	TerminalStates []string `json:"terminalStates,omitempty"`
}

// ProcessStageFunnelStep summarizes conversion and cross-object handoff wait times for one stage.
type ProcessStageFunnelStep struct {
	StageIndex               int     `json:"stageIndex"`
	ObjectType               string  `json:"objectType"`
	StateProperty            string  `json:"stateProperty,omitempty"`
	LinkFromPrev             string  `json:"linkFromPrev,omitempty"`
	ReachedCases             int64   `json:"reachedCases"`
	ConversionFromStart      float64 `json:"conversionFromStart"`
	ConversionFromPrev       float64 `json:"conversionFromPrev"`
	MedianHandoffWaitSeconds float64 `json:"medianHandoffWaitSeconds"`
	P90HandoffWaitSeconds    float64 `json:"p90HandoffWaitSeconds"`
	P95HandoffWaitSeconds    float64 `json:"p95HandoffWaitSeconds"`
	MedianStageDwellSeconds  float64 `json:"medianStageDwellSeconds"`
}

// ProcessRootCauseAttribution ranks discrete dimension values by slow/non-compliant risk Lift Ratio.
type ProcessRootCauseAttribution struct {
	Dimension             string  `json:"dimension"`
	Value                 string  `json:"value"`
	SupportCount          int64   `json:"supportCount"`
	SupportShare          float64 `json:"supportShare"`
	ViolatedCount         int64   `json:"violatedCount"`
	ViolationRate         float64 `json:"violationRate"`
	BaselineViolationRate float64 `json:"baselineViolationRate"`
	LiftRatio             float64 `json:"liftRatio"`
	MedianCycleSeconds    float64 `json:"medianCycleSeconds"`
}

// ProcessFlowQuery configures a SQL-pushed state-machine process mining query over obj_history.object_snapshot.
type ProcessFlowQuery struct {
	ObjectType          string
	StateProperty       string
	Set                 *ObjectSetDef
	Stages              []ProcessStageSpec
	RootCauseDimensions []string
	From                time.Time
	To                  time.Time
	SLAThresholdSeconds float64
	TopVariants         int
	MaxCases            int
	MaxEvents           int
	TerminalStates      []string
	Vis                 VisMap
}

// ProcessFlowNode summarizes dwell times, active WIP, and SLA breach metrics for one lifecycle state.
type ProcessFlowNode struct {
	State           string  `json:"state"`
	EnteredCount    int64   `json:"enteredCount"`
	CurrentWIPCount int64   `json:"currentWipCount"`
	AvgDwellSeconds float64 `json:"avgDwellSeconds"`
	P50DwellSeconds float64 `json:"p50DwellSeconds"`
	P90DwellSeconds float64 `json:"p90DwellSeconds"`
	P95DwellSeconds float64 `json:"p95DwellSeconds"`
	SLABreachCount  int64   `json:"slaBreachCount"`
	SLABreachRate   float64 `json:"slaBreachRate"`
	IsTerminal      bool    `json:"isTerminal"`
}

// ProcessFlowEdge summarizes directed state transitions, including dynamic loopback rework detection.
type ProcessFlowEdge struct {
	FromState               string  `json:"fromState"`
	ToState                 string  `json:"toState"`
	Count                   int64   `json:"count"`
	Ratio                   float64 `json:"ratio"`
	MedianTransitionSeconds float64 `json:"medianTransitionSeconds"`
	AvgTransitionSeconds    float64 `json:"avgTransitionSeconds"`
	P90TransitionSeconds    float64 `json:"p90TransitionSeconds"`
	SLABreachCount          int64   `json:"slaBreachCount"` // transitions that took longer than slaThresholdSeconds
	IsRework                bool    `json:"isRework"`
	IsCrossObject           bool    `json:"isCrossObject,omitempty"`
}

// ProcessFlowVariant summarizes one distinct end-to-end state sequence path.
type ProcessFlowVariant struct {
	Path                  []string `json:"path"`
	CaseCount             int64    `json:"caseCount"`
	Share                 float64  `json:"share"`
	MedianEndToEndSeconds float64  `json:"medianEndToEndSeconds"`
	SamplePKs             []string `json:"samplePks"`
}

// ProcessFlowSummary aggregates top-level process throughput, cycle time, and rework indicators.
type ProcessFlowSummary struct {
	TotalCases         int64   `json:"totalCases"`
	TotalTransitions   int64   `json:"totalTransitions"`
	ReworkRate         float64 `json:"reworkRate"`
	AvgCycleSeconds    float64 `json:"avgCycleSeconds"`
	MedianCycleSeconds float64 `json:"medianCycleSeconds"`
	P50CycleSeconds    float64 `json:"p50CycleSeconds"`
	P90CycleSeconds    float64 `json:"p90CycleSeconds"`
	P95CycleSeconds    float64 `json:"p95CycleSeconds"`
	ViolatedCases      int64   `json:"violatedCases"`
	ViolationRate      float64 `json:"violationRate"`
	ScenarioID         string  `json:"scenarioId,omitempty"`
}

// ProcessFlowResult is the complete output of a state-machine process mining query.
type ProcessFlowResult struct {
	Nodes                 []ProcessFlowNode             `json:"nodes"`
	Edges                 []ProcessFlowEdge             `json:"edges"`
	TopVariants           []ProcessFlowVariant          `json:"topVariants"`
	StageFunnel           []ProcessStageFunnelStep      `json:"stageFunnel,omitempty"`
	RootCauseAttributions []ProcessRootCauseAttribution `json:"rootCauseAttributions,omitempty"`
	Summary               ProcessFlowSummary            `json:"summary"`
}

func emptyProcessFlowResult(scenarioID string) *ProcessFlowResult {
	return &ProcessFlowResult{
		Nodes:       []ProcessFlowNode{},
		Edges:       []ProcessFlowEdge{},
		TopVariants: []ProcessFlowVariant{},
		Summary: ProcessFlowSummary{
			ScenarioID: scenarioID,
		},
	}
}

func normalizeProcessFlowQuery(q ProcessFlowQuery) (ProcessFlowQuery, error) {
	if len(q.Stages) > MaxProcessStages {
		return q, fmt.Errorf("%w: stages exceeds maximum %d", ErrInvalidQuery, MaxProcessStages)
	}
	if len(q.RootCauseDimensions) > MaxProcessRootCauseDimensions {
		return q, fmt.Errorf("%w: rootCauseDimensions exceeds maximum %d", ErrInvalidQuery, MaxProcessRootCauseDimensions)
	}
	if len(q.Stages) > 0 && strings.TrimSpace(q.ObjectType) == "" {
		q.ObjectType = strings.TrimSpace(q.Stages[0].ObjectType)
	}
	if strings.TrimSpace(q.ObjectType) == "" {
		return q, fmt.Errorf("%w: objectType is required", ErrInvalidQuery)
	}
	if len(q.Stages) == 0 && strings.TrimSpace(q.StateProperty) == "" {
		return q, fmt.Errorf("%w: stateProperty is required", ErrInvalidQuery)
	}
	if q.Set == nil {
		q.Set = &ObjectSetDef{Base: &BaseObjectSet{ObjectType: q.ObjectType}}
	}
	if q.To.IsZero() {
		q.To = time.Now().UTC()
	} else {
		q.To = q.To.UTC()
	}
	if q.From.IsZero() {
		q.From = q.To.Add(-90 * 24 * time.Hour)
	} else {
		q.From = q.From.UTC()
	}
	if !q.From.Before(q.To) {
		return q, fmt.Errorf("%w: from timestamp must be strictly before to timestamp", ErrInvalidQuery)
	}
	if q.SLAThresholdSeconds < 0 {
		return q, fmt.Errorf("%w: slaThresholdSeconds must be >= 0", ErrInvalidQuery)
	}
	if q.TopVariants <= 0 {
		q.TopVariants = DefaultProcessTopVariants
	}
	if q.TopVariants > MaxProcessTopVariants {
		q.TopVariants = MaxProcessTopVariants
	}
	if q.MaxCases <= 0 || q.MaxCases > MaxProcessCases {
		q.MaxCases = MaxProcessCases
	}
	if q.MaxEvents <= 0 || q.MaxEvents > MaxProcessEvents {
		q.MaxEvents = MaxProcessEvents
	}
	return q, nil
}

func processRefNow(q ProcessFlowQuery, now time.Time) time.Time {
	ref := now.UTC()
	if ref.After(q.To) {
		ref = q.To
	}
	if ref.Before(q.From) {
		ref = q.To
	}
	return ref
}

func scenarioStateEvents(ov *ScenarioOverlay, objType, stateProp string) (pks []string, states []string, seqs []int64) {
	if ov == nil || len(ov.Objects[objType]) == 0 {
		return nil, nil, nil
	}
	byPK := ov.Objects[objType]
	sorted := make([]string, 0, len(byPK))
	for pk := range byPK {
		sorted = append(sorted, pk)
	}
	sort.Strings(sorted)
	const baseScenarioSeq int64 = 9000000000000000000
	for i, pk := range sorted {
		item := byPK[pk]
		if item.Deleted {
			continue
		}
		var rawVal any
		if item.FullProps != nil {
			rawVal = item.FullProps[stateProp]
		}
		if rawVal == nil && item.PropsDelta != nil {
			rawVal = item.PropsDelta[stateProp]
		}
		stateStr := strings.TrimSpace(fmt.Sprint(rawVal))
		if rawVal == nil || stateStr == "" || stateStr == "<nil>" {
			continue
		}
		pks = append(pks, pk)
		states = append(states, stateStr)
		seqs = append(seqs, baseScenarioSeq+int64(i))
	}
	return pks, states, seqs
}

func compileProcessEventsCTE(ctx context.Context, ont *spec.CompiledOntology, q ProcessFlowQuery, ov *ScenarioOverlay, refNow time.Time) (*builder, string, error) {
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	keysSQL, target, err := compileSetKeysSQL(b, q.Set, 0, nil)
	if err != nil {
		return nil, "", err
	}
	if target.Kind != SetTargetObject || target.Name != q.ObjectType {
		return nil, "", fmt.Errorf("%w: process mining objectSet must target materialized object type %q", ErrInvalidQuery, q.ObjectType)
	}
	orgID := b.orgID
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	apiNames := []string{q.ObjectType}
	if ot := ont.ObjectTypes[q.ObjectType]; ot != nil {
		apiNames = ot.AllAPINames()
	}
	statePropArg := b.raw(q.StateProperty, "::text")
	orgArg := b.raw(orgID, "::text")
	ontArg := b.raw(ont.APIName, "::text")
	typesArg := b.raw(apiNames, "::text[]")
	fromArg := b.raw(q.From, "::timestamptz")
	toArg := b.raw(q.To, "::timestamptz")

	markCond := ""
	if b.enforceMarkings {
		callerMarks := b.markings
		if callerMarks == nil {
			callerMarks = []string{}
		}
		markArg := b.raw(callerMarks, "::text[]")
		markCond = " AND " + dualModeMarkingsSQL(`COALESCE(h.after_markings, '{}'::text[])`, markArg)
	}

	histCTE := fmt.Sprintf(`visible_cases AS (
	SELECT DISTINCT "_pk" AS pk FROM %s AS vis
),
hist_events AS (
	SELECT
		h.pk,
		btrim(h.after_props ->> %s)::text AS state,
		h.recorded_at AS ts,
		h.id::bigint AS seq
	FROM obj_history.object_snapshot h
	JOIN visible_cases vc ON vc.pk = h.pk
	WHERE h.org_id = %s
	  AND h.ontology = %s
	  AND h.object_type = ANY(%s)
	  AND h.recorded_at >= %s
	  AND h.recorded_at <= %s
	  AND h.op <> 'DELETE'
	  AND NULLIF(btrim(h.after_props ->> %s), '') IS NOT NULL%s
)`, keysSQL, statePropArg, orgArg, ontArg, typesArg, fromArg, toArg, statePropArg, markCond)

	scPKs, scStates, scSeqs := scenarioStateEvents(ov, q.ObjectType, q.StateProperty)
	if len(scPKs) > 0 {
		scTSArg := b.raw(refNow, "::timestamptz")
		scPKArg := b.raw(scPKs, "::text[]")
		scStateArg := b.raw(scStates, "::text[]")
		scSeqArg := b.raw(scSeqs, "::bigint[]")
		cte := histCTE + fmt.Sprintf(`,
scenario_raw AS (
	SELECT
		u.pk,
		u.state,
		GREATEST(%s, COALESCE((SELECT MAX(he.ts) FROM hist_events he WHERE he.pk = u.pk), %s)) AS ts,
		u.seq
	FROM unnest(%s, %s, %s) AS u(pk, state, seq)
	JOIN visible_cases vc ON vc.pk = u.pk
),
raw_events AS (
	SELECT pk, state, ts, seq FROM hist_events
	UNION ALL
	SELECT pk, state, ts, seq FROM scenario_raw
)`, scTSArg, scTSArg, scPKArg, scStateArg, scSeqArg)
		return b, cte, nil
	}

	cte := histCTE + `,
raw_events AS (
	SELECT pk, state, ts, seq FROM hist_events
)`
	return b, cte, nil
}

// CompileProcessFlowSQL builds the parameterized PostgreSQL window-function analytics SQL for ProcessFlowQuery.
func CompileProcessFlowSQL(ctx context.Context, ont *spec.CompiledOntology, q ProcessFlowQuery, ov *ScenarioOverlay, now time.Time) (string, []any, error) {
	q, err := normalizeProcessFlowQuery(q)
	if err != nil {
		return "", nil, err
	}
	refNow := processRefNow(q, now)
	b, eventsCTE, err := compileProcessEventsCTE(ctx, ont, q, ov, refNow)
	if err != nil {
		return "", nil, err
	}
	termStates := q.TerminalStates
	if termStates == nil {
		termStates = []string{}
	}
	termArg := b.raw(termStates, "::text[]")
	refNowArg := b.raw(refNow, "::timestamptz")
	slaArg := b.raw(q.SLAThresholdSeconds, "::float8")

	sql := fmt.Sprintf(`WITH %s,
dedup_events AS (
	SELECT pk, state, ts, seq
	FROM (
		SELECT
			pk,
			state,
			ts,
			seq,
			LAG(state) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS prev_state
		FROM raw_events
	) r
	WHERE prev_state IS NULL OR prev_state <> state
),
ordered_steps AS (
	SELECT
		pk,
		state,
		ts,
		ROW_NUMBER() OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS step_no,
		COUNT(*) OVER (PARTITION BY pk) AS total_steps,
		LEAD(state) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS next_state,
		LEAD(ts) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS next_ts,
		ARRAY_AGG(state) OVER (
			PARTITION BY pk ORDER BY ts ASC, seq ASC
			ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
		) AS prior_states
	FROM dedup_events
),
enriched_steps AS (
	SELECT
		pk,
		state,
		ts,
		step_no,
		total_steps,
		next_state,
		next_ts,
		(state = ANY(%[2]s)) AS is_terminal,
		CASE
			WHEN next_ts IS NOT NULL THEN GREATEST(0.0::float8, EXTRACT(EPOCH FROM (next_ts - ts))::float8)
			WHEN state = ANY(%[2]s) THEN NULL::float8
			ELSE GREATEST(0.0::float8, EXTRACT(EPOCH FROM (%[3]s - ts))::float8)
		END AS dwell_seconds,
		CASE
			WHEN next_state IS NOT NULL THEN GREATEST(0.0::float8, EXTRACT(EPOCH FROM (next_ts - ts))::float8)
			ELSE NULL::float8
		END AS transition_seconds,
		CASE
			WHEN next_state IS NOT NULL AND (next_state = state OR next_state = ANY(COALESCE(prior_states, '{}'::text[]))) THEN TRUE
			ELSE FALSE
		END AS is_rework_step
	FROM ordered_steps
),
node_raw AS (
	SELECT
		state,
		COUNT(*)::bigint AS entered_count,
		COUNT(*) FILTER (WHERE step_no = total_steps AND NOT is_terminal)::bigint AS current_wip_count,
		COALESCE(AVG(dwell_seconds), 0.0::float8) AS avg_dwell_seconds,
		percentile_cont(ARRAY[0.5, 0.9, 0.95]) WITHIN GROUP (ORDER BY dwell_seconds) AS dwell_pcts,
		COUNT(dwell_seconds)::bigint AS dwell_count,
		CASE
			WHEN %[4]s > 0.0 THEN COUNT(*) FILTER (WHERE dwell_seconds IS NOT NULL AND dwell_seconds > %[4]s)::bigint
			ELSE 0::bigint
		END AS sla_breach_count,
		BOOL_OR(is_terminal) AS is_terminal
	FROM enriched_steps
	GROUP BY state
),
node_stats AS (
	SELECT
		state,
		entered_count,
		current_wip_count,
		avg_dwell_seconds,
		COALESCE(dwell_pcts[1], 0.0::float8) AS p50_dwell_seconds,
		COALESCE(dwell_pcts[2], 0.0::float8) AS p90_dwell_seconds,
		COALESCE(dwell_pcts[3], 0.0::float8) AS p95_dwell_seconds,
		sla_breach_count,
		CASE
			WHEN %[4]s > 0.0 AND dwell_count > 0 THEN sla_breach_count::float8 / dwell_count::float8
			ELSE 0.0::float8
		END AS sla_breach_rate,
		is_terminal
	FROM node_raw
),
edge_raw AS (
	SELECT
		state AS from_state,
		next_state AS to_state,
		COUNT(*)::bigint AS cnt,
		COALESCE(AVG(transition_seconds), 0.0::float8) AS avg_transition_seconds,
		percentile_cont(ARRAY[0.5, 0.9]) WITHIN GROUP (ORDER BY transition_seconds) AS transition_pcts,
		CASE
			WHEN %[4]s > 0.0 THEN COUNT(*) FILTER (WHERE transition_seconds > %[4]s)::bigint
			ELSE 0::bigint
		END AS sla_breach_count,
		BOOL_OR(is_rework_step) AS is_rework
	FROM enriched_steps
	WHERE next_state IS NOT NULL
	GROUP BY state, next_state
),
edge_stats AS (
	SELECT
		from_state,
		to_state,
		cnt,
		CASE
			WHEN SUM(cnt) OVER (PARTITION BY from_state) > 0 THEN cnt::float8 / (SUM(cnt) OVER (PARTITION BY from_state))::float8
			ELSE 0.0::float8
		END AS ratio,
		avg_transition_seconds,
		COALESCE(transition_pcts[1], 0.0::float8) AS median_transition_seconds,
		COALESCE(transition_pcts[2], 0.0::float8) AS p90_transition_seconds,
		sla_breach_count,
		is_rework
	FROM edge_raw
),
case_stats AS (
	SELECT
		pk,
		ARRAY_AGG(state ORDER BY step_no ASC) AS path,
		BOOL_OR(is_rework_step) AS has_rework,
		BOOL_OR(%[4]s > 0.0 AND dwell_seconds IS NOT NULL AND dwell_seconds > %[4]s) AS has_sla_step_breach,
		CASE
			WHEN BOOL_OR(step_no = total_steps AND is_terminal) THEN
				GREATEST(0.0::float8, EXTRACT(EPOCH FROM (MAX(ts) - MIN(ts)))::float8)
			ELSE
				GREATEST(0.0::float8, EXTRACT(EPOCH FROM (%[3]s - MIN(ts)))::float8)
		END AS end_to_end_seconds
	FROM enriched_steps
	GROUP BY pk
),
summary_raw AS (
	SELECT
		COUNT(*)::bigint AS total_cases,
		COALESCE((SELECT SUM(cnt)::bigint FROM edge_raw), 0::bigint) AS total_transitions,
		CASE
			WHEN COUNT(*) > 0 THEN (COUNT(*) FILTER (WHERE has_rework))::float8 / COUNT(*)::float8
			ELSE 0.0::float8
		END AS rework_rate,
		COALESCE(AVG(end_to_end_seconds), 0.0::float8) AS avg_cycle_seconds,
		percentile_cont(ARRAY[0.5, 0.9, 0.95]) WITHIN GROUP (ORDER BY end_to_end_seconds) AS cycle_pcts,
		CASE
			WHEN %[4]s > 0.0 THEN COUNT(*) FILTER (WHERE end_to_end_seconds > %[4]s OR has_sla_step_breach)::bigint
			ELSE COUNT(*) FILTER (WHERE has_rework)::bigint
		END AS violated_cases
	FROM case_stats
),
summary_stats AS (
	SELECT
		total_cases,
		total_transitions,
		rework_rate,
		avg_cycle_seconds,
		COALESCE(cycle_pcts[1], 0.0::float8) AS median_cycle_seconds,
		COALESCE(cycle_pcts[1], 0.0::float8) AS p50_cycle_seconds,
		COALESCE(cycle_pcts[2], 0.0::float8) AS p90_cycle_seconds,
		COALESCE(cycle_pcts[3], 0.0::float8) AS p95_cycle_seconds,
		violated_cases,
		CASE
			WHEN total_cases > 0 THEN violated_cases::float8 / total_cases::float8
			ELSE 0.0::float8
		END AS violation_rate
	FROM summary_raw
),
variant_stats AS (
	SELECT
		c.path,
		COUNT(*)::bigint AS case_count,
		CASE
			WHEN (SELECT total_cases FROM summary_stats) > 0 THEN COUNT(*)::float8 / (SELECT total_cases FROM summary_stats)::float8
			ELSE 0.0::float8
		END AS share,
		COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY c.end_to_end_seconds), 0.0::float8) AS median_end_to_end_seconds,
		(ARRAY_AGG(c.pk ORDER BY c.pk ASC))[1:10] AS sample_pks
	FROM case_stats c
	GROUP BY c.path
	ORDER BY case_count DESC, c.path ASC
	LIMIT %[5]d
)
SELECT
	COALESCE((SELECT jsonb_agg(jsonb_build_object(
		'state', state,
		'enteredCount', entered_count,
		'currentWipCount', current_wip_count,
		'avgDwellSeconds', avg_dwell_seconds,
		'p50DwellSeconds', p50_dwell_seconds,
		'p90DwellSeconds', p90_dwell_seconds,
		'p95DwellSeconds', p95_dwell_seconds,
		'slaBreachCount', sla_breach_count,
		'slaBreachRate', sla_breach_rate,
		'isTerminal', is_terminal
	) ORDER BY is_terminal ASC, entered_count DESC, state ASC) FROM node_stats), '[]'::jsonb)::text,
	COALESCE((SELECT jsonb_agg(jsonb_build_object(
		'fromState', from_state,
		'toState', to_state,
		'count', cnt,
		'ratio', ratio,
		'medianTransitionSeconds', median_transition_seconds,
		'avgTransitionSeconds', avg_transition_seconds,
		'p90TransitionSeconds', p90_transition_seconds,
		'slaBreachCount', sla_breach_count,
		'isRework', is_rework
	) ORDER BY cnt DESC, from_state ASC, to_state ASC) FROM edge_stats), '[]'::jsonb)::text,
	COALESCE((SELECT jsonb_agg(jsonb_build_object(
		'path', to_jsonb(path),
		'caseCount', case_count,
		'share', share,
		'medianEndToEndSeconds', median_end_to_end_seconds,
		'samplePks', to_jsonb(sample_pks)
	) ORDER BY case_count DESC, path ASC) FROM variant_stats), '[]'::jsonb)::text,
	COALESCE((SELECT jsonb_build_object(
		'totalCases', total_cases,
		'totalTransitions', total_transitions,
		'reworkRate', rework_rate,
		'avgCycleSeconds', avg_cycle_seconds,
		'medianCycleSeconds', median_cycle_seconds,
		'p50CycleSeconds', p50_cycle_seconds,
		'p90CycleSeconds', p90_cycle_seconds,
		'p95CycleSeconds', p95_cycle_seconds,
		'violatedCases', violated_cases,
		'violationRate', violation_rate
	) FROM summary_stats), '{"totalCases":0,"totalTransitions":0,"reworkRate":0,"avgCycleSeconds":0,"medianCycleSeconds":0,"p50CycleSeconds":0,"p90CycleSeconds":0,"p95CycleSeconds":0,"violatedCases":0,"violationRate":0}'::jsonb)::text`,
		eventsCTE, termArg, refNowArg, slaArg, q.TopVariants)

	return sql, b.args, nil
}

// AnalyzeProcessFlow computes state-machine process mining metrics directly in PostgreSQL over
// obj_history.object_snapshot, constrained to visible primary keys (RLS + OpenFGA + RestrictedView + Markings)
// and overlaid with Copy-on-Write Scenario state transitions when present on ctx.
func (s *Store) AnalyzeProcessFlow(ctx context.Context, ont *spec.CompiledOntology, q ProcessFlowQuery) (*ProcessFlowResult, error) {
	q, err := normalizeProcessFlowQuery(q)
	if err != nil {
		return nil, err
	}
	ov := ScenarioOverlayFromContext(ctx)
	scenarioID := ""
	if ov != nil {
		scenarioID = ov.ScenarioID
	}
	now := time.Now().UTC()
	refNow := processRefNow(q, now)

	if len(q.Stages) > 0 {
		return s.analyzeInterlinkedProcessFlow(ctx, ont, q, ov, now)
	}

	var result *ProcessFlowResult
	err = s.withQueryDB(ctx, func(db DB) error {
		vis, err := visByKeys(ctx, db, ont, q.Vis)
		if err != nil {
			return err
		}
		q.Vis = vis

		// Guardrail 1: bound visible object cases before scanning historical snapshots.
		bCase := newBuilder(ctx, ont, q.Vis)
		bCase.overlay = ov
		keysSQL, target, err := compileSetKeysSQL(bCase, q.Set, 0, nil)
		if err != nil {
			return err
		}
		if target.Kind != SetTargetObject || target.Name != q.ObjectType {
			return fmt.Errorf("%w: process mining objectSet must target materialized object type %q", ErrInvalidQuery, q.ObjectType)
		}
		var caseCount int64
		caseCheckSQL := fmt.Sprintf(`SELECT COUNT(*) FROM (SELECT DISTINCT "_pk" FROM %s AS vis LIMIT %d) AS c`, keysSQL, q.MaxCases+1)
		if err := db.QueryRow(ctx, caseCheckSQL, bCase.args...).Scan(&caseCount); err != nil {
			return fmt.Errorf("process mining case guardrail: %w", err)
		}
		if caseCount > int64(q.MaxCases) {
			return fmt.Errorf("%w: visible objects exceed maxCases=%d; narrow the where filter or objectSet", ErrProcessWindowTooLarge, q.MaxCases)
		}
		if caseCount == 0 {
			result = emptyProcessFlowResult(scenarioID)
			return nil
		}

		// Guardrail 2: bound raw snapshot transition events in the requested window.
		bEvt, eventsCTE, err := compileProcessEventsCTE(ctx, ont, q, ov, refNow)
		if err != nil {
			return err
		}
		var eventCount int64
		evtCheckSQL := fmt.Sprintf(`WITH %s SELECT COUNT(*) FROM (SELECT 1 FROM raw_events LIMIT %d) AS ev`, eventsCTE, q.MaxEvents+1)
		if err := db.QueryRow(ctx, evtCheckSQL, bEvt.args...).Scan(&eventCount); err != nil {
			return fmt.Errorf("process mining event guardrail: %w", err)
		}
		if eventCount > int64(q.MaxEvents) {
			return fmt.Errorf("%w: state snapshots exceed maxEvents=%d; narrow the time window or filter", ErrProcessWindowTooLarge, q.MaxEvents)
		}
		if eventCount == 0 {
			result = emptyProcessFlowResult(scenarioID)
			return nil
		}

		// Single-pass PostgreSQL 19 window-function computation (LAG/LEAD/ARRAY_AGG/percentile_cont).
		sql, args, err := CompileProcessFlowSQL(ctx, ont, q, ov, now)
		if err != nil {
			return err
		}
		var nodesRaw, edgesRaw, variantsRaw, summaryRaw string
		if err := db.QueryRow(ctx, sql, args...).Scan(&nodesRaw, &edgesRaw, &variantsRaw, &summaryRaw); err != nil {
			return fmt.Errorf("process mining analyze: %w", err)
		}
		out := emptyProcessFlowResult(scenarioID)
		if err := json.Unmarshal([]byte(nodesRaw), &out.Nodes); err != nil {
			return fmt.Errorf("decode process nodes: %w", err)
		}
		if err := json.Unmarshal([]byte(edgesRaw), &out.Edges); err != nil {
			return fmt.Errorf("decode process edges: %w", err)
		}
		if err := json.Unmarshal([]byte(variantsRaw), &out.TopVariants); err != nil {
			return fmt.Errorf("decode process variants: %w", err)
		}
		if err := json.Unmarshal([]byte(summaryRaw), &out.Summary); err != nil {
			return fmt.Errorf("decode process summary: %w", err)
		}
		out.Summary.ScenarioID = scenarioID
		if out.Nodes == nil {
			out.Nodes = []ProcessFlowNode{}
		}
		if out.Edges == nil {
			out.Edges = []ProcessFlowEdge{}
		}
		if out.TopVariants == nil {
			out.TopVariants = []ProcessFlowVariant{}
		}
		if len(q.RootCauseDimensions) > 0 {
			attrs, rerr := s.computeSingleObjectRootCauses(ctx, db, ont, q, ov, refNow)
			if rerr != nil {
				return rerr
			}
			out.RootCauseAttributions = attrs
		}
		result = out
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
