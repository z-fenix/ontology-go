package automate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

// setEvaluation counts the members of the object set a trigger names. The dry run and the live evaluation share it.
type setEvaluation struct {
	evaluated int
	matched   int
	failed    int
	err       error // why the first object could not be evaluated
}

// add evaluates one object. An object the condition cannot be applied to, because a property it compares has no
// value, is not a member.
func (e *setEvaluation) add(cc *conditionCache, at *spec.AutomationType, props map[string]any) bool {
	e.evaluated++
	ok, err := cc.eval(at.APIName, at.Trigger.ObjectSet.Condition, props)
	if err != nil {
		e.failed++
		if e.err == nil {
			e.err = err
		}
		return false
	}
	if ok {
		e.matched++
	}
	return ok
}

// check returns an error when the condition works for no object at all, which is a mistake in the condition.
func (e *setEvaluation) check() error {
	if e.failed > 0 && e.failed == e.evaluated {
		return e.err
	}
	return nil
}

func (e *setEvaluation) reached(tr *spec.AutomationObjectSetTrigger) bool {
	return tr.ThresholdValue != nil && CompareThreshold(float64(e.matched), tr.ThresholdOp, float64(*tr.ThresholdValue))
}

// SeriesReader reads the external series that time series triggers watch.
type SeriesReader struct {
	HTTP     *http.Client           // for the default organization
	Egress   *secrets.EgressStore   // limits the requests of the others; nil refuses them
	Secrets  webhook.SecretProvider // resolves the connector's references; may be nil
	SQLCache *SQLSeriesCache        // optional connection pool cache for postgres/mysql timeseries connectors
}

// TimeSeriesPoint is one timestamped numeric telemetry observation returned by HistoricalPoints.
type TimeSeriesPoint struct {
	At    time.Time
	Value float64
}

type seriesPoint struct {
	at    time.Time
	value float64
}

