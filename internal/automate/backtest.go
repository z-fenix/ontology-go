package automate

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	DefaultBacktestWindowDays = 7
	MaxBacktestWindowDays     = 30
	MaxBacktestEventsCap      = 100000
	DefaultBacktestMaxSamples = 25
	MaxBacktestSamplesCap     = 100
)

// BacktestRequest configures a zero-side-effect historical replay simulation of an AutomationType.
type BacktestRequest struct {
	WindowDays     int `json:"windowDays,omitempty"`     // 1..30 (default 7)
	MaxEvents      int `json:"maxEvents,omitempty"`      // 1..100000 (default 100000)
	MaxSamples     int `json:"maxSamples,omitempty"`     // 1..100 (default 25)
	MaxCausalDepth int `json:"maxCausalDepth,omitempty"` // default DefaultMaxCausalDepth (5)
}

// BacktestHourBucket aggregates hourly simulation counts for histogram rendering.
type BacktestHourBucket struct {
	Hour            string `json:"hour"` // RFC3339 truncated to UTC hour
	Matched         int    `json:"matched"`
	WouldTrigger    int    `json:"wouldTrigger"`
	SuppressedMute  int    `json:"suppressedMute"`
	CoalescedDigest int    `json:"coalescedDigest"`
	SuppressedDepth int    `json:"suppressedDepth"`
}

// BacktestSampleHit represents one historical event that would have triggered the automation,
// strictly trimmed to the caller's live permissions via HistoryViewer.
type BacktestSampleHit struct {
	OutboxID   int64     `json:"outboxId,omitempty"`
	OccurredAt time.Time `json:"occurredAt"`
	ObjectType string    `json:"objectType"`
	PK         string    `json:"pk"`
	Op         string    `json:"op"`
	Source     string    `json:"source,omitempty"`
	// ChangedFields leaves out the properties that the caller may not read.
	ChangedFields  []string       `json:"changedFields,omitempty"`
	RenderedParams map[string]any `json:"renderedParams,omitempty"`
	// RedactedParams names the parameters that are null because they use a value that the caller may not read, or one
	// that the event does not have.
	RedactedParams []string `json:"redactedParams,omitempty"`
	Outcome        string   `json:"outcome"` // WOULD_TRIGGER | SUPPRESSED_MUTE | COALESCED_DIGEST | SUPPRESSED_CAUSAL_DEPTH
}

// BacktestResult summarizes an in-memory historical backtest with zero side effects.
type BacktestResult struct {
	Ontology                     string               `json:"ontology"`
	AutomationName               string               `json:"automationName"`
	TriggerKind                  string               `json:"triggerKind"`
	WindowDays                   int                  `json:"windowDays"`
	WindowStart                  time.Time            `json:"windowStart"`
	WindowEnd                    time.Time            `json:"windowEnd"`
	ScannedEvents                int                  `json:"scannedEvents"`
	Truncated                    bool                 `json:"truncated"`
	MatchedCount                 int                  `json:"matchedCount"`
	WouldTriggerCount            int                  `json:"wouldTriggerCount"`
	SuppressedByMuteCount        int                  `json:"suppressedByMuteCount"`
	CoalescedByDigestCount       int                  `json:"coalescedByDigestCount"`
	SuppressedByCausalDepthCount int                  `json:"suppressedByCausalDepthCount"`
	HiddenHitsCount              int                  `json:"hiddenHitsCount"`
	HourlyHistogram              []BacktestHourBucket `json:"hourlyHistogram"`
	SampleHits                   []BacktestSampleHit  `json:"sampleHits"`
	Summary                      string               `json:"summary"`
}

// HistoricalEvent is one chronological state change fed into SimulateBacktestEvents.
type HistoricalEvent struct {
	OutboxID      int64
	OccurredAt    time.Time
	ObjectType    string
	PK            string
	Op            string
	Source        string
	InitialSync   bool
	CausalDepth   int
	Before        map[string]any
	After         map[string]any
	ChangedFields []string
}

