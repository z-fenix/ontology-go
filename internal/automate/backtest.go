package automate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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
	WindowDays     int    `json:"windowDays,omitempty"`     // 1..30 (default 7)
	MaxEvents      int    `json:"maxEvents,omitempty"`      // 1..100000 (default 100000)
	MaxSamples     int    `json:"maxSamples,omitempty"`     // 1..100 (default 25)
	MaxCausalDepth int    `json:"maxCausalDepth,omitempty"` // default DefaultMaxCausalDepth (5)
	PageToken      string `json:"pageToken,omitempty"`      // opaque cursor for paging beyond MaxEvents
}

// BacktestDeps supplies optional read-only stores and telemetry readers for threshold, geofence, and timeseries backtests.
type BacktestDeps struct {
	Objects *objstore.Store
	Series  SeriesReader
	// Optional in-memory fixtures used by unit tests (skipped when nil/empty).
	GeofenceZones     []*objstore.Object
	TimeSeriesObjects []*objstore.Object
	TimeSeriesHistory map[string][]TimeSeriesPoint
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
	MetricValue    *float64 `json:"metricValue,omitempty"`
	ZoneKey        string   `json:"zoneKey,omitempty"`
	Transition     string   `json:"transition,omitempty"`
}

// BacktestResult summarizes an in-memory historical backtest with zero side effects.
type BacktestResult struct {
	Ontology                     string               `json:"ontology"`
	AutomationName               string               `json:"automationName"`
	TriggerKind                  string               `json:"triggerKind"`
	TriggerMode                  string               `json:"triggerMode,omitempty"`
	WindowDays                   int                  `json:"windowDays"`
	WindowStart                  time.Time            `json:"windowStart"`
	WindowEnd                    time.Time            `json:"windowEnd"`
	ScannedEvents                int                  `json:"scannedEvents"`
	Truncated                    bool                 `json:"truncated"`
	NextPageToken                string               `json:"nextPageToken,omitempty"`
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

type backtestCursor struct {
	Source      string    `json:"s"` // outbox | snapshot | timeseries
	WindowStart time.Time `json:"ws"`
	WindowEnd   time.Time `json:"we"`
	LastTS      time.Time `json:"ts,omitempty"`
	LastID      int64     `json:"id,omitempty"`
	LastKey     string    `json:"k,omitempty"`
	Offset      int       `json:"o,omitempty"`
}

func encodeBacktestCursor(c backtestCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeBacktestCursor(tok string) (*backtestCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(tok))
	if err != nil {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "malformed backtest pageToken")
	}
	var c backtestCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.WindowStart.IsZero() || c.WindowEnd.IsZero() || c.WindowEnd.Before(c.WindowStart) {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid backtest pageToken")
	}
	return &c, nil
}

// Backtest queries historical data over the requested 1..30 day window in a read-only transaction
// and replays EVENT, OBJECT_SET (ADDED/REMOVED/THRESHOLD), GEOFENCE, and TIME_SERIES triggers in memory
// with zero side effects and cursor pagination.
func Backtest(
	ctx context.Context,
	pool *pgxpool.Pool,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	req BacktestRequest,
	viewer HistoryViewer,
) (*BacktestResult, error) {
	var deps BacktestDeps
	if pool != nil {
		deps.Objects = objstore.New(pool)
	}
	return BacktestWithDeps(ctx, pool, ont, at, req, viewer, deps)
}

