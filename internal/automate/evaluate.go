package automate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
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
	HTTP    *http.Client
	Secrets webhook.SecretProvider // resolves the connector's authSecretRef; may be nil
}

type seriesPoint struct {
	at    time.Time
	value float64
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
	base := strings.TrimSpace(conn.BaseURL)
	if v := strings.TrimSpace(os.Getenv("ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(cfg.Connector, "-", "_")) + "_URL")); v != "" {
		base = v
	}
	if !ok || base == "" {
		return 0, false, fmt.Errorf("the source of %s.%s is no HTTP connector with a base URL; triggers cannot read it", tr.ObjectType, tr.Property)
	}
	points, err := r.fetch(ctx, conn, base, cfg.Endpoint, seriesID, tr)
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

func (r SeriesReader) fetch(ctx context.Context, conn spec.Connector, base, endpoint, seriesID string, tr *spec.AutomationTimeSeriesTrigger) ([]seriesPoint, error) {
	if endpoint == "" {
		endpoint = "/telemetry/points"
	}
	q := url.Values{"seriesId": {seriesID}}
	if tr.Interval != "" {
		q.Set("interval", tr.Interval)
	}
	if tr.Agg != "" {
		q.Set("agg", tr.Agg)
	}
	var from time.Time
	if tr.WindowMinutes > 0 {
		to := time.Now().UTC()
		from = to.Add(-time.Duration(tr.WindowMinutes) * time.Minute)
		q.Set("from", from.Format(time.RFC3339))
		q.Set("to", to.Format(time.RFC3339))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/"+strings.TrimLeft(endpoint, "/")+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range conn.Headers {
		req.Header.Set(k, v)
	}
	if conn.AuthSecretRef != "" && r.Secrets != nil {
		token, err := r.Secrets.Secret(ctx, conn.AuthSecretRef)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", conn.AuthSecretRef, err)
		}
		if !strings.Contains(token, " ") {
			token = "Bearer " + token
		}
		req.Header.Set("Authorization", token)
	}
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&body); err != nil {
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
		if ok && at.Before(from) {
			continue // the source ignored the window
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