// Backtest queries historical edits.outbox (supplemented by obj_history.object_snapshot) over
// the requested 1..30 day window (capped at 100,000 events) in a read-only transaction and
// simulates condition, changed(), muteWindow, digestWindow, and causalDepth in memory with zero side effects.
func Backtest(
	ctx context.Context,
	pool *pgxpool.Pool,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	req BacktestRequest,
	viewer HistoryViewer,
) (*BacktestResult, error) {
	if ont == nil || at == nil {
		return nil, apperr.BadRequest("INVALID_BACKTEST", "ontology and automation are required")
	}
	if req.WindowDays == 0 {
		req.WindowDays = DefaultBacktestWindowDays
	}
	if req.WindowDays < 1 || req.WindowDays > MaxBacktestWindowDays {
		return nil, apperr.BadRequest("INVALID_WINDOW_DAYS", "windowDays must be between 1 and %d", MaxBacktestWindowDays)
	}
	if req.MaxEvents <= 0 {
		req.MaxEvents = MaxBacktestEventsCap
	}
	if req.MaxEvents > MaxBacktestEventsCap {
		return nil, apperr.BadRequest("INVALID_MAX_EVENTS", "maxEvents cannot exceed %d", MaxBacktestEventsCap)
	}
	if req.MaxSamples <= 0 {
		req.MaxSamples = DefaultBacktestMaxSamples
	}
	if req.MaxSamples > MaxBacktestSamplesCap {
		req.MaxSamples = MaxBacktestSamplesCap
	}
	if req.MaxCausalDepth <= 0 {
		req.MaxCausalDepth = DefaultMaxCausalDepth
	}

	windowEnd := time.Now().UTC()
	windowStart := windowEnd.Add(-time.Duration(req.WindowDays) * 24 * time.Hour)

	types := TriggerObjectTypesOf(ont, at)
	events := []HistoricalEvent{}
	truncated := false

	if pool != nil && len(types.Participating) > 0 {
		orgID := tenant.OrgFrom(ctx)
		err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
			rows, qerr := tx.Query(ctx, `
SELECT id, aggregate, aggregate_id, payload, created_at
FROM edits.outbox
WHERE org_id = $1
  AND (ontology = $2 OR ontology = '')
  AND event_type = 'ObjectEdited'
  AND aggregate = ANY($3::text[])
  AND created_at >= $4
  AND created_at <= $5
ORDER BY created_at ASC, id ASC
LIMIT $6`, orgID, ont.APIName, types.Participating, windowStart, windowEnd, req.MaxEvents+1)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				var agg, pk string
				var raw []byte
				var createdAt time.Time
				if err := rows.Scan(&id, &agg, &pk, &raw, &createdAt); err != nil {
					return err
				}
				if len(events) >= req.MaxEvents {
					truncated = true
					break
				}
				var p objstore.ObjectEditedPayload
				_ = json.Unmarshal(raw, &p)
				src := p.Source
				if src == "" {
					src = objstore.OutboxSourceAction
				}
				events = append(events, HistoricalEvent{
					OutboxID:      id,
					OccurredAt:    createdAt.UTC(),
					ObjectType:    agg,
					PK:            pk,
					Op:            string(p.Op),
					Source:        src,
					InitialSync:   p.InitialSync,
					CausalDepth:   p.CausalDepth,
					Before:        p.Before,
					After:         p.After,
					ChangedFields: p.ChangedFields,
				})
			}
			return rows.Err()
		})
		if err != nil {
			return nil, fmt.Errorf("read historical outbox events for backtest: %w", err)
		}

		// Fallback to obj_history.object_snapshot when outbox has no rows in window.
		if len(events) == 0 {
			_ = tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
				rows, qerr := tx.Query(ctx, `
SELECT object_type, pk, properties, valid_from
FROM obj_history.object_snapshot
WHERE org_id = $1
  AND ontology = $2
  AND object_type = ANY($3::text[])
  AND valid_from >= $4
  AND valid_from <= $5
ORDER BY valid_from ASC
LIMIT $6`, orgID, ont.APIName, types.Participating, windowStart, windowEnd, req.MaxEvents+1)
				if qerr != nil {
					return qerr
				}
				defer rows.Close()
				prevByKey := map[string]map[string]any{}
				for rows.Next() {
					var otName, pk string
					var propsRaw []byte
					var validFrom time.Time
					if err := rows.Scan(&otName, &pk, &propsRaw, &validFrom); err != nil {
						return err
					}
					if len(events) >= req.MaxEvents {
						truncated = true
						break
					}
					var after map[string]any
					_ = json.Unmarshal(propsRaw, &after)
					key := otName + "\x00" + pk
					before := prevByKey[key]
					op := "ADDED"
					var changed []string
					if before != nil {
						op = "MODIFIED"
						changed = diffPropNames(before, after)
					}
					prevByKey[key] = after
					events = append(events, HistoricalEvent{
						OccurredAt:    validFrom.UTC(),
						ObjectType:    otName,
						PK:            pk,
						Op:            op,
						Source:        objstore.OutboxSourceAction,
						Before:        before,
						After:         after,
						ChangedFields: changed,
					})
				}
				return rows.Err()
			})
		}
	}

	res, err := SimulateBacktestEvents(ctx, ont, at, events, req, windowStart, windowEnd, truncated, viewer)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// SimulateBacktestEvents replays chronological events purely in memory with zero database mutations.