// BacktestWithDeps runs a zero-side-effect historical backtest with explicit object store and timeseries reader dependencies.
func BacktestWithDeps(
	ctx context.Context,
	pool *pgxpool.Pool,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	req BacktestRequest,
	viewer HistoryViewer,
	deps BacktestDeps,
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
		return nil, apperr.BadRequest("INVALID_MAX_SAMPLES", "maxSamples cannot exceed %d", MaxBacktestSamplesCap)
	}
	if req.MaxCausalDepth <= 0 {
		req.MaxCausalDepth = DefaultMaxCausalDepth
	}

	windowEnd := time.Now().UTC()
	windowStart := windowEnd.Add(-time.Duration(req.WindowDays) * 24 * time.Hour)
	var cursor *backtestCursor
	if strings.TrimSpace(req.PageToken) != "" {
		c, err := decodeBacktestCursor(req.PageToken)
		if err != nil {
			return nil, err
		}
		cursor = c
		windowStart = c.WindowStart.UTC()
		windowEnd = c.WindowEnd.UTC()
	}

	// Dedicated historical time-series point replay for TIME_SERIES triggers.
	if at.Trigger.TimeSeries != nil {
		return backtestTimeSeries(ctx, ont, at, req, windowStart, windowEnd, cursor, viewer, deps)
	}

	types := TriggerObjectTypesOf(ont, at)
	events := []HistoricalEvent{}
	truncated := false
	nextToken := ""

	if pool != nil && len(types.Participating) > 0 {
		orgID := tenant.OrgFrom(ctx)
		source := "outbox"
		if cursor != nil && cursor.Source != "" {
			source = cursor.Source
		}
		if source == "outbox" {
			err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
				var rows pgx.Rows
				var qerr error
				if cursor != nil && !cursor.LastTS.IsZero() {
					rows, qerr = tx.Query(ctx, `
SELECT id, aggregate, aggregate_id, payload, created_at
FROM edits.outbox
WHERE org_id = $1
  AND (ontology = $2 OR ontology = '')
  AND event_type = 'ObjectEdited'
  AND aggregate = ANY($3::text[])
  AND created_at >= $4
  AND created_at <= $5
  AND (created_at > $6 OR (created_at = $6 AND id > $7))
ORDER BY created_at ASC, id ASC
LIMIT $8`, orgID, ont.APIName, types.Participating, windowStart, windowEnd, cursor.LastTS, cursor.LastID, req.MaxEvents+1)
				} else {
					rows, qerr = tx.Query(ctx, `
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
				}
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
			if truncated && len(events) > 0 {
				last := events[len(events)-1]
				nextToken = encodeBacktestCursor(backtestCursor{
					Source:      "outbox",
					WindowStart: windowStart,
					WindowEnd:   windowEnd,
					LastTS:      last.OccurredAt,
					LastID:      last.OutboxID,
				})
			}
		}

		// Fallback to obj_history.object_snapshot when outbox has no rows in window (or resuming a snapshot cursor).
		if (len(events) == 0 && cursor == nil) || source == "snapshot" {
			_ = tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
				var rows pgx.Rows
				var qerr error
				if cursor != nil && cursor.Source == "snapshot" && !cursor.LastTS.IsZero() {
					rows, qerr = tx.Query(ctx, `
SELECT object_type, pk, properties, valid_from
FROM obj_history.object_snapshot
WHERE org_id = $1
  AND ontology = $2
  AND object_type = ANY($3::text[])
  AND valid_from >= $4
  AND valid_from <= $5
  AND (valid_from > $6 OR (valid_from = $6 AND (object_type || ':' || pk) > $7))
ORDER BY valid_from ASC, object_type ASC, pk ASC
LIMIT $8`, orgID, ont.APIName, types.Participating, windowStart, windowEnd, cursor.LastTS, cursor.LastKey, req.MaxEvents+1)
				} else {
					rows, qerr = tx.Query(ctx, `
SELECT object_type, pk, properties, valid_from
FROM obj_history.object_snapshot
WHERE org_id = $1
  AND ontology = $2
  AND object_type = ANY($3::text[])
  AND valid_from >= $4
  AND valid_from <= $5
ORDER BY valid_from ASC, object_type ASC, pk ASC
LIMIT $6`, orgID, ont.APIName, types.Participating, windowStart, windowEnd, req.MaxEvents+1)
				}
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
					op := "CREATE"
					var changed []string
					if before != nil {
						op = "MODIFY"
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
			if truncated && len(events) > 0 {
				last := events[len(events)-1]
				nextToken = encodeBacktestCursor(backtestCursor{
					Source:      "snapshot",
					WindowStart: windowStart,
					WindowEnd:   windowEnd,
					LastTS:      last.OccurredAt,
					LastKey:     last.ObjectType + ":" + last.PK,
				})
			}
		}
	}

	// Preload baseline snapshots at windowStart for OBJECT_SET THRESHOLD triggers when DB is available.
	var baselineObjects []*objstore.Object
	if at.Trigger.ObjectSet != nil && strings.EqualFold(at.Trigger.ObjectSet.Mode, "THRESHOLD") && pool != nil && len(types.Participating) > 0 {
		baselineObjects = loadBaselineSnapshotsAt(ctx, pool, ont.APIName, types.Participating, windowStart)
	}

	res, err := SimulateBacktestEventsWithOptions(ctx, ont, at, events, req, windowStart, windowEnd, truncated, viewer, BacktestSimOptions{
		Objects:         deps.Objects,
		GeofenceZones:   deps.GeofenceZones,
		BaselineObjects: baselineObjects,
	})
	if err != nil {
		return nil, err
	}
	res.NextPageToken = nextToken
	return res, nil
}

func loadBaselineSnapshotsAt(ctx context.Context, pool *pgxpool.Pool, ontology string, types []string, at time.Time) []*objstore.Object {
	var out []*objstore.Object
	_ = tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT ON (object_type, pk) object_type, pk, properties
FROM obj_history.object_snapshot
WHERE org_id = $1
  AND ontology = $2
  AND object_type = ANY($3::text[])
  AND valid_from < $4
  AND (valid_to IS NULL OR valid_to >= $4)
ORDER BY object_type, pk, valid_from DESC`, tenant.OrgFrom(ctx), ontology, types, at)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var otName, pk string
			var raw []byte
			if err := rows.Scan(&otName, &pk, &raw); err != nil {
				return err
			}
			var props map[string]any
			_ = json.Unmarshal(raw, &props)
			out = append(out, &objstore.Object{Ref: objstore.ObjectRef{Type: otName, PK: pk}, Props: props})
		}
		return rows.Err()
	})
	return out
}