// HistoricalPoints fetches timestamped points for obj's timeseries property across [from, to]
// in ascending time order (read-only, governed by EgressStore and Secrets).
func (r SeriesReader) HistoricalPoints(
	ctx context.Context,
	ont *spec.CompiledOntology,
	obj *objstore.Object,
	tr *spec.AutomationTimeSeriesTrigger,
	from, to time.Time,
	maxPoints int,
) ([]TimeSeriesPoint, error) {
	if ont == nil || obj == nil || tr == nil {
		return nil, nil
	}
	ot := ont.ObjectTypes[tr.ObjectType]
	if ot == nil || ot.Properties[tr.Property] == nil || ot.Properties[tr.Property].TimeSeries == nil {
		return nil, fmt.Errorf("%s.%s has no time series source", tr.ObjectType, tr.Property)
	}
	cfg := ot.Properties[tr.Property].TimeSeries
	ref, ok := obj.Props[tr.Property].(map[string]any)
	if !ok {
		return nil, nil
	}
	seriesID, _ := ref["seriesId"].(string)
	if seriesID == "" {
		return nil, nil
	}
	conn, ok := ont.Connectors[cfg.Connector]
	if !ok {
		return nil, fmt.Errorf("the source of %s.%s is no connector; triggers cannot read it", tr.ObjectType, tr.Property)
	}
	if maxPoints <= 0 {
		maxPoints = MaxBacktestEventsCap
	}
	kind := strings.ToLower(strings.TrimSpace(conn.Kind))
	switch kind {
	case "postgres":
		return r.pointsPostgres(ctx, conn, cfg, seriesID, from, to, maxPoints)
	case "mysql":
		return r.pointsMySQL(ctx, conn, cfg, seriesID, from, to, maxPoints)
	case "", "timeseries_http", "rest":
		pts, err := r.fetchWindow(ctx, conn, cfg, seriesID, tr, from, to)
		if err != nil {
			return nil, err
		}
		out := make([]TimeSeriesPoint, 0, min(len(pts), maxPoints))
		for _, p := range pts {
			if len(out) >= maxPoints {
				break
			}
			out = append(out, TimeSeriesPoint{At: p.at.UTC(), Value: p.value})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("triggers do not support timeseries connector kind %q on %s.%s", conn.Kind, tr.ObjectType, tr.Property)
	}
}

// metric aggregates the series of obj over the trigger's window. It reports false when there is no value: the
// object has no series, or the series has no point in the window.
func (r SeriesReader) metric(ctx context.Context, ont *spec.CompiledOntology, obj *objstore.Object, tr *spec.AutomationTimeSeriesTrigger) (float64, bool, error) {
	ot := ont.ObjectTypes[tr.ObjectType]
	if ot == nil || ot.Properties[tr.Property] == nil || ot.Properties[tr.Property].TimeSeries == nil {
		return 0, false, fmt.Errorf("%s.%s has no time series source", tr.ObjectType, tr.Property)
	}
	cfg := ot.Properties[tr.Property].TimeSeries
	ref, ok := obj.Props[tr.Property].(map[string]any)
	if !ok {
		return 0, false, nil
	}
	seriesID, _ := ref["seriesId"].(string)
	if seriesID == "" {
		return 0, false, nil
	}
	conn, ok := ont.Connectors[cfg.Connector]
	if !ok {
		return 0, false, fmt.Errorf("the source of %s.%s is no connector; triggers cannot read it", tr.ObjectType, tr.Property)
	}
	kind := strings.ToLower(strings.TrimSpace(conn.Kind))
	switch kind {
	case "postgres":
		val, hasVal, err := r.metricPostgres(ctx, conn, cfg, seriesID, tr)
		var unusable *connector.Error
		if errors.As(err, &unusable) {
			return 0, false, fmt.Errorf("triggers cannot read the source of %s.%s: connector %q %w", tr.ObjectType, tr.Property, cfg.Connector, err)
		}
		return val, hasVal, err
	case "mysql":
		val, hasVal, err := r.metricMySQL(ctx, conn, cfg, seriesID, tr)
		var unusable *connector.Error
		if errors.As(err, &unusable) {
			return 0, false, fmt.Errorf("triggers cannot read the source of %s.%s: connector %q %w", tr.ObjectType, tr.Property, cfg.Connector, err)
		}
		return val, hasVal, err
	case "", "timeseries_http", "rest":
		// HTTP telemetry connector path below.
	default:
		return 0, false, fmt.Errorf("triggers do not support timeseries connector kind %q on %s.%s", conn.Kind, tr.ObjectType, tr.Property)
	}
	points, err := r.fetch(ctx, conn, cfg, seriesID, tr)
	var unusable *connector.Error
	if errors.As(err, &unusable) {
		return 0, false, fmt.Errorf("triggers cannot read the source of %s.%s: connector %q %w", tr.ObjectType, tr.Property, cfg.Connector, err)
	}
	if err != nil || len(points) == 0 {
		return 0, false, err
	}
	result := points[0].value
	switch strings.ToLower(tr.Agg) {
	case "max":
		for _, p := range points {
			result = max(result, p.value)
		}
	case "min":
		for _, p := range points {
			result = min(result, p.value)
		}
	case "last":
		result = points[len(points)-1].value
	default: // avg
		result = 0
		for _, p := range points {
			result += p.value
		}
		result /= float64(len(points))
	}
	return result, true, nil
}

func (r SeriesReader) fetch(ctx context.Context, conn spec.Connector, cfg *spec.TimeSeriesConfig, seriesID string, tr *spec.AutomationTimeSeriesTrigger) ([]seriesPoint, error) {
	var from, to time.Time
	if tr.WindowMinutes > 0 {
		to = time.Now().UTC()
		from = to.Add(-time.Duration(tr.WindowMinutes) * time.Minute)
	}
	return r.fetchWindow(ctx, conn, cfg, seriesID, tr, from, to)
}

func (r SeriesReader) fetchWindow(ctx context.Context, conn spec.Connector, cfg *spec.TimeSeriesConfig, seriesID string, tr *spec.AutomationTimeSeriesTrigger, from, to time.Time) ([]seriesPoint, error) {
	addresses := connector.Addresses{Secrets: r.Secrets, Egress: r.Egress}
	base, err := addresses.BaseURL(ctx, cfg.Connector, conn)
	if err != nil {
		return nil, err
	}
	u, err := base.Join(cmp.Or(cfg.Endpoint, "/telemetry/points"))
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("seriesId", seriesID)
	if tr.Interval != "" {
		q.Set("interval", tr.Interval)
	}
	if tr.Agg != "" {
		q.Set("agg", tr.Agg)
	}
	if !from.IsZero() {
		q.Set("from", from.UTC().Format(time.RFC3339))
	}
	if !to.IsZero() {
		q.Set("to", to.UTC().Format(time.RFC3339))
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range conn.Headers {
		req.Header.Set(k, v)
	}
	authorization, err := addresses.Authorization(ctx, conn)
	if err != nil {
		return nil, err
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := addresses.Client(ctx, client).Do(req)
	if err != nil {
		var failed *url.Error
		if base.Secret && errors.As(err, &failed) {
			err = failed.Err // without the URL
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("telemetry HTTP %d", resp.StatusCode)
	}
	var body struct {
		Points []struct {
			TS        any     `json:"ts"`
			Timestamp any     `json:"timestamp"`
			Value     float64 `json:"value"`
		} `json:"points"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("telemetry response: %w", err)
	}
	points := make([]seriesPoint, 0, len(body.Points))
	dated := true
	for _, p := range body.Points {
		at, ok := pointTime(p.TS)
		if !ok {
			at, ok = pointTime(p.Timestamp)
		}
		dated = dated && ok
		if ok && !from.IsZero() && at.Before(from) {
			continue // the source ignored the window
		}
		if ok && !to.IsZero() && at.After(to) {
			continue
		}
		points = append(points, seriesPoint{at: at, value: p.Value})
	}
	if dated {
		sort.SliceStable(points, func(i, j int) bool { return points[i].at.Before(points[j].at) })
	}
	return points, nil
}

// pointTime reads an RFC 3339 time or a Unix time in seconds or milliseconds.
func pointTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(x))
		return t, err == nil
	case float64:
		if x > 1e12 {
			return time.UnixMilli(int64(x)), true
		}
		return time.Unix(int64(x), 0), true
	}
	return time.Time{}, false
}

var errLeaseLost = errors.New("another replica took over")
