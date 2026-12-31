package objstore

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ProcessCaseOutcome captures one analyzed process case's violation status, cycle duration, and dimension values.
type ProcessCaseOutcome struct {
	CasePK       string
	CycleSeconds float64
	Violated     bool
	Dimensions   map[string]string // dimensionKey -> visible unmasked value (empty/absent if masked or null)
}

// ComputeProcessRootCauseAttributions computes exact Lift Ratio, violation rate, support share,
// and median cycle time per (dimension, value) over a set of security-trimmed process cases.
func ComputeProcessRootCauseAttributions(cases []ProcessCaseOutcome, dimensions []string) []ProcessRootCauseAttribution {
	totalCases := int64(len(cases))
	if totalCases == 0 || len(dimensions) == 0 {
		return []ProcessRootCauseAttribution{}
	}
	var totalViolated int64
	for _, c := range cases {
		if c.Violated {
			totalViolated++
		}
	}
	baselineRate := float64(totalViolated) / float64(totalCases)

	type bucket struct {
		support  int64
		violated int64
		cycles   []float64
	}
	out := make([]ProcessRootCauseAttribution, 0)
	for _, dim := range dimensions {
		byVal := map[string]*bucket{}
		for _, c := range cases {
			v, ok := c.Dimensions[dim]
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			b := byVal[v]
			if b == nil {
				b = &bucket{}
				byVal[v] = b
			}
			b.support++
			if c.Violated {
				b.violated++
			}
			b.cycles = append(b.cycles, c.CycleSeconds)
		}
		dimRows := make([]ProcessRootCauseAttribution, 0, len(byVal))
		for val, b := range byVal {
			vRate := float64(b.violated) / float64(b.support)
			lift := 0.0
			if baselineRate > 0 {
				lift = vRate / baselineRate
			}
			dimRows = append(dimRows, ProcessRootCauseAttribution{
				Dimension:             dim,
				Value:                 val,
				SupportCount:          b.support,
				SupportShare:          roundProcessFloat(float64(b.support) / float64(totalCases)),
				ViolatedCount:         b.violated,
				ViolationRate:         roundProcessFloat(vRate),
				BaselineViolationRate: roundProcessFloat(baselineRate),
				LiftRatio:             roundProcessFloat(lift),
				MedianCycleSeconds:    roundProcessFloat(percentileCont(b.cycles, 0.5)),
			})
		}
		sort.Slice(dimRows, func(i, j int) bool {
			if dimRows[i].LiftRatio != dimRows[j].LiftRatio {
				return dimRows[i].LiftRatio > dimRows[j].LiftRatio
			}
			if dimRows[i].ViolatedCount != dimRows[j].ViolatedCount {
				return dimRows[i].ViolatedCount > dimRows[j].ViolatedCount
			}
			if dimRows[i].SupportCount != dimRows[j].SupportCount {
				return dimRows[i].SupportCount > dimRows[j].SupportCount
			}
			return dimRows[i].Value < dimRows[j].Value
		})
		if len(dimRows) > MaxRootCauseValuesPerDimension {
			dimRows = dimRows[:MaxRootCauseValuesPerDimension]
		}
		out = append(out, dimRows...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LiftRatio != out[j].LiftRatio {
			return out[i].LiftRatio > out[j].LiftRatio
		}
		if out[i].ViolatedCount != out[j].ViolatedCount {
			return out[i].ViolatedCount > out[j].ViolatedCount
		}
		if out[i].SupportCount != out[j].SupportCount {
			return out[i].SupportCount > out[j].SupportCount
		}
		if out[i].Dimension != out[j].Dimension {
			return out[i].Dimension < out[j].Dimension
		}
		return out[i].Value < out[j].Value
	})
	return out
}

func roundProcessFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1e6) / 1e6
}

// percentileCont matches PostgreSQL percentile_cont(p) linear interpolation.
func percentileCont(values []float64, p float64) float64 {
	n := len(values)
	if n == 0 {
		return 0
	}
	cp := make([]float64, n)
	copy(cp, values)
	sort.Float64s(cp)
	if n == 1 || p <= 0 {
		return cp[0]
	}
	if p >= 1 {
		return cp[n-1]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return cp[lo]
	}
	frac := pos - float64(lo)
	return cp[lo] + frac*(cp[hi]-cp[lo])
}

func meanOf(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range values {
		sum += v
	}
	return sum / float64(len(values))
}

func parseDimensionTarget(defaultType, dim string) (objType, propName string) {
	dim = strings.TrimSpace(dim)
	if idx := strings.IndexByte(dim, '.'); idx > 0 {
		return strings.TrimSpace(dim[:idx]), strings.TrimSpace(dim[idx+1:])
	}
	return defaultType, dim
}