// BacktestSimOptions carries optional context for in-memory simulation of threshold and geofence triggers.
type BacktestSimOptions struct {
	Objects         *objstore.Store
	GeofenceZones   []*objstore.Object
	BaselineObjects []*objstore.Object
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
	return SimulateBacktestEventsWithOptions(ctx, ont, at, events, req, windowStart, windowEnd, truncated, viewer, BacktestSimOptions{})
}

type rawBacktestHit struct {
	ev          HistoricalEvent
	outcome     string
	metricValue *float64
	zoneKey     string
	zoneObj     *objstore.Object
	transition  string
}

// SimulateBacktestEventsWithOptions replays chronological events purely in memory across EVENT,
// OBJECT_SET (ADDED, REMOVED, THRESHOLD), and GEOFENCE triggers with zero side effects.
func SimulateBacktestEventsWithOptions(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	events []HistoricalEvent,
	req BacktestRequest,
	windowStart, windowEnd time.Time,
	truncated bool,
	viewer HistoryViewer,
	opts BacktestSimOptions,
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
	triggerMode := ""
	condExpr := ""
	switch {
	case at.Trigger.Event != nil:
		triggerKind = "EVENT"
		condExpr = at.Trigger.Event.Condition
	case at.Trigger.ObjectSet != nil:
		triggerKind = "OBJECT_SET"
		triggerMode = strings.ToUpper(strings.TrimSpace(at.Trigger.ObjectSet.Mode))
		if triggerMode == "" {
			triggerMode = "ADDED"
		}
		condExpr = at.Trigger.ObjectSet.Condition
	case at.Trigger.Schedule != nil:
		triggerKind = "SCHEDULE"
		if at.Trigger.Schedule.ObjectSet != nil {
			triggerMode = at.Trigger.Schedule.ExecutionMode
		}
	case at.Trigger.TimeSeries != nil:
		triggerKind = "TIME_SERIES"
	case at.Trigger.Geofence != nil:
		triggerKind = "GEOFENCE"
		triggerMode = strings.ToUpper(strings.TrimSpace(at.Trigger.Geofence.Transition))
		condExpr = at.Trigger.Geofence.Condition
	case at.Trigger.PlatformEvent != nil:
		triggerKind = "PLATFORM_EVENT"
		triggerMode = strings.Join(at.Trigger.PlatformEvent.Kinds, ",")
	}

	res := &BacktestResult{
		Ontology:        ont.APIName,
		AutomationName:  at.APIName,
		TriggerKind:     triggerKind,
		TriggerMode:     triggerMode,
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
	var candidateHits []rawBacktestHit

	recordMatch := func(hev HistoricalEvent, scopeKey string, metricVal *float64, zoneKey string, zoneObj *objstore.Object, transition string) {
		res.MatchedCount++
		b := bucketFor(hev.OccurredAt)
		b.Matched++

		// 1. Causal depth storm guard.
		if hev.CausalDepth >= req.MaxCausalDepth {
			res.SuppressedByCausalDepthCount++
			b.SuppressedDepth++
			if len(candidateHits) < req.MaxSamples*4 {
				candidateHits = append(candidateHits, rawBacktestHit{
					ev: hev, outcome: "SUPPRESSED_CAUSAL_DEPTH", metricValue: metricVal,
					zoneKey: zoneKey, zoneObj: zoneObj, transition: transition,
				})
			}
			return
		}

		// 2. Mute window storm suppression.
		if at.MuteWindowSeconds > 0 {
			muteKey := at.APIName + ":" + scopeKey
			if strings.EqualFold(at.MuteScope, "AUTOMATION") {
				muteKey = at.APIName
			}
			if until, muted := muteUntil[muteKey]; muted && hev.OccurredAt.Before(until) {
				res.SuppressedByMuteCount++
				b.SuppressedMute++
				if len(candidateHits) < req.MaxSamples*4 {
					candidateHits = append(candidateHits, rawBacktestHit{
						ev: hev, outcome: "SUPPRESSED_MUTE", metricValue: metricVal,
						zoneKey: zoneKey, zoneObj: zoneObj, transition: transition,
					})
				}
				return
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
					candidateHits = append(candidateHits, rawBacktestHit{
						ev: hev, outcome: "COALESCED_DIGEST", metricValue: metricVal,
						zoneKey: zoneKey, zoneObj: zoneObj, transition: transition,
					})
				}
				return
			}
			digestBucketOpen[dKey] = hev.OccurredAt.Add(time.Duration(at.DigestWindowSeconds) * time.Second)
		}

		res.WouldTriggerCount++
		b.WouldTrigger++
		if len(candidateHits) < req.MaxSamples*4 {
			candidateHits = append(candidateHits, rawBacktestHit{
				ev: hev, outcome: "WOULD_TRIGGER", metricValue: metricVal,
				zoneKey: zoneKey, zoneObj: zoneObj, transition: transition,
			})
		}
	}

	switch {
	case at.Trigger.Event != nil:
		for _, hev := range events {
			ev := toAutomateEvent(hev)
			if !matchesEventInOntology(ont, at, ev) {
				continue
			}
			if condExpr != "" {
				ok, cerr := cc.evalEvent(at.APIName, condExpr, ev)
				if cerr != nil || !ok {
					continue
				}
			}
			recordMatch(hev, hev.ObjectType+":"+hev.PK, nil, "", nil, "")
		}

	case at.Trigger.ObjectSet != nil && triggerMode == "THRESHOLD":
		tr := at.Trigger.ObjectSet
		activeMembers := map[string]bool{}
		// Seed baseline from snapshots at windowStart, or fallback to earliest Before states seen in events.
		if len(opts.BaselineObjects) > 0 {
			for _, o := range opts.BaselineObjects {
				if !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, o.Ref.Type) {
					continue
				}
				ok := true
				if condExpr != "" {
					var cerr error
					ok, cerr = cc.eval(at.APIName, condExpr, o.Props)
					if cerr != nil {
						ok = false
					}
				}
				if ok {
					activeMembers[o.Ref.Type+"\x00"+o.Ref.PK] = true
				}
			}
		} else {
			seenKey := map[string]bool{}
			for _, hev := range events {
				if !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, hev.ObjectType) {
					continue
				}
				k := hev.ObjectType + "\x00" + hev.PK
				if seenKey[k] {
					continue
				}
				seenKey[k] = true
				if len(hev.Before) > 0 {
					ok := true
					if condExpr != "" {
						var cerr error
						ok, cerr = cc.eval(at.APIName, condExpr, hev.Before)
						if cerr != nil {
							ok = false
						}
					}
					if ok {
						activeMembers[k] = true
					}
				}
			}
		}
		wasActive := tr.ThresholdValue != nil && CompareThreshold(float64(len(activeMembers)), tr.ThresholdOp, float64(*tr.ThresholdValue))
		for _, hev := range events {
			if !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, hev.ObjectType) {
				continue
			}
			k := hev.ObjectType + "\x00" + hev.PK
			if strings.EqualFold(hev.Op, "DELETE") || strings.EqualFold(hev.Op, "REMOVED") {
				delete(activeMembers, k)
			} else {
				ok := true
				if condExpr != "" {
					var cerr error
					ok, cerr = cc.eval(at.APIName, condExpr, hev.After)
					if cerr != nil {
						ok = false
					}
				}
				if ok {
					activeMembers[k] = true
				} else {
					delete(activeMembers, k)
				}
			}
			curCount := float64(len(activeMembers))
			nowActive := tr.ThresholdValue != nil && CompareThreshold(curCount, tr.ThresholdOp, float64(*tr.ThresholdValue))
			if !wasActive && nowActive {
				mv := curCount
				recordMatch(hev, "threshold", &mv, "", nil, "")
			}
			wasActive = nowActive
		}

	case at.Trigger.ObjectSet != nil:
		tr := at.Trigger.ObjectSet
		for _, hev := range events {
			if !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, hev.ObjectType) {
				continue
			}
			ev := toAutomateEvent(hev)
			if triggerMode == "REMOVED" {
				prevMatch := len(hev.Before) > 0
				if prevMatch && condExpr != "" {
					ok, cerr := cc.eval(at.APIName, condExpr, hev.Before)
					prevMatch = cerr == nil && ok
				}
				afterMatch := !strings.EqualFold(hev.Op, "DELETE") && !strings.EqualFold(hev.Op, "REMOVED") && len(hev.After) > 0
				if afterMatch && condExpr != "" {
					ok, cerr := cc.eval(at.APIName, condExpr, hev.After)
					afterMatch = cerr == nil && ok
				}
				if !(prevMatch && !afterMatch) {
					continue
				}
			} else {
				if strings.EqualFold(hev.Op, "DELETE") || strings.EqualFold(hev.Op, "REMOVED") {
					continue
				}
				if condExpr != "" {
					ok, cerr := cc.evalEvent(at.APIName, condExpr, ev)
					if cerr != nil || !ok {
						continue
					}
				}
			}
			recordMatch(hev, hev.ObjectType+":"+hev.PK, nil, "", nil, "")
		}

	case at.Trigger.Geofence != nil:
		tr := at.Trigger.Geofence
		zones, zerr := resolveBacktestGeofenceZones(ctx, ont, tr, opts)
		if zerr != nil {
			return nil, zerr
		}
		zoneByKey := make(map[string]geofenceZone, len(zones))
		zoneKeys := make([]string, 0, len(zones))
		for _, z := range zones {
			zoneByKey[z.obj.Ref.PK] = z
			zoneKeys = append(zoneKeys, z.obj.Ref.PK)
		}
		sort.Strings(zoneKeys)
		membership := map[string]map[string]bool{} // pk -> zoneKey -> inside

		for _, hev := range events {
			if hev.ObjectType != tr.ObjectType {
				continue
			}
			ev := toAutomateEvent(hev)
			var curShape *objstore.GeoShape
			if !strings.EqualFold(hev.Op, "DELETE") {
				curShape = parseTrackedGeoShape(ont, ev.ObjectType, tr.GeometryProperty, ev.Object)
			}
			var prevShape *objstore.GeoShape
			if !strings.EqualFold(hev.Op, "CREATE") && len(ev.Previous) > 0 {
				prevShape = parseTrackedGeoShape(ont, ev.ObjectType, tr.GeometryProperty, ev.Previous)
			}
			prevMap, exists := membership[hev.PK]
			if !exists {
				prevMap = map[string]bool{}
				membership[hev.PK] = prevMap
			}
			type firedEdge struct {
				zk   string
				tr   string
				zObj *objstore.Object
			}
			var fired []firedEdge
			for _, zk := range zoneKeys {
				z := zoneByKey[zk]
				wasInside, known := prevMap[zk]
				if !known && prevShape != nil {
					wasInside = EvalGeofenceHysteresis(z.shape, prevShape, false, tr.BufferMeters)
				}
				nextInside := false
				if curShape != nil {
					nextInside = EvalGeofenceHysteresis(z.shape, curShape, wasInside, tr.BufferMeters)
				}
				prevMap[zk] = nextInside
				if !wasInside && nextInside && (tr.Transition == "ENTER" || tr.Transition == "BOTH") {
					fired = append(fired, firedEdge{zk: zk, tr: "ENTER", zObj: z.obj})
				} else if wasInside && !nextInside && (tr.Transition == "EXIT" || tr.Transition == "BOTH") {
					fired = append(fired, firedEdge{zk: zk, tr: "EXIT", zObj: z.obj})
				}
			}
			if strings.EqualFold(hev.Op, "DELETE") {
				delete(membership, hev.PK)
			}
			if hev.InitialSync && !tr.IncludeInitialSync {
				continue
			}
			if len(fired) > 0 && strings.TrimSpace(tr.Condition) != "" {
				ok, cerr := cc.evalEvent(at.APIName, tr.Condition, ev)
				if cerr != nil || !ok {
					fired = nil
				}
			}
			for _, edge := range fired {
				recordMatch(hev, hev.ObjectType+":"+hev.PK+":"+edge.zk, nil, edge.zk, edge.zObj, edge.tr)
			}
		}
	}

	finalizeBacktestResult(ctx, ont, at, req, res, hourlyMap, candidateHits, viewer)
	return res, nil
}