func SimulateBacktestEvents(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	events []HistoricalEvent,
	req BacktestRequest,
	windowStart, windowEnd time.Time,
	truncated bool,
	viewer HistoryViewer,
) (*BacktestResult, error) {
	if req.WindowDays <= 0 {
		req.WindowDays = DefaultBacktestWindowDays
	}
	if req.MaxSamples <= 0 {
		req.MaxSamples = DefaultBacktestMaxSamples
	}
	if req.MaxCausalDepth <= 0 {
		req.MaxCausalDepth = DefaultMaxCausalDepth
	}

	cc, err := newConditionCache()
	if err != nil {
		return nil, err
	}

	triggerKind := "EVENT"
	condExpr := ""
	switch {
	case at.Trigger.Event != nil:
		triggerKind = "EVENT"
		condExpr = at.Trigger.Event.Condition
	case at.Trigger.ObjectSet != nil:
		triggerKind = "OBJECT_SET"
		condExpr = at.Trigger.ObjectSet.Condition
	case at.Trigger.Schedule != nil:
		triggerKind = "SCHEDULE"
	case at.Trigger.TimeSeries != nil:
		triggerKind = "TIME_SERIES"
	case at.Trigger.Geofence != nil:
		triggerKind = "GEOFENCE"
	}

	res := &BacktestResult{
		Ontology:        ont.APIName,
		AutomationName:  at.APIName,
		TriggerKind:     triggerKind,
		WindowDays:      req.WindowDays,
		WindowStart:     windowStart,
		WindowEnd:       windowEnd,
		ScannedEvents:   len(events),
		Truncated:       truncated,
		HourlyHistogram: []BacktestHourBucket{},
		SampleHits:      []BacktestSampleHit{},
	}

	hourlyMap := map[string]*BacktestHourBucket{}
	bucketFor := func(ts time.Time) *BacktestHourBucket {
		h := ts.UTC().Truncate(time.Hour).Format(time.RFC3339)
		b, ok := hourlyMap[h]
		if !ok {
			b = &BacktestHourBucket{Hour: h}
			hourlyMap[h] = b
		}
		return b
	}

	muteUntil := map[string]time.Time{}
	digestBucketOpen := map[string]time.Time{}
	type rawHit struct {
		ev      HistoricalEvent
		outcome string
	}
	var candidateHits []rawHit

	for _, hev := range events {
		ev := Event{
			ObjectType:    hev.ObjectType,
			PK:            hev.PK,
			Op:            hev.Op,
			Source:        hev.Source,
			InitialSync:   hev.InitialSync,
			CausalDepth:   hev.CausalDepth,
			Object:        hev.After,
			Previous:      hev.Before,
			ChangedFields: hev.ChangedFields,
		}
		if at.Trigger.Event != nil {
			if !matchesEventInOntology(ont, at, ev) {
				continue
			}
		} else if at.Trigger.ObjectSet != nil {
			if !triggerMatchesObjectType(ont, at.Trigger.ObjectSet.ObjectType, at.Trigger.ObjectSet.InterfaceType, hev.ObjectType) {
				continue
			}
			if strings.EqualFold(hev.Op, "REMOVED") {
				continue
			}
		} else {
			continue
		}

		if condExpr != "" {
			ok, cerr := cc.evalEvent(at.APIName, condExpr, ev)
			if cerr != nil || !ok {
				continue
			}
		}

		res.MatchedCount++
		b := bucketFor(hev.OccurredAt)
		b.Matched++

		// 1. Causal depth storm guard.
		if hev.CausalDepth >= req.MaxCausalDepth {
			res.SuppressedByCausalDepthCount++
			b.SuppressedDepth++
			if len(candidateHits) < req.MaxSamples*4 {
				candidateHits = append(candidateHits, rawHit{ev: hev, outcome: "SUPPRESSED_CAUSAL_DEPTH"})
			}
			continue
		}

		// 2. Mute window storm suppression.
		if at.MuteWindowSeconds > 0 {
			muteKey := at.APIName + ":" + hev.ObjectType + ":" + hev.PK
			if strings.EqualFold(at.MuteScope, "AUTOMATION") {
				muteKey = at.APIName
			}
			if until, muted := muteUntil[muteKey]; muted && hev.OccurredAt.Before(until) {
				res.SuppressedByMuteCount++
				b.SuppressedMute++
				if len(candidateHits) < req.MaxSamples*4 {
					candidateHits = append(candidateHits, rawHit{ev: hev, outcome: "SUPPRESSED_MUTE"})
				}
				continue
			}
			muteUntil[muteKey] = hev.OccurredAt.Add(time.Duration(at.MuteWindowSeconds) * time.Second)
		}

		// 3. Digest window coalescing.
		if at.DigestWindowSeconds > 0 {
			dKey := at.APIName
			if openEnd, active := digestBucketOpen[dKey]; active && hev.OccurredAt.Before(openEnd) {
				res.CoalescedByDigestCount++
				b.CoalescedDigest++
				if len(candidateHits) < req.MaxSamples*4 {
					candidateHits = append(candidateHits, rawHit{ev: hev, outcome: "COALESCED_DIGEST"})
				}
				continue
			}
			digestBucketOpen[dKey] = hev.OccurredAt.Add(time.Duration(at.DigestWindowSeconds) * time.Second)
		}

		res.WouldTriggerCount++
		b.WouldTrigger++
		if len(candidateHits) < req.MaxSamples*4 {
			candidateHits = append(candidateHits, rawHit{ev: hev, outcome: "WOULD_TRIGGER"})
		}
	}

	// Build sorted hourly histogram.
	hours := make([]string, 0, len(hourlyMap))
	for h := range hourlyMap {
		hours = append(hours, h)
	}
	sort.Strings(hours)
	for _, h := range hours {
		res.HourlyHistogram = append(res.HourlyHistogram, *hourlyMap[h])
	}

	// Trim sample hits strictly by caller permissions using HistoryViewer.
	if len(candidateHits) > 0 {
		pksByOT := map[string][]string{}
		seenPK := map[string]bool{}
		for _, ch := range candidateHits {
			k := ch.ev.ObjectType + "\x00" + ch.ev.PK
			if !seenPK[k] {
				seenPK[k] = true
				pksByOT[ch.ev.ObjectType] = append(pksByOT[ch.ev.ObjectType], ch.ev.PK)
			}
		}
		visibleByOT := map[string]map[string]ObjectView{}
		for otName, pks := range pksByOT {
			if views, verr := viewer.ViewObjects(ctx, otName, pks); verr == nil {
				visibleByOT[otName] = views
			}
		}

		for _, ch := range candidateHits {
			view, ok := visibleByOT[ch.ev.ObjectType][ch.ev.PK]
			if !ok {
				res.HiddenHitsCount++
				continue
			}
			if len(res.SampleHits) >= req.MaxSamples {
				continue
			}
			earlier, err := viewer.RedactedInState(ch.ev.ObjectType, ch.ev.Before)
			if err != nil {
				return nil, err
			}
			hit := describeHit(ont.ObjectTypes[ch.ev.ObjectType], at, ch.ev, view, earlier)
			hit.Outcome = ch.outcome
			res.SampleHits = append(res.SampleHits, hit)
		}
	}

	res.Summary = fmt.Sprintf(
		"Scanned %d historical event(s) over %d day(s): %d matched, %d would trigger, %d muted, %d coalesced, %d blocked by causalDepth.",
		res.ScannedEvents, res.WindowDays, res.MatchedCount, res.WouldTriggerCount,
		res.SuppressedByMuteCount, res.CoalescedByDigestCount, res.SuppressedByCausalDepthCount,
	)
	return res, nil
}