// resolveStageLink resolves a link name (either LinkType apiName or navigation apiName) from prevType -> nextType.
func resolveStageLink(ont *spec.CompiledOntology, prevType, nextType, linkName string) (*resolvedLink, error) {
	linkName = strings.TrimSpace(linkName)
	if linkName == "" {
		return nil, fmt.Errorf("%w: linkFromPrev is required for linked stage %q", ErrInvalidQuery, nextType)
	}
	if nav, ok := ont.Navigate(prevType, linkName); ok && nav.Target == nextType {
		return resolveLink(ont, prevType, linkName)
	}
	for _, lt := range ont.LinkTypes {
		if lt == nil || lt.APIName != linkName {
			continue
		}
		if lt.From.ObjectType == prevType && lt.To.ObjectType == nextType && lt.From.APIName != "" {
			return resolveLink(ont, prevType, lt.From.APIName)
		}
		if lt.To.ObjectType == prevType && lt.From.ObjectType == nextType && lt.To.APIName != "" {
			return resolveLink(ont, prevType, lt.To.APIName)
		}
	}
	return nil, fmt.Errorf("%w: no link %q connects %s -> %s", ErrInvalidQuery, linkName, prevType, nextType)
}

// loadUnmaskedDimensionValues reads scalar dimension property values for the requested visible PKs,
// applying per-column cell masking SQL predicates so masked cells evaluate to NULL and never leak into Lift Ratio.
func (s *Store) loadUnmaskedDimensionValues(
	ctx context.Context,
	db DB,
	ont *spec.CompiledOntology,
	ov *ScenarioOverlay,
	vis VisMap,
	objType string,
	pks []string,
	propNames []string,
) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(pks))
	if len(pks) == 0 || len(propNames) == 0 {
		return out, nil
	}
	m, err := meta(ont, objType)
	if err != nil {
		return nil, err
	}
	b := newBuilder(ctx, ont, vis)
	b.overlay = ov
	rel, err := b.relationFrom(m)
	if err != nil {
		return nil, err
	}
	acc, err := b.accessCond(m, "t")
	if err != nil {
		return nil, err
	}
	pkArg := b.raw(pks, "::text[]")

	selectExprs := make([]string, 0, len(propNames)+1)
	selectExprs = append(selectExprs, `t."_pk"::text`)
	for _, pn := range propNames {
		c, ok := m.byProp[pn]
		if !ok {
			return nil, fmt.Errorf("%w: unknown dimension property %s.%s", ErrInvalidQuery, objType, pn)
		}
		colExpr := fmt.Sprintf(`(%s)::text`, ident("t", c.name))
		maskPred, hasMask, merr := b.unmaskPredicateSQL(m, "t", c.prop)
		if merr != nil {
			return nil, merr
		}
		if hasMask {
			colExpr = fmt.Sprintf(`CASE WHEN (%s) THEN %s ELSE NULL END`, maskPred, colExpr)
		}
		selectExprs = append(selectExprs, colExpr)
	}

	sql := fmt.Sprintf(`SELECT %s FROM %s t WHERE NOT t."_deleted" AND (%s) AND t."_pk" = ANY(%s)`,
		strings.Join(selectExprs, ", "), rel, acc, pkArg)
	rows, err := db.Query(ctx, sql, b.args...)
	if err != nil {
		return nil, fmt.Errorf("process root cause load %s: %w", objType, err)
	}
	defer rows.Close()

	for rows.Next() {
		vals := make([]*string, len(propNames)+1)
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("process root cause scan %s: %w", objType, err)
		}
		if vals[0] == nil {
			continue
		}
		pk := *vals[0]
		rowMap := out[pk]
		if rowMap == nil {
			rowMap = make(map[string]string, len(propNames))
			out[pk] = rowMap
		}
		for i, pn := range propNames {
			if vals[i+1] != nil {
				rowMap[pn] = *vals[i+1]
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) computeSingleObjectRootCauses(
	ctx context.Context,
	db DB,
	ont *spec.CompiledOntology,
	q ProcessFlowQuery,
	ov *ScenarioOverlay,
	refNow time.Time,
) ([]ProcessRootCauseAttribution, error) {
	b, eventsCTE, err := compileProcessEventsCTE(ctx, ont, q, ov, refNow)
	if err != nil {
		return nil, err
	}
	termStates := q.TerminalStates
	if termStates == nil {
		termStates = []string{}
	}
	termArg := b.raw(termStates, "::text[]")
	refNowArg := b.raw(refNow, "::timestamptz")
	slaArg := b.raw(q.SLAThresholdSeconds, "::float8")

	caseSQL := fmt.Sprintf(`WITH %s,
dedup_events AS (
	SELECT pk, state, ts, seq
	FROM (
		SELECT pk, state, ts, seq,
			LAG(state) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS prev_state
		FROM raw_events
	) r
	WHERE prev_state IS NULL OR prev_state <> state
),
ordered_steps AS (
	SELECT pk, state, ts,
		ROW_NUMBER() OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS step_no,
		COUNT(*) OVER (PARTITION BY pk) AS total_steps,
		LEAD(state) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS next_state,
		LEAD(ts) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC) AS next_ts,
		ARRAY_AGG(state) OVER (PARTITION BY pk ORDER BY ts ASC, seq ASC ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS prior_states
	FROM dedup_events
),
enriched_steps AS (
	SELECT pk, state, ts, step_no, total_steps,
		(state = ANY(%[2]s)) AS is_terminal,
		CASE
			WHEN next_ts IS NOT NULL THEN GREATEST(0.0::float8, EXTRACT(EPOCH FROM (next_ts - ts))::float8)
			WHEN state = ANY(%[2]s) THEN NULL::float8
			ELSE GREATEST(0.0::float8, EXTRACT(EPOCH FROM (%[3]s - ts))::float8)
		END AS dwell_seconds,
		CASE
			WHEN next_state IS NOT NULL AND (next_state = state OR next_state = ANY(COALESCE(prior_states, '{}'::text[]))) THEN TRUE
			ELSE FALSE
		END AS is_rework_step
	FROM ordered_steps
)
SELECT
	pk,
	CASE
		WHEN BOOL_OR(step_no = total_steps AND is_terminal) THEN GREATEST(0.0::float8, EXTRACT(EPOCH FROM (MAX(ts) - MIN(ts)))::float8)
		ELSE GREATEST(0.0::float8, EXTRACT(EPOCH FROM (%[3]s - MIN(ts)))::float8)
	END AS end_to_end_seconds,
	CASE
		WHEN %[4]s > 0.0 THEN (
			CASE
				WHEN BOOL_OR(step_no = total_steps AND is_terminal) THEN GREATEST(0.0::float8, EXTRACT(EPOCH FROM (MAX(ts) - MIN(ts)))::float8)
				ELSE GREATEST(0.0::float8, EXTRACT(EPOCH FROM (%[3]s - MIN(ts)))::float8)
			END > %[4]s
			OR BOOL_OR(dwell_seconds IS NOT NULL AND dwell_seconds > %[4]s)
		)
		ELSE BOOL_OR(is_rework_step)
	END AS violated
FROM enriched_steps
GROUP BY pk`, eventsCTE, termArg, refNowArg, slaArg)

	rows, err := db.Query(ctx, caseSQL, b.args...)
	if err != nil {
		return nil, fmt.Errorf("process root cause cases: %w", err)
	}
	defer rows.Close()

	var cases []ProcessCaseOutcome
	var pks []string
	for rows.Next() {
		var pk string
		var dur float64
		var violated bool
		if err := rows.Scan(&pk, &dur, &violated); err != nil {
			return nil, err
		}
		pks = append(pks, pk)
		cases = append(cases, ProcessCaseOutcome{
			CasePK:       pk,
			CycleSeconds: dur,
			Violated:     violated,
			Dimensions:   map[string]string{},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return []ProcessRootCauseAttribution{}, nil
	}

	props := make([]string, 0, len(q.RootCauseDimensions))
	for _, dim := range q.RootCauseDimensions {
		_, pn := parseDimensionTarget(q.ObjectType, dim)
		props = append(props, pn)
	}
	dimVals, err := s.loadUnmaskedDimensionValues(ctx, db, ont, ov, q.Vis, q.ObjectType, pks, props)
	if err != nil {
		return nil, err
	}
	for i := range cases {
		vals := dimVals[cases[i].CasePK]
		for _, dim := range q.RootCauseDimensions {
			_, pn := parseDimensionTarget(q.ObjectType, dim)
			if v, ok := vals[pn]; ok {
				cases[i].Dimensions[dim] = v
			}
		}
	}
	return ComputeProcessRootCauseAttributions(cases, q.RootCauseDimensions), nil
}

type stageSnapshotEvent struct {
	stageIdx int
	objType  string
	pk       string
	state    string // prefixed "<ObjectType>:<State>"
	rawState string
	ts       time.Time
	seq      int64
}

func (s *Store) fetchStageEvents(
	ctx context.Context,
	db DB,
	ont *spec.CompiledOntology,
	stageIdx int,
	stage ProcessStageSpec,
	pks []string,
	from, to, refNow time.Time,
	ov *ScenarioOverlay,
	enforceMarkings bool,
	callerMarks []string,
	remainingBudget int,
) ([]stageSnapshotEvent, error) {
	if len(pks) == 0 {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	apiNames := []string{stage.ObjectType}
	if ot := ont.ObjectTypes[stage.ObjectType]; ot != nil {
		apiNames = ot.AllAPINames()
	}

	args := []any{orgID, ont.APIName, apiNames, pks, from, to}
	nextArg := 7
	stateExpr := `'CREATED'::text`
	stateFilter := ""
	if sp := strings.TrimSpace(stage.StateProperty); sp != "" {
		stateExpr = fmt.Sprintf(`btrim(h.after_props ->> $%d)::text`, nextArg)
		stateFilter = fmt.Sprintf(` AND NULLIF(btrim(h.after_props ->> $%d), '') IS NOT NULL`, nextArg)
		args = append(args, sp)
		nextArg++
	}
	markFilter := ""
	if enforceMarkings {
		cm := callerMarks
		if cm == nil {
			cm = []string{}
		}
		markFilter = " AND " + dualModeMarkingsSQL(`COALESCE(h.after_markings, '{}'::text[])`, fmt.Sprintf(`$%d::text[]`, nextArg))
		args = append(args, cm)
		nextArg++
	}
	limitArg := nextArg
	args = append(args, remainingBudget+1)

	sql := fmt.Sprintf(`SELECT h.pk, %s AS state, h.recorded_at, h.id::bigint
FROM obj_history.object_snapshot h
WHERE h.org_id = $1::text
  AND h.ontology = $2::text
  AND h.object_type = ANY($3::text[])
  AND h.pk = ANY($4::text[])
  AND h.recorded_at >= $5::timestamptz
  AND h.recorded_at <= $6::timestamptz
  AND h.op <> 'DELETE'%s%s
ORDER BY h.pk ASC, h.recorded_at ASC, h.id ASC
LIMIT $%d`, stateExpr, stateFilter, markFilter, limitArg)

	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("process stage %s snapshots: %w", stage.ObjectType, err)
	}
	defer rows.Close()

	var events []stageSnapshotEvent
	maxTSByPK := map[string]time.Time{}
	seenPK := map[string]bool{}
	for rows.Next() {
		var pk, st string
		var ts time.Time
		var seq int64
		if err := rows.Scan(&pk, &st, &ts, &seq); err != nil {
			return nil, err
		}
		if len(events)+1 > remainingBudget {
			return nil, fmt.Errorf("%w: interlinked state snapshots exceed maxEvents; narrow time window or filter", ErrProcessWindowTooLarge)
		}
		st = strings.TrimSpace(st)
		if st == "" {
			st = "CREATED"
		}
		ts = ts.UTC()
		// For milestone stages (no stateProperty), only emit the first creation event per object.
		if strings.TrimSpace(stage.StateProperty) == "" && seenPK[pk] {
			continue
		}
		seenPK[pk] = true
		if prev, ok := maxTSByPK[pk]; !ok || ts.After(prev) {
			maxTSByPK[pk] = ts
		}
		events = append(events, stageSnapshotEvent{
			stageIdx: stageIdx,
			objType:  stage.ObjectType,
			pk:       pk,
			state:    stage.ObjectType + ":" + st,
			rawState: st,
			ts:       ts,
			seq:      seq,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Merge CoW Scenario state transitions for visible PKs in this stage.
	if ov != nil && strings.TrimSpace(stage.StateProperty) != "" {
		pkSet := make(map[string]bool, len(pks))
		for _, pk := range pks {
			pkSet[pk] = true
		}
		scPKs, scStates, scSeqs := scenarioStateEvents(ov, stage.ObjectType, stage.StateProperty)
		for i, pk := range scPKs {
			if !pkSet[pk] {
				continue
			}
			ts := refNow
			if prev, ok := maxTSByPK[pk]; ok && prev.After(ts) {
				ts = prev
			}
			events = append(events, stageSnapshotEvent{
				stageIdx: stageIdx,
				objType:  stage.ObjectType,
				pk:       pk,
				state:    stage.ObjectType + ":" + scStates[i],
				rawState: scStates[i],
				ts:       ts,
				seq:      scSeqs[i],
			})
		}
	}
	return events, nil
}

func (s *Store) fetchLinkedStagePairs(
	ctx context.Context,
	db DB,
	ont *spec.CompiledOntology,
	ov *ScenarioOverlay,
	vis VisMap,
	prevType, nextType, linkFromPrev string,
	prevPKs []string,
) (map[string][]string, []string, error) {
	linksBySrc := map[string][]string{}
	if len(prevPKs) == 0 {
		return linksBySrc, nil, nil
	}
	rl, err := resolveStageLink(ont, prevType, nextType, linkFromPrev)
	if err != nil {
		return nil, nil, err
	}
	srcMeta, err := meta(ont, prevType)
	if err != nil {
		return nil, nil, err
	}
	tgtMeta, err := meta(ont, nextType)
	if err != nil {
		return nil, nil, err
	}
	b := newBuilder(ctx, ont, vis)
	b.overlay = ov
	srcRel, err := b.relationFrom(srcMeta)
	if err != nil {
		return nil, nil, err
	}
	tgtRel, err := b.relationFrom(tgtMeta)
	if err != nil {
		return nil, nil, err
	}
	srcAcc, err := b.accessCond(srcMeta, "s")
	if err != nil {
		return nil, nil, err
	}
	tgtAcc, err := b.accessCond(tgtMeta, "t")
	if err != nil {
		return nil, nil, err
	}
	extraFrom, joinWhere, err := b.linkJoinCond(srcMeta, "s", rl, tgtMeta, "t")
	if err != nil {
		return nil, nil, err
	}
	prevArg := b.raw(prevPKs, "::text[]")
	fromClause := fmt.Sprintf("%s s, %s t", srcRel, tgtRel)
	if extraFrom != "" {
		fromClause += ", " + extraFrom
	}
	sql := fmt.Sprintf(`SELECT DISTINCT s."_pk"::text, t."_pk"::text FROM %s WHERE NOT s."_deleted" AND NOT t."_deleted" AND (%s) AND (%s) AND (%s) AND s."_pk" = ANY(%s) ORDER BY s."_pk" ASC, t."_pk" ASC`,
		fromClause, srcAcc, tgtAcc, joinWhere, prevArg)
	rows, err := db.Query(ctx, sql, b.args...)
	if err != nil {
		return nil, nil, fmt.Errorf("process stage link %s->%s: %w", prevType, nextType, err)
	}
	defer rows.Close()

	tgtSeen := map[string]bool{}
	var tgtPKs []string
	for rows.Next() {
		var spk, tpk string
		if err := rows.Scan(&spk, &tpk); err != nil {
			return nil, nil, err
		}
		linksBySrc[spk] = append(linksBySrc[spk], tpk)
		if !tgtSeen[tpk] {
			tgtSeen[tpk] = true
			tgtPKs = append(tgtPKs, tpk)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	sort.Strings(tgtPKs)
	return linksBySrc, tgtPKs, nil
}

func (s *Store) analyzeInterlinkedProcessFlow(
	ctx context.Context,
	ont *spec.CompiledOntology,
	q ProcessFlowQuery,
	ov *ScenarioOverlay,
	now time.Time,
) (*ProcessFlowResult, error) {
	scenarioID := ""
	if ov != nil {
		scenarioID = ov.ScenarioID
	}
	refNow := processRefNow(q, now)
	callerMarks, enforceMarks := CallerMarkingsFrom(ctx)

	var result *ProcessFlowResult
	err := s.withQueryDB(ctx, func(db DB) error {
		vis, err := visByKeys(ctx, db, ont, q.Vis)
		if err != nil {
			return err
		}
		q.Vis = vis

		// 1. Resolve anchor stage visible PKs (bounded by MaxCases).
		anchorType := q.Stages[0].ObjectType
		bAnchor := newBuilder(ctx, ont, q.Vis)
		bAnchor.overlay = ov
		keysSQL, target, err := compileSetKeysSQL(bAnchor, q.Set, 0, nil)
		if err != nil {
			return err
		}
		if target.Kind != SetTargetObject || target.Name != anchorType {
			return fmt.Errorf("%w: process mining objectSet must target stage[0] object type %q", ErrInvalidQuery, anchorType)
		}
		anchorSQL := fmt.Sprintf(`SELECT DISTINCT "_pk"::text FROM %s AS vis ORDER BY "_pk" ASC LIMIT %d`, keysSQL, q.MaxCases+1)
		aRows, err := db.Query(ctx, anchorSQL, bAnchor.args...)
		if err != nil {
			return fmt.Errorf("process interlinked anchor cases: %w", err)
		}
		var anchorPKs []string
		for aRows.Next() {
			var pk string
			if err := aRows.Scan(&pk); err != nil {
				aRows.Close()
				return err
			}
			anchorPKs = append(anchorPKs, pk)
		}
		if err := aRows.Err(); err != nil {
			aRows.Close()
			return err
		}
		aRows.Close()
		if len(anchorPKs) > q.MaxCases {
			return fmt.Errorf("%w: visible anchor cases exceed maxCases=%d; narrow filter or objectSet", ErrProcessWindowTooLarge, q.MaxCases)
		}
		if len(anchorPKs) == 0 {
			out := emptyProcessFlowResult(scenarioID)
			out.StageFunnel = make([]ProcessStageFunnelStep, len(q.Stages))
			for i, st := range q.Stages {
				out.StageFunnel[i] = ProcessStageFunnelStep{
					StageIndex:    i,
					ObjectType:    st.ObjectType,
					StateProperty: st.StateProperty,
					LinkFromPrev:  st.LinkFromPrev,
				}
			}
			result = out
			return nil
		}

		// 2. Walk stage-by-stage visible links to map each anchor case -> linked PKs at every stage.
		stagePKsByStage := make([][]string, len(q.Stages))
		stagePKsByStage[0] = anchorPKs
		// caseStagePKs[stageIdx][anchorPK] = sorted linked PKs at stageIdx
		caseStagePKs := make([]map[string][]string, len(q.Stages))
		caseStagePKs[0] = make(map[string][]string, len(anchorPKs))
		for _, apk := range anchorPKs {
			caseStagePKs[0][apk] = []string{apk}
		}

		for i := 1; i < len(q.Stages); i++ {
			prevStage := q.Stages[i-1]
			curStage := q.Stages[i]
			adj, nextPKs, lerr := s.fetchLinkedStagePairs(
				ctx, db, ont, ov, q.Vis,
				prevStage.ObjectType, curStage.ObjectType, curStage.LinkFromPrev,
				stagePKsByStage[i-1],
			)
			if lerr != nil {
				return lerr
			}
			stagePKsByStage[i] = nextPKs
			caseStagePKs[i] = make(map[string][]string, len(anchorPKs))
			for _, apk := range anchorPKs {
				prevList := caseStagePKs[i-1][apk]
				if len(prevList) == 0 {
					continue
				}
				seen := map[string]bool{}
				var nextList []string
				for _, ppk := range prevList {
					for _, tpk := range adj[ppk] {
						if !seen[tpk] {
							seen[tpk] = true
							nextList = append(nextList, tpk)
						}
					}
				}
				if len(nextList) > 0 {
					sort.Strings(nextList)
					caseStagePKs[i][apk] = nextList
				}
			}
		}

		// 3. Stream snapshots for every stage under global MaxEvents guardrail.
		stageEventsByPK := make([]map[string][]stageSnapshotEvent, len(q.Stages))
		remainingEvents := q.MaxEvents
		for i, st := range q.Stages {
			evs, serr := s.fetchStageEvents(
				ctx, db, ont, i, st, stagePKsByStage[i],
				q.From, q.To, refNow, ov, enforceMarks, callerMarks, remainingEvents,
			)
			if serr != nil {
				return serr
			}
			remainingEvents -= len(evs)
			byPK := make(map[string][]stageSnapshotEvent, len(stagePKsByStage[i]))
			for _, ev := range evs {
				byPK[ev.pk] = append(byPK[ev.pk], ev)
			}
			stageEventsByPK[i] = byPK
		}

		// Terminal states set for the final stage (prefixed "<ObjectType>:<State>").
		lastIdx := len(q.Stages) - 1
		lastStage := q.Stages[lastIdx]
		lastTermSet := map[string]bool{}
		for _, ts := range lastStage.TerminalStates {
			lastTermSet[lastStage.ObjectType+":"+ts] = true
		}
		if len(lastTermSet) == 0 {
			if ot := ont.ObjectTypes[lastStage.ObjectType]; ot != nil && ot.StateMachine != nil {
				for _, ts := range ot.StateMachine.TerminalStates {
					lastTermSet[lastStage.ObjectType+":"+ts] = true
				}
			}
		}

		// 4. Assemble per-case end-to-end timelines, funnel conversion, dwell/handoff metrics, and variants.
		type nodeAgg struct {
			entered    int64
			wip        int64
			dwells     []float64
			slaBreach  int64
			isTerminal bool
		}
		type edgeKey struct {
			from string
			to   string
		}
		type edgeAgg struct {
			count         int64
			durations     []float64
			slaBreach     int64
			isRework      bool
			isCrossObject bool
		}
		type variantAgg struct {
			path      []string
			caseCount int64
			cycles    []float64
			samplePKs []string
		}

		nodesMap := map[string]*nodeAgg{}
		edgesMap := map[edgeKey]*edgeAgg{}
		variantsMap := map[string]*variantAgg{}
		stageReached := make([]int64, len(q.Stages))
		stageHandoffWaits := make([][]float64, len(q.Stages))
		stageDwells := make([][]float64, len(q.Stages))

		var caseCycles []float64
		var totalTransitions int64
		var reworkCases int64
		var violatedCases int64
		caseOutcomes := make([]ProcessCaseOutcome, 0, len(anchorPKs))

		for _, apk := range anchorPKs {
			var combined []stageSnapshotEvent
			stageMinTS := make([]*time.Time, len(q.Stages))
			stageMaxTS := make([]*time.Time, len(q.Stages))

			for si := range q.Stages {
				pks := caseStagePKs[si][apk]
				if len(pks) == 0 {
					continue
				}
				var stEvs []stageSnapshotEvent
				for _, pk := range pks {
					stEvs = append(stEvs, stageEventsByPK[si][pk]...)
				}
				if len(stEvs) == 0 {
					continue
				}
				sort.Slice(stEvs, func(a, b int) bool {
					if !stEvs[a].ts.Equal(stEvs[b].ts) {
						return stEvs[a].ts.Before(stEvs[b].ts)
					}
					return stEvs[a].seq < stEvs[b].seq
				})
				stageReached[si]++
				minT := stEvs[0].ts
				maxT := stEvs[len(stEvs)-1].ts
				stageMinTS[si] = &minT
				stageMaxTS[si] = &maxT
				stageDwells[si] = append(stageDwells[si], math.Max(0, maxT.Sub(minT).Seconds()))
				combined = append(combined, stEvs...)
			}
			if len(combined) == 0 {
				continue
			}

			for si := 1; si < len(q.Stages); si++ {
				if stageMinTS[si] != nil && stageMaxTS[si-1] != nil {
					waitSec := stageMinTS[si].Sub(*stageMaxTS[si-1]).Seconds()
					if waitSec < 0 && stageMinTS[si-1] != nil {
						waitSec = stageMinTS[si].Sub(*stageMinTS[si-1]).Seconds()
					}
					if waitSec < 0 {
						waitSec = 0
					}
					stageHandoffWaits[si] = append(stageHandoffWaits[si], waitSec)
				}
			}

			// Chronological sort across stages (ties preserve stage order then seq).
			sort.Slice(combined, func(a, b int) bool {
				if !combined[a].ts.Equal(combined[b].ts) {
					return combined[a].ts.Before(combined[b].ts)
				}
				if combined[a].stageIdx != combined[b].stageIdx {
					return combined[a].stageIdx < combined[b].stageIdx
				}
				return combined[a].seq < combined[b].seq
			})

			// Deduplicate consecutive identical states within the case.
			dedup := make([]stageSnapshotEvent, 0, len(combined))
			for _, ev := range combined {
				if len(dedup) > 0 && dedup[len(dedup)-1].state == ev.state {
					continue
				}
				dedup = append(dedup, ev)
			}

			priorStates := map[string]bool{}
			path := make([]string, len(dedup))
			caseHasRework := false
			caseHasSLABreach := false
			endedTerminal := false

			for idx, ev := range dedup {
				path[idx] = ev.state
				isTerm := lastTermSet[ev.state]
				na := nodesMap[ev.state]
				if na == nil {
					na = &nodeAgg{isTerminal: isTerm}
					nodesMap[ev.state] = na
				}
				na.entered++
				if idx == len(dedup)-1 {
					if isTerm {
						endedTerminal = true
					} else {
						na.wip++
						dwell := math.Max(0, refNow.Sub(ev.ts).Seconds())
						na.dwells = append(na.dwells, dwell)
						if q.SLAThresholdSeconds > 0 && dwell > q.SLAThresholdSeconds {
							na.slaBreach++
							caseHasSLABreach = true
						}
					}
				} else {
					next := dedup[idx+1]
					dwell := math.Max(0, next.ts.Sub(ev.ts).Seconds())
					na.dwells = append(na.dwells, dwell)
					if q.SLAThresholdSeconds > 0 && dwell > q.SLAThresholdSeconds {
						na.slaBreach++
						caseHasSLABreach = true
					}
					isRework := next.state == ev.state || priorStates[next.state]
					if isRework {
						caseHasRework = true
					}
					ek := edgeKey{from: ev.state, to: next.state}
					ea := edgesMap[ek]
					if ea == nil {
						ea = &edgeAgg{isCrossObject: ev.objType != next.objType}
						edgesMap[ek] = ea
					}
					ea.count++
					ea.durations = append(ea.durations, dwell)
					if q.SLAThresholdSeconds > 0 && dwell > q.SLAThresholdSeconds {
						ea.slaBreach++
					}
					if isRework {
						ea.isRework = true
					}
					totalTransitions++
				}
				priorStates[ev.state] = true
			}

			var cycleSec float64
			if endedTerminal {
				cycleSec = math.Max(0, dedup[len(dedup)-1].ts.Sub(dedup[0].ts).Seconds())
			} else {
				cycleSec = math.Max(0, refNow.Sub(dedup[0].ts).Seconds())
			}
			caseCycles = append(caseCycles, cycleSec)
			if caseHasRework {
				reworkCases++
			}
			violated := false
			if q.SLAThresholdSeconds > 0 {
				violated = cycleSec > q.SLAThresholdSeconds || caseHasSLABreach
			} else {
				violated = caseHasRework
			}
			if violated {
				violatedCases++
			}
			caseOutcomes = append(caseOutcomes, ProcessCaseOutcome{
				CasePK:       apk,
				CycleSeconds: cycleSec,
				Violated:     violated,
				Dimensions:   map[string]string{},
			})

			vKey := strings.Join(path, "\x00")
			va := variantsMap[vKey]
			if va == nil {
				va = &variantAgg{path: path}
				variantsMap[vKey] = va
			}
			va.caseCount++
			va.cycles = append(va.cycles, cycleSec)
			if len(va.samplePKs) < 10 {
				va.samplePKs = append(va.samplePKs, apk)
			}
		}

		totalCases := int64(len(caseOutcomes))
		out := emptyProcessFlowResult(scenarioID)
		if totalCases == 0 {
			out.StageFunnel = make([]ProcessStageFunnelStep, len(q.Stages))
			for i, st := range q.Stages {
				out.StageFunnel[i] = ProcessStageFunnelStep{
					StageIndex:    i,
					ObjectType:    st.ObjectType,
					StateProperty: st.StateProperty,
					LinkFromPrev:  st.LinkFromPrev,
				}
			}
			result = out
			return nil
		}

		// Build StageFunnel.
		out.StageFunnel = make([]ProcessStageFunnelStep, len(q.Stages))
		startReached := stageReached[0]
		for i, st := range q.Stages {
			convStart := 0.0
			if startReached > 0 {
				convStart = roundProcessFloat(float64(stageReached[i]) / float64(startReached))
			}
			convPrev := 1.0
			if i > 0 {
				if stageReached[i-1] > 0 {
					convPrev = roundProcessFloat(float64(stageReached[i]) / float64(stageReached[i-1]))
				} else {
					convPrev = 0.0
				}
			}
			out.StageFunnel[i] = ProcessStageFunnelStep{
				StageIndex:               i,
				ObjectType:               st.ObjectType,
				StateProperty:            st.StateProperty,
				LinkFromPrev:             st.LinkFromPrev,
				ReachedCases:             stageReached[i],
				ConversionFromStart:      convStart,
				ConversionFromPrev:       convPrev,
				MedianHandoffWaitSeconds: roundProcessFloat(percentileCont(stageHandoffWaits[i], 0.5)),
				P90HandoffWaitSeconds:    roundProcessFloat(percentileCont(stageHandoffWaits[i], 0.9)),
				P95HandoffWaitSeconds:    roundProcessFloat(percentileCont(stageHandoffWaits[i], 0.95)),
				MedianStageDwellSeconds:  roundProcessFloat(percentileCont(stageDwells[i], 0.5)),
			}
		}

		// Build Nodes.
		for st, na := range nodesMap {
			avg := 0.0
			for _, d := range na.dwells {
				avg += d
			}
			if len(na.dwells) > 0 {
				avg /= float64(len(na.dwells))
			}
			breachRate := 0.0
			if q.SLAThresholdSeconds > 0 && len(na.dwells) > 0 {
				breachRate = float64(na.slaBreach) / float64(len(na.dwells))
			}
			out.Nodes = append(out.Nodes, ProcessFlowNode{
				State:           st,
				EnteredCount:    na.entered,
				CurrentWIPCount: na.wip,
				AvgDwellSeconds: roundProcessFloat(avg),
				P50DwellSeconds: roundProcessFloat(percentileCont(na.dwells, 0.5)),
				P90DwellSeconds: roundProcessFloat(percentileCont(na.dwells, 0.9)),
				P95DwellSeconds: roundProcessFloat(percentileCont(na.dwells, 0.95)),
				SLABreachCount:  na.slaBreach,
				SLABreachRate:   roundProcessFloat(breachRate),
				IsTerminal:      na.isTerminal,
			})
		}
		sort.Slice(out.Nodes, func(i, j int) bool {
			if out.Nodes[i].IsTerminal != out.Nodes[j].IsTerminal {
				return !out.Nodes[i].IsTerminal
			}
			if out.Nodes[i].EnteredCount != out.Nodes[j].EnteredCount {
				return out.Nodes[i].EnteredCount > out.Nodes[j].EnteredCount
			}
			return out.Nodes[i].State < out.Nodes[j].State
		})

		// Build Edges.
		outByFrom := map[string]int64{}
		for ek, ea := range edgesMap {
			outByFrom[ek.from] += ea.count
		}
		for ek, ea := range edgesMap {
			ratio := 0.0
			if tot := outByFrom[ek.from]; tot > 0 {
				ratio = float64(ea.count) / float64(tot)
			}
			out.Edges = append(out.Edges, ProcessFlowEdge{
				FromState:               ek.from,
				ToState:                 ek.to,
				Count:                   ea.count,
				Ratio:                   roundProcessFloat(ratio),
				MedianTransitionSeconds: roundProcessFloat(percentileCont(ea.durations, 0.5)),
				AvgTransitionSeconds:    roundProcessFloat(meanOf(ea.durations)),
				P90TransitionSeconds:    roundProcessFloat(percentileCont(ea.durations, 0.9)),
				SLABreachCount:          ea.slaBreach,
				IsRework:                ea.isRework,
				IsCrossObject:           ea.isCrossObject,
			})
		}
		sort.Slice(out.Edges, func(i, j int) bool {
			if out.Edges[i].Count != out.Edges[j].Count {
				return out.Edges[i].Count > out.Edges[j].Count
			}
			if out.Edges[i].FromState != out.Edges[j].FromState {
				return out.Edges[i].FromState < out.Edges[j].FromState
			}
			return out.Edges[i].ToState < out.Edges[j].ToState
		})

		// Build TopVariants.
		allVariants := make([]ProcessFlowVariant, 0, len(variantsMap))
		for _, va := range variantsMap {
			allVariants = append(allVariants, ProcessFlowVariant{
				Path:                  va.path,
				CaseCount:             va.caseCount,
				Share:                 roundProcessFloat(float64(va.caseCount) / float64(totalCases)),
				MedianEndToEndSeconds: roundProcessFloat(percentileCont(va.cycles, 0.5)),
				SamplePKs:             va.samplePKs,
			})
		}
		sort.Slice(allVariants, func(i, j int) bool {
			if allVariants[i].CaseCount != allVariants[j].CaseCount {
				return allVariants[i].CaseCount > allVariants[j].CaseCount
			}
			return strings.Join(allVariants[i].Path, "\x00") < strings.Join(allVariants[j].Path, "\x00")
		})
		if len(allVariants) > q.TopVariants {
			allVariants = allVariants[:q.TopVariants]
		}
		out.TopVariants = allVariants

		p50 := roundProcessFloat(percentileCont(caseCycles, 0.5))
		out.Summary = ProcessFlowSummary{
			TotalCases:         totalCases,
			TotalTransitions:   totalTransitions,
			ReworkRate:         roundProcessFloat(float64(reworkCases) / float64(totalCases)),
			AvgCycleSeconds:    roundProcessFloat(meanOf(caseCycles)),
			MedianCycleSeconds: p50,
			P50CycleSeconds:    p50,
			P90CycleSeconds:    roundProcessFloat(percentileCont(caseCycles, 0.9)),
			P95CycleSeconds:    roundProcessFloat(percentileCont(caseCycles, 0.95)),
			ViolatedCases:      violatedCases,
			ViolationRate:      roundProcessFloat(float64(violatedCases) / float64(totalCases)),
			ScenarioID:         scenarioID,
		}

		// 5. Compute Root-Cause Attribution Lift Ratio across requested dimensions (on anchor or any linked stage).
		if len(q.RootCauseDimensions) > 0 {
			stageIdxByType := make(map[string]int, len(q.Stages))
			for i, st := range q.Stages {
				stageIdxByType[st.ObjectType] = i
			}
			propsByType := map[string][]string{}
			propSeen := map[string]map[string]bool{}
			for _, dim := range q.RootCauseDimensions {
				otName, pn := parseDimensionTarget(anchorType, dim)
				if propSeen[otName] == nil {
					propSeen[otName] = map[string]bool{}
				}
				if !propSeen[otName][pn] {
					propSeen[otName][pn] = true
					propsByType[otName] = append(propsByType[otName], pn)
				}
			}
			valsByType := make(map[string]map[string]map[string]string, len(propsByType))
			for otName, props := range propsByType {
				si, ok := stageIdxByType[otName]
				if !ok {
					continue
				}
				vm, verr := s.loadUnmaskedDimensionValues(ctx, db, ont, ov, q.Vis, otName, stagePKsByStage[si], props)
				if verr != nil {
					return verr
				}
				valsByType[otName] = vm
			}
			for i := range caseOutcomes {
				apk := caseOutcomes[i].CasePK
				for _, dim := range q.RootCauseDimensions {
					otName, pn := parseDimensionTarget(anchorType, dim)
					si, ok := stageIdxByType[otName]
					if !ok {
						continue
					}
					pks := caseStagePKs[si][apk]
					for _, pk := range pks {
						if v, has := valsByType[otName][pk][pn]; has && strings.TrimSpace(v) != "" {
							caseOutcomes[i].Dimensions[dim] = v
							break
						}
					}
				}
			}
			out.RootCauseAttributions = ComputeProcessRootCauseAttributions(caseOutcomes, q.RootCauseDimensions)
		}

		result = out
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