func resolveBacktestGeofenceZones(ctx context.Context, ont *spec.CompiledOntology, tr *spec.AutomationGeofenceTrigger, opts BacktestSimOptions) ([]geofenceZone, error) {
	if len(opts.GeofenceZones) > 0 {
		out := make([]geofenceZone, 0, len(opts.GeofenceZones))
		zoneWhere, err := compileGeofenceZoneWhere(tr.ZoneWhere)
		if err != nil {
			return nil, err
		}
		zot := ont.ObjectTypes[tr.ZoneObjectType]
		for _, o := range opts.GeofenceZones {
			if zoneWhere != nil && zot != nil {
				if ok, werr := objstore.EvalWhere(zot, o.Props, zoneWhere); werr != nil || !ok {
					continue
				}
			}
			sh, serr := objstore.ParseGeoShapeValue(o.Props[tr.ZoneGeometryProperty])
			if serr != nil || sh == nil {
				continue
			}
			out = append(out, geofenceZone{obj: o, shape: sh})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].obj.Ref.PK < out[j].obj.Ref.PK })
		return out, nil
	}
	return loadActiveGeofenceZones(ctx, opts.Objects, ont, tr)
}

func backtestTimeSeries(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	req BacktestRequest,
	windowStart, windowEnd time.Time,
	cursor *backtestCursor,
	viewer HistoryViewer,
	deps BacktestDeps,
) (*BacktestResult, error) {
	tr := at.Trigger.TimeSeries
	ot := ont.ObjectTypes[tr.ObjectType]
	if ot == nil {
		return nil, apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "unknown objectType %q", tr.ObjectType)
	}
	var objs []*objstore.Object
	if len(deps.TimeSeriesObjects) > 0 {
		objs = deps.TimeSeriesObjects
	} else if deps.Objects != nil && ot.HasMaterializedTable() {
		page := objstore.Page{Size: 1000}
		for {
			found, next, err := deps.Objects.Find(ctx, ont, tr.ObjectType, objstore.Filter{}, page)
			if err != nil {
				return nil, fmt.Errorf("load objects for timeseries backtest: %w", err)
			}
			objs = append(objs, found...)
			if next == "" || len(objs) >= 5000 {
				break
			}
			page.Token = next
		}
	}
	slices.SortFunc(objs, func(a, b *objstore.Object) int { return strings.Compare(a.Ref.PK, b.Ref.PK) })

	lookback := time.Duration(max(tr.WindowMinutes, 0)) * time.Minute
	fetchStart := windowStart.Add(-lookback)

	type tsEvalEvent struct {
		obj *objstore.Object
		at  time.Time
		val float64
		key string
	}
	var allPoints []tsEvalEvent
	objHistory := make(map[string][]TimeSeriesPoint, len(objs))
	for _, o := range objs {
		var pts []TimeSeriesPoint
		if deps.TimeSeriesHistory != nil {
			pts = append([]TimeSeriesPoint(nil), deps.TimeSeriesHistory[o.Ref.PK]...)
		} else {
			var err error
			pts, err = deps.Series.HistoricalPoints(ctx, ont, o, tr, fetchStart, windowEnd, req.MaxEvents+1)
			if err != nil {
				// Per-object unreadable series skips that object safely without aborting the whole backtest.
				continue
			}
		}
		sort.SliceStable(pts, func(i, j int) bool { return pts[i].At.Before(pts[j].At) })
		objHistory[o.Ref.PK] = pts
		for idx, pt := range pts {
			if pt.At.Before(windowStart) || pt.At.After(windowEnd) {
				continue
			}
			val := evalSeriesWindowMetric(pts, idx, tr)
			allPoints = append(allPoints, tsEvalEvent{
				obj: o,
				at:  pt.At.UTC(),
				val: val,
				key: fmt.Sprintf("%s:%09d", o.Ref.PK, idx),
			})
		}
	}
	sort.SliceStable(allPoints, func(i, j int) bool {
		if !allPoints[i].at.Equal(allPoints[j].at) {
			return allPoints[i].at.Before(allPoints[j].at)
		}
		return allPoints[i].key < allPoints[j].key
	})

	startOffset := 0
	if cursor != nil && cursor.Source == "timeseries" {
		if cursor.Offset > 0 && cursor.Offset <= len(allPoints) {
			startOffset = cursor.Offset
		} else if !cursor.LastTS.IsZero() {
			for i, ev := range allPoints {
				if ev.at.After(cursor.LastTS) || (ev.at.Equal(cursor.LastTS) && ev.key > cursor.LastKey) {
					startOffset = i
					break
				}
				startOffset = len(allPoints)
			}
		}
	}

	truncated := false
	endOffset := len(allPoints)
	if endOffset-startOffset > req.MaxEvents {
		endOffset = startOffset + req.MaxEvents
		truncated = true
	}
	nextToken := ""
	if truncated && endOffset > startOffset {
		last := allPoints[endOffset-1]
		nextToken = encodeBacktestCursor(backtestCursor{
			Source:      "timeseries",
			WindowStart: windowStart,
			WindowEnd:   windowEnd,
			LastTS:      last.at,
			LastKey:     last.key,
			Offset:      endOffset,
		})
	}

	res := &BacktestResult{
		Ontology:        ont.APIName,
		AutomationName:  at.APIName,
		TriggerKind:     "TIME_SERIES",
		TriggerMode:     strings.ToUpper(strings.TrimSpace(tr.Op)),
		WindowDays:      req.WindowDays,
		WindowStart:     windowStart,
		WindowEnd:       windowEnd,
		ScannedEvents:   endOffset - startOffset,
		Truncated:       truncated,
		NextPageToken:   nextToken,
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

	wasActiveByPK := map[string]bool{}
	cooldownUntilByPK := map[string]time.Time{}
	muteUntil := map[string]time.Time{}
	digestBucketOpen := map[string]time.Time{}
	var candidateHits []rawBacktestHit

	// Replay prefix before startOffset purely to reconstruct rising-edge & cooldown state accurately across pages.
	for i := 0; i < startOffset; i++ {
		pt := allPoints[i]
		nowActive := CompareThreshold(pt.val, tr.Op, tr.Threshold)
		if !wasActiveByPK[pt.obj.Ref.PK] && nowActive {
			if tr.CooldownMinutes > 0 {
				if until, ok := cooldownUntilByPK[pt.obj.Ref.PK]; !ok || !pt.at.Before(until) {
					cooldownUntilByPK[pt.obj.Ref.PK] = pt.at.Add(time.Duration(tr.CooldownMinutes) * time.Minute)
				}
			}
		}
		wasActiveByPK[pt.obj.Ref.PK] = nowActive
	}

	for i := startOffset; i < endOffset; i++ {
		pt := allPoints[i]
		pk := pt.obj.Ref.PK
		nowActive := CompareThreshold(pt.val, tr.Op, tr.Threshold)
		rising := !wasActiveByPK[pk] && nowActive
		wasActiveByPK[pk] = nowActive
		if !rising {
			continue
		}
		hev := HistoricalEvent{
			OccurredAt: pt.at,
			ObjectType: tr.ObjectType,
			PK:         pk,
			Op:         "TIMESERIES",
			Source:     "TELEMETRY",
			After:      pt.obj.Props,
		}
		mv := pt.val
		res.MatchedCount++
		b := bucketFor(pt.at)
		b.Matched++

		// CooldownMinutes acts like per-object storm mute window for timeseries triggers.
		effMuteSec := max(at.MuteWindowSeconds, tr.CooldownMinutes*60)
		if effMuteSec > 0 {
			muteKey := at.APIName + ":" + tr.ObjectType + ":" + pk
			if strings.EqualFold(at.MuteScope, "AUTOMATION") && tr.CooldownMinutes == 0 {
				muteKey = at.APIName
			}
			if until, muted := muteUntil[muteKey]; muted && pt.at.Before(until) {
				res.SuppressedByMuteCount++
				b.SuppressedMute++
				if len(candidateHits) < req.MaxSamples*4 {
					candidateHits = append(candidateHits, rawBacktestHit{ev: hev, outcome: "SUPPRESSED_MUTE", metricValue: &mv})
				}
				continue
			}
			muteUntil[muteKey] = pt.at.Add(time.Duration(effMuteSec) * time.Second)
		}
		if at.DigestWindowSeconds > 0 {
			dKey := at.APIName
			if openEnd, active := digestBucketOpen[dKey]; active && pt.at.Before(openEnd) {
				res.CoalescedByDigestCount++
				b.CoalescedDigest++
				if len(candidateHits) < req.MaxSamples*4 {
					candidateHits = append(candidateHits, rawBacktestHit{ev: hev, outcome: "COALESCED_DIGEST", metricValue: &mv})
				}
				continue
			}
			digestBucketOpen[dKey] = pt.at.Add(time.Duration(at.DigestWindowSeconds) * time.Second)
		}
		res.WouldTriggerCount++
		b.WouldTrigger++
		if len(candidateHits) < req.MaxSamples*4 {
			candidateHits = append(candidateHits, rawBacktestHit{ev: hev, outcome: "WOULD_TRIGGER", metricValue: &mv})
		}
	}

	finalizeBacktestResult(ctx, ont, at, req, res, hourlyMap, candidateHits, viewer)
	return res, nil
}