// describeHit shows what the automation would have done for ev, as far as the caller may know. view is what they may see
// of the object now, and earlier the properties that the values of the object before ev keep from them.
func describeHit(ot *spec.ObjectType, at *spec.AutomationType, ev HistoricalEvent, view ObjectView, earlier []string) BacktestSampleHit {
	kept := unreadable{object: map[string]bool{}, previous: map[string]bool{}}
	for _, name := range view.Redacted {
		kept.object[name] = true
	}
	hide := func(name string) {
		if _, seen := view.Properties[name]; !seen {
			kept.object[name] = true
		}
	}
	for name := range ev.Before {
		hide(name)
	}
	for name := range ev.After {
		hide(name)
	}
	if ot != nil {
		for name, p := range ot.Properties {
			// The caller gets such a value made for them, and there is none for the state before ev: a derived property may
			// sum up objects that are hidden from them, and an encrypted one is masked.
			if _, had := ev.Before[name]; had && (p.IsDerived() || p.Cipher != nil) {
				kept.previous[name] = true
			}
		}
	}
	for name := range kept.object {
		kept.previous[name] = true
	}
	for _, name := range earlier {
		kept.previous[name] = true
	}
	readable := func(props map[string]any, hidden map[string]bool) map[string]any {
		out := make(map[string]any, len(props))
		for name, v := range props {
			if !hidden[name] {
				out[name] = v
			}
		}
		return out
	}

	hit := BacktestSampleHit{OutboxID: ev.OutboxID, OccurredAt: ev.OccurredAt, ObjectType: ev.ObjectType, PK: ev.PK, Op: ev.Op, Source: ev.Source}
	for _, name := range ev.ChangedFields {
		if !kept.object[name] {
			hit.ChangedFields = append(hit.ChangedFields, name)
		}
	}
	if len(at.Action.Parameters) == 0 {
		return hit
	}
	vars := eventVars(Event{ObjectType: ev.ObjectType, PK: ev.PK, Op: ev.Op, Source: ev.Source,
		Object: readable(view.Properties, kept.object), Previous: readable(ev.Before, kept.previous)})
	hit.RenderedParams = make(map[string]any, len(at.Action.Parameters))
	for name, tmpl := range at.Action.Parameters {
		hit.RenderedParams[name] = nil
		if value, err := renderOne(tmpl, vars); err == nil && !kept.usedBy(tmpl) {
			hit.RenderedParams[name] = value
		} else {
			hit.RedactedParams = append(hit.RedactedParams, name)
		}
	}
	sort.Strings(hit.RedactedParams)
	return hit
}

func diffPropNames(before, after map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	for k, av := range after {
		seen[k] = true
		if fmt.Sprint(before[k]) != fmt.Sprint(av) {
			out = append(out, k)
		}
	}
	for k := range before {
		if !seen[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