func evalSeriesWindowMetric(pts []TimeSeriesPoint, idx int, tr *spec.AutomationTimeSeriesTrigger) float64 {
	cur := pts[idx]
	agg := strings.ToLower(strings.TrimSpace(tr.Agg))
	if agg == "last" || tr.WindowMinutes <= 0 {
		return cur.Value
	}
	winStart := cur.At.Add(-time.Duration(tr.WindowMinutes) * time.Minute)
	var sum float64
	var cnt int
	minV := cur.Value
	maxV := cur.Value
	for j := idx; j >= 0; j-- {
		if pts[j].At.Before(winStart) {
			break
		}
		v := pts[j].Value
		sum += v
		cnt++
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	switch agg {
	case "max":
		return maxV
	case "min":
		return minV
	default: // avg
		if cnt == 0 {
			return cur.Value
		}
		return sum / float64(cnt)
	}
}

func toAutomateEvent(hev HistoricalEvent) Event {
	return Event{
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
}

func finalizeBacktestResult(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	req BacktestRequest,
	res *BacktestResult,
	hourlyMap map[string]*BacktestHourBucket,
	candidateHits []rawBacktestHit,
	viewer HistoryViewer,
) {
	hours := make([]string, 0, len(hourlyMap))
	for h := range hourlyMap {
		hours = append(hours, h)
	}
	sort.Strings(hours)
	for _, h := range hours {
		res.HourlyHistogram = append(res.HourlyHistogram, *hourlyMap[h])
	}

	if len(candidateHits) > 0 && viewer != nil {
		pksByOT := map[string][]string{}
		seenPK := map[string]bool{}
		for _, ch := range candidateHits {
			k := ch.ev.ObjectType + "\x00" + ch.ev.PK
			if !seenPK[k] {
				seenPK[k] = true
				pksByOT[ch.ev.ObjectType] = append(pksByOT[ch.ev.ObjectType], ch.ev.PK)
			}
			if ch.zoneKey != "" && at.Trigger.Geofence != nil {
				zk := at.Trigger.Geofence.ZoneObjectType + "\x00" + ch.zoneKey
				if !seenPK[zk] {
					seenPK[zk] = true
					pksByOT[at.Trigger.Geofence.ZoneObjectType] = append(pksByOT[at.Trigger.Geofence.ZoneObjectType], ch.zoneKey)
				}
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
				continue
			}
			var zoneView *ObjectView
			if ch.zoneKey != "" && at.Trigger.Geofence != nil {
				if zv, zok := visibleByOT[at.Trigger.Geofence.ZoneObjectType][ch.zoneKey]; zok {
					zoneView = &zv
				}
			}
			hit := describeHitWithExtras(ont.ObjectTypes[ch.ev.ObjectType], at, ch, view, earlier, zoneView)
			hit.Outcome = ch.outcome
			hit.MetricValue = ch.metricValue
			if ch.zoneKey != "" && zoneView != nil {
				hit.ZoneKey = ch.zoneKey
			}
			hit.Transition = ch.transition
			res.SampleHits = append(res.SampleHits, hit)
		}
	}

	res.Summary = fmt.Sprintf(
		"Scanned %d historical event(s) over %d day(s): %d matched, %d would trigger, %d muted, %d coalesced, %d blocked by causalDepth.",
		res.ScannedEvents, res.WindowDays, res.MatchedCount, res.WouldTriggerCount,
		res.SuppressedByMuteCount, res.CoalescedByDigestCount, res.SuppressedByCausalDepthCount,
	)
}

// describeHitWithExtras shows what the automation would have done for ch, strictly trimmed to caller rights.
func describeHitWithExtras(ot *spec.ObjectType, at *spec.AutomationType, ch rawBacktestHit, view ObjectView, earlier []string, zoneView *ObjectView) BacktestSampleHit {
	ev := ch.ev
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
	if ch.metricValue != nil {
		vars["metricValue"] = *ch.metricValue
	}
	if ch.transition != "" {
		vars["transition"] = ch.transition
	}
	if at.Trigger.Geofence != nil {
		vars["zoneObjectType"] = at.Trigger.Geofence.ZoneObjectType
		if zoneView != nil {
			vars["zoneKey"] = ch.zoneKey
			vars["zonePk"] = ch.zoneKey
			zoneReadable := maps.Clone(zoneView.Properties)
			for _, r := range zoneView.Redacted {
				delete(zoneReadable, r)
			}
			vars["zone"] = zoneReadable
		}
	}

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
