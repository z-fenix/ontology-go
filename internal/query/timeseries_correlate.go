package query

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const (
	// MaxCorrelateLagSteps bounds the symmetric lag window [-maxLagSteps, +maxLagSteps].
	MaxCorrelateLagSteps = 120
	// DefaultCorrelateLagSteps is used when maxLagSteps is omitted.
	DefaultCorrelateLagSteps = 24
	// DefaultEventsOverlayLimit is the default max events returned by POST /timeseries/events-overlay.
	DefaultEventsOverlayLimit = 100
	// MaxEventsOverlayLimit hard-caps events returned by POST /timeseries/events-overlay.
	MaxEventsOverlayLimit = 500
)

// TimeSeriesCorrelateRequest computes Pearson & Spearman lead/lag cross-correlation between two authorized series.
type TimeSeriesCorrelateRequest struct {
	Left                TimeSeriesFormulaRef `json:"left"`
	Right               TimeSeriesFormulaRef `json:"right"`
	From                string               `json:"from,omitempty"`
	To                  string               `json:"to,omitempty"`
	Interval            string               `json:"interval,omitempty"`
	Agg                 string               `json:"agg,omitempty"`
	MaxLagSteps         *int                 `json:"maxLagSteps,omitempty"`
	Limit               int                  `json:"limit,omitempty"`
	AllowCrossDimension bool                 `json:"allowCrossDimension,omitempty"`
	OntologyVersion     *int64               `json:"ontologyVersion,omitempty"`
}

// TimeSeriesLagCorrelation reports Pearson and Spearman correlation at one integer step lag.
// Positive lagSteps k > 0 compares Left[t] against Right[t + k*step] (Right lags Left by k steps).
type TimeSeriesLagCorrelation struct {
	LagSteps         int     `json:"lagSteps"`
	LagOffsetSeconds float64 `json:"lagOffsetSeconds"`
	OverlapCount     int     `json:"overlapCount"`
	Pearson          float64 `json:"pearson"`
	Spearman         float64 `json:"spearman"`
}

// TimeSeriesCorrelateResult is returned by POST /api/v1/ontologies/{ont}/timeseries/correlate.
type TimeSeriesCorrelateResult struct {
	OntologyVersion     int64                      `json:"ontologyVersion"`
	Interval            string                     `json:"interval"`
	StepIntervalSeconds float64                    `json:"stepIntervalSeconds"`
	AlignedPointCount   int                        `json:"alignedPointCount"`
	MaxLagSteps         int                        `json:"maxLagSteps"`
	LeftUnit            string                     `json:"leftUnit,omitempty"`
	RightUnit           string                     `json:"rightUnit,omitempty"`
	Dimension           string                     `json:"dimension,omitempty"`
	UnitConverted       bool                       `json:"unitConverted,omitempty"`
	BestPearsonLag      int                        `json:"bestPearsonLag"`
	BestPearson         float64                    `json:"bestPearson"`
	BestSpearmanLag     int                        `json:"bestSpearmanLag"`
	BestSpearman        float64                    `json:"bestSpearman"`
	Lags                []TimeSeriesLagCorrelation `json:"lags"`
}

// TimeSeriesEventsOverlayRequest fetches security-trimmed ontology state transitions and action runs
// for an object within a time window to overlay directly onto Quiver time-series charts.
type TimeSeriesEventsOverlayRequest struct {
	ObjectType      string   `json:"objectType"`
	PK              string   `json:"pk"`
	From            string   `json:"from,omitempty"`
	To              string   `json:"to,omitempty"`
	Properties      []string `json:"properties,omitempty"`
	IncludeActions  *bool    `json:"includeActions,omitempty"`
	Limit           int      `json:"limit,omitempty"`
	OntologyVersion *int64   `json:"ontologyVersion,omitempty"`
}

// TimeSeriesOverlayEvent is one security-trimmed state transition, property change, or executed action marker.
type TimeSeriesOverlayEvent struct {
	Timestamp  time.Time `json:"ts"`
	Kind       string    `json:"kind"` // STATE_TRANSITION | PROPERTY_CHANGE | ACTION_EXECUTED
	ObjectType string    `json:"objectType"`
	PK         string    `json:"pk"`
	Property   string    `json:"property,omitempty"`
	FromValue  any       `json:"fromValue,omitempty"`
	ToValue    any       `json:"toValue,omitempty"`
	ActionType string    `json:"actionType,omitempty"`
	ActionRID  string    `json:"actionRid,omitempty"`
	Actor      string    `json:"actor,omitempty"`
	Summary    string    `json:"summary"`
}

// TimeSeriesEventsOverlayResult is returned by POST /api/v1/ontologies/{ont}/timeseries/events-overlay.
type TimeSeriesEventsOverlayResult struct {
	ObjectType      string                   `json:"objectType"`
	PK              string                   `json:"pk"`
	From            string                   `json:"from,omitempty"`
	To              string                   `json:"to,omitempty"`
	OntologyVersion int64                    `json:"ontologyVersion"`
	Events          []TimeSeriesOverlayEvent `json:"events"`
}

const (
	zScore80 = 1.2815515655446004
	zScore95 = 1.959963984540054
)

func inferMedianStepDuration(pts []TimeSeriesFormulaPoint) (time.Duration, error) {
	if len(pts) < 2 {
		return 0, apperr.BadRequest("INVALID_FORMULA", "forecast requires at least 3 historical points with positive time spacing")
	}
	deltas := make([]int64, 0, len(pts)-1)
	for i := 1; i < len(pts); i++ {
		d := pts[i].Timestamp.Sub(pts[i-1].Timestamp)
		if d > 0 {
			deltas = append(deltas, int64(d))
		}
	}
	if len(deltas) == 0 {
		return 0, apperr.BadRequest("INVALID_FORMULA", "forecast input series must have strictly increasing timestamps")
	}
	sort.Slice(deltas, func(i, j int) bool { return deltas[i] < deltas[j] })
	mid := len(deltas) / 2
	if len(deltas)%2 == 1 {
		return time.Duration(deltas[mid]), nil
	}
	return time.Duration((deltas[mid-1] + deltas[mid]) / 2), nil
}

func runForecastStep(src []TimeSeriesFormulaPoint, step TimeSeriesFormulaStep, idx int) ([]TimeSeriesFormulaPoint, error) {
	horizon := step.HorizonSteps
	if horizon <= 0 || horizon > MaxForecastHorizonSteps {
		return nil, apperr.BadRequest("INVALID_FORMULA",
			"steps[%d]: forecast horizonSteps must be between 1 and %d", idx, MaxForecastHorizonSteps)
	}
	method := strings.ToLower(strings.TrimSpace(step.Method))
	if method == "" {
		method = strings.ToLower(strings.TrimSpace(step.ForecastMethod))
	}
	if method == "" {
		if step.PeriodSteps >= 2 {
			method = "holt_winters"
		} else {
			method = "linear"
		}
	}
	switch method {
	case "linear", "holt_winters":
	default:
		return nil, apperr.BadRequest("INVALID_FORMULA",
			"steps[%d]: unsupported forecast method %q (expected linear or holt_winters)", idx, method)
	}
	n := len(src)
	if n < 3 {
		return nil, apperr.BadRequest("INVALID_FORMULA",
			"steps[%d]: forecast requires at least 3 historical points, got %d", idx, n)
	}
	stepDur, err := inferMedianStepDuration(src)
	if err != nil {
		return nil, err
	}

	phi := 1.0
	if step.Damping != nil {
		phi = *step.Damping
		if math.IsNaN(phi) || math.IsInf(phi, 0) || phi <= 0 || phi > 1 {
			return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: forecast damping must be in (0, 1]", idx)
		}
	}
	validateSmooth := func(name string, ptr *float64, def float64) (float64, error) {
		if ptr == nil {
			return def, nil
		}
		v := *ptr
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v >= 1 {
			return 0, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: forecast %s must be strictly between 0 and 1", idx, name)
		}
		return v, nil
	}
	alpha, err := validateSmooth("alpha", step.Alpha, 0.4)
	if err != nil {
		return nil, err
	}
	beta, err := validateSmooth("beta", step.Beta, 0.15)
	if err != nil {
		return nil, err
	}
	gamma, err := validateSmooth("gamma", step.Gamma, 0.2)
	if err != nil {
		return nil, err
	}

	out := make([]TimeSeriesFormulaPoint, 0, n+horizon)
	for _, pt := range src {
		out = append(out, TimeSeriesFormulaPoint{
			Timestamp: pt.Timestamp.UTC(),
			Value:     roundPoint(pt.Value),
			Forecast:  false,
		})
	}
	lastTS := src[n-1].Timestamp.UTC()

	if method == "linear" {
		// Ordinary least squares trend over step index x = 0..n-1.
		nf := float64(n)
		meanX := (nf - 1.0) / 2.0
		sumY := 0.0
		for _, pt := range src {
			sumY += pt.Value
		}
		meanY := sumY / nf
		sxx := 0.0
		sxy := 0.0
		for i, pt := range src {
			dx := float64(i) - meanX
			sxx += dx * dx
			sxy += dx * (pt.Value - meanY)
		}
		slope := 0.0
		if sxx > 0 {
			slope = sxy / sxx
		}
		intercept := meanY - slope*meanX
		sse := 0.0
		for i, pt := range src {
			fit := intercept + slope*float64(i)
			e := pt.Value - fit
			sse += e * e
		}
		dof := float64(max(1, n-2))
		sigma := math.Sqrt(sse / dof)
		for h := 1; h <= horizon; h++ {
			xh := float64(n - 1 + h)
			pred := intercept + slope*xh
			se := sigma
			if sxx > 0 {
				se = sigma * math.Sqrt(1.0+1.0/nf+((xh-meanX)*(xh-meanX))/sxx)
			}
			l80, u80 := roundPoint(pred-zScore80*se), roundPoint(pred+zScore80*se)
			l95, u95 := roundPoint(pred-zScore95*se), roundPoint(pred+zScore95*se)
			out = append(out, TimeSeriesFormulaPoint{
				Timestamp: lastTS.Add(time.Duration(h) * stepDur).UTC(),
				Value:     roundPoint(pred),
				Forecast:  true,
				Lower80:   &l80,
				Upper80:   &u80,
				Lower95:   &l95,
				Upper95:   &u95,
				LowerBand: &l95,
				UpperBand: &u95,
			})
		}
		return out, nil
	}

	// Holt-Winters additive seasonal (when periodSteps >= 2) or damped Holt double exponential smoothing.
	m := step.PeriodSteps
	if m < 0 || m > MaxForecastHorizonSteps {
		return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: forecast periodSteps must be 0 or between 2 and %d", idx, MaxForecastHorizonSteps)
	}
	if m == 1 {
		m = 0
	}
	if m >= 2 && n < 2*m {
		return nil, apperr.BadRequest("INVALID_FORMULA",
			"steps[%d]: seasonal holt_winters with periodSteps=%d requires at least %d historical points, got %d",
			idx, m, 2*m, n)
	}

	var level, trend float64
	var season []float64
	var sse float64
	var residCnt int

	if m >= 2 {
		// Initialize level as mean of first season, trend as average per-step change across first two seasons,
		// and additive seasonal indices averaged over the first two seasons.
		sum1, sum2 := 0.0, 0.0
		for i := 0; i < m; i++ {
			sum1 += src[i].Value
			sum2 += src[m+i].Value
		}
		mean1 := sum1 / float64(m)
		mean2 := sum2 / float64(m)
		level = mean1
		trend = (mean2 - mean1) / float64(m)
		season = make([]float64, m)
		for i := 0; i < m; i++ {
			season[i] = ((src[i].Value - mean1) + (src[m+i].Value - mean2)) / 2.0
		}
		for t := 0; t < n; t++ {
			si := t % m
			y := src[t].Value
			yhat := level + phi*trend + season[si]
			if t >= m {
				e := y - yhat
				sse += e * e
				residCnt++
			}
			prevLevel := level
			prevTrend := trend
			level = alpha*(y-season[si]) + (1.0-alpha)*(prevLevel+phi*prevTrend)
			trend = beta*(level-prevLevel) + (1.0-beta)*phi*prevTrend
			season[si] = gamma*(y-level) + (1.0-gamma)*season[si]
		}
	} else {
		level = src[0].Value
		trend = src[1].Value - src[0].Value
		for t := 1; t < n; t++ {
			y := src[t].Value
			yhat := level + phi*trend
			e := y - yhat
			sse += e * e
			residCnt++
			prevLevel := level
			prevTrend := trend
			level = alpha*y + (1.0-alpha)*(prevLevel+phi*prevTrend)
			trend = beta*(level-prevLevel) + (1.0-beta)*phi*prevTrend
		}
	}

	sigma := 0.0
	if residCnt > 0 {
		sigma = math.Sqrt(sse / float64(residCnt))
	}

	cumPhi := 0.0
	phiPow := 1.0
	varSqSum := 1.0
	for h := 1; h <= horizon; h++ {
		phiPow *= phi
		cumPhi += phiPow
		pred := level + cumPhi*trend
		if m >= 2 {
			pred += season[(n+h-1)%m]
		}
		if h > 1 {
			// Innovation state-space variance growth factor c_{h-1} = alpha * (1 + beta * sum_{j=1..h-1} phi^j) + seasonal term.
			cPrev := alpha * (1.0 + beta*(cumPhi-phiPow))
			if m >= 2 && (h-1)%m == 0 {
				cPrev += gamma * (1.0 - alpha)
			}
			varSqSum += cPrev * cPrev
		}
		se := sigma * math.Sqrt(varSqSum)
		l80, u80 := roundPoint(pred-zScore80*se), roundPoint(pred+zScore80*se)
		l95, u95 := roundPoint(pred-zScore95*se), roundPoint(pred+zScore95*se)
		out = append(out, TimeSeriesFormulaPoint{
			Timestamp: lastTS.Add(time.Duration(h) * stepDur).UTC(),
			Value:     roundPoint(pred),
			Forecast:  true,
			Lower80:   &l80,
			Upper80:   &u80,
			Lower95:   &l95,
			Upper95:   &u95,
			LowerBand: &l95,
			UpperBand: &u95,
		})
	}
	return out, nil
}

// ComputeCrossCorrelation computes Pearson and Spearman lag correlation curves over two timestamped series
// aligned to bucket stepDur across [-maxLag, +maxLag].
func ComputeCrossCorrelation(left, right []TimeSeriesPoint, stepDur time.Duration, maxLag int) (
	alignedCount int,
	bestPearsonLag int,
	bestPearson float64,
	bestSpearmanLag int,
	bestSpearman float64,
	lags []TimeSeriesLagCorrelation,
) {
	bucketKey := func(ts time.Time) int64 {
		return ts.UTC().Truncate(stepDur).UnixNano() / int64(stepDur)
	}
	lMap := make(map[int64]float64, len(left))
	rMap := make(map[int64]float64, len(right))
	var minB, maxB int64
	hasMin := false
	note := func(b int64) {
		if !hasMin {
			minB, maxB, hasMin = b, b, true
			return
		}
		if b < minB {
			minB = b
		}
		if b > maxB {
			maxB = b
		}
	}
	for _, p := range left {
		b := bucketKey(p.Timestamp)
		lMap[b] = p.Value
		note(b)
	}
	for _, p := range right {
		b := bucketKey(p.Timestamp)
		rMap[b] = p.Value
		note(b)
	}
	// Count overlapping buckets at lag 0.
	for b := range lMap {
		if _, ok := rMap[b]; ok {
			alignedCount++
		}
	}
	if !hasMin {
		return 0, 0, 0, 0, 0, []TimeSeriesLagCorrelation{}
	}

	leftKeys := make([]int64, 0, len(lMap))
	for b := range lMap {
		leftKeys = append(leftKeys, b)
	}
	sort.Slice(leftKeys, func(i, j int) bool { return leftKeys[i] < leftKeys[j] })

	stepSec := stepDur.Seconds()
	lags = make([]TimeSeriesLagCorrelation, 0, 2*maxLag+1)
	bestAbsP := -1.0
	bestAbsS := -1.0

	for k := -maxLag; k <= maxLag; k++ {
		var xs, ys []float64
		shift := int64(k)
		for _, b := range leftKeys {
			if rv, ok := rMap[b+shift]; ok {
				xs = append(xs, lMap[b])
				ys = append(ys, rv)
			}
		}
		pVal := 0.0
		sVal := 0.0
		if len(xs) >= 3 {
			pVal = pearsonCorr(xs, ys)
			sVal = spearmanCorr(xs, ys)
			if math.Abs(pVal) > bestAbsP || (math.Abs(pVal) == bestAbsP && absInt(k) < absInt(bestPearsonLag)) {
				bestAbsP = math.Abs(pVal)
				bestPearsonLag = k
				bestPearson = pVal
			}
			if math.Abs(sVal) > bestAbsS || (math.Abs(sVal) == bestAbsS && absInt(k) < absInt(bestSpearmanLag)) {
				bestAbsS = math.Abs(sVal)
				bestSpearmanLag = k
				bestSpearman = sVal
			}
		}
		lags = append(lags, TimeSeriesLagCorrelation{
			LagSteps:         k,
			LagOffsetSeconds: roundPoint(float64(k) * stepSec),
			OverlapCount:     len(xs),
			Pearson:          roundTopoFloat(pVal),
			Spearman:         roundTopoFloat(sVal),
		})
	}
	return alignedCount, bestPearsonLag, roundTopoFloat(bestPearson), bestSpearmanLag, roundTopoFloat(bestSpearman), lags
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func pearsonCorr(xs, ys []float64) float64 {
	n := len(xs)
	if n < 2 || len(ys) != n {
		return 0
	}
	var sumX, sumY float64
	for i := 0; i < n; i++ {
		sumX += xs[i]
		sumY += ys[i]
	}
	mx := sumX / float64(n)
	my := sumY / float64(n)
	var num, dx2, dy2 float64
	for i := 0; i < n; i++ {
		dx := xs[i] - mx
		dy := ys[i] - my
		num += dx * dy
		dx2 += dx * dx
		dy2 += dy * dy
	}
	den := math.Sqrt(dx2 * dy2)
	if den == 0 {
		return 0
	}
	r := num / den
	if r > 1 {
		return 1
	}
	if r < -1 {
		return -1
	}
	return r
}

func averageRanks(vals []float64) []float64 {
	n := len(vals)
	type pair struct {
		idx int
		val float64
	}
	ps := make([]pair, n)
	for i, v := range vals {
		ps[i] = pair{idx: i, val: v}
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].val < ps[j].val })
	ranks := make([]float64, n)
	for i := 0; i < n; {
		j := i + 1
		for j < n && ps[j].val == ps[i].val {
			j++
		}
		avgRank := float64(i+1+j) / 2.0
		for k := i; k < j; k++ {
			ranks[ps[k].idx] = avgRank
		}
		i = j
	}
	return ranks
}

func spearmanCorr(xs, ys []float64) float64 {
	if len(xs) < 2 || len(xs) != len(ys) {
		return 0
	}
	return pearsonCorr(averageRanks(xs), averageRanks(ys))
}

// CorrelateTimeSeries loads two authorized time-series properties (same or cross-object), resamples
// them to a common interval, and computes Pearson & Spearman lag correlations across [-maxLagSteps, +maxLagSteps].
func (s *Service) CorrelateTimeSeries(ctx context.Context, c Caller, req TimeSeriesCorrelateRequest) (*TimeSeriesCorrelateResult, error) {
	if strings.TrimSpace(req.Left.ObjectType) == "" || strings.TrimSpace(req.Left.PK) == "" || strings.TrimSpace(req.Left.Property) == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "left objectType, pk, and property are required")
	}
	if strings.TrimSpace(req.Right.ObjectType) == "" || strings.TrimSpace(req.Right.PK) == "" || strings.TrimSpace(req.Right.Property) == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "right objectType, pk, and property are required")
	}
	maxLag := DefaultCorrelateLagSteps
	if req.MaxLagSteps != nil {
		maxLag = *req.MaxLagSteps
	}
	if maxLag < 0 || maxLag > MaxCorrelateLagSteps {
		return nil, apperr.BadRequest("INVALID_QUERY", "maxLagSteps must be between 0 and %d", MaxCorrelateLagSteps)
	}
	interval := strings.TrimSpace(req.Interval)
	if interval == "" {
		interval = strings.TrimSpace(req.Left.Interval)
	}
	if interval == "" {
		interval = strings.TrimSpace(req.Right.Interval)
	}
	if interval == "" {
		interval = "1h"
	}
	stepDur, err := parseTimeSeriesInterval(interval)
	if err != nil || stepDur <= 0 {
		return nil, apperr.BadRequest("INVALID_QUERY", "invalid correlation interval %q", interval)
	}
	agg := strings.TrimSpace(req.Agg)
	if agg == "" {
		agg = strings.TrimSpace(req.Left.Agg)
	}
	if agg == "" {
		agg = "avg"
	}

	var fromPtr, toPtr *time.Time
	if fs := strings.TrimSpace(req.From); fs != "" {
		t, ok := parseTimestampAny(fs)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q (use RFC3339)", fs)
		}
		fromPtr = &t
	}
	if ts := strings.TrimSpace(req.To); ts != "" {
		t, ok := parseTimestampAny(ts)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q (use RFC3339)", ts)
		}
		toPtr = &t
	}

	leftRes, err := s.GetTimeSeriesPoints(ctx, c, req.Left.ObjectType, req.Left.PK, req.Left.Property, TimeSeriesPointsRequest{
		From:            fromPtr,
		To:              toPtr,
		Interval:        interval,
		Agg:             agg,
		Limit:           req.Limit,
		OntologyVersion: req.OntologyVersion,
	})
	if err != nil {
		return nil, err
	}
	rightRes, err := s.GetTimeSeriesPoints(ctx, c, req.Right.ObjectType, req.Right.PK, req.Right.Property, TimeSeriesPointsRequest{
		From:            fromPtr,
		To:              toPtr,
		Interval:        interval,
		Agg:             agg,
		Limit:           req.Limit,
		OntologyVersion: req.OntologyVersion,
	})
	if err != nil {
		return nil, err
	}

	leftDim := strings.TrimSpace(leftRes.Dimension)
	if leftDim == "" && leftRes.Unit != "" {
		leftDim, _ = spec.DimensionOfUnit(leftRes.Unit)
	}
	rightDim := strings.TrimSpace(rightRes.Dimension)
	if rightDim == "" && rightRes.Unit != "" {
		rightDim, _ = spec.DimensionOfUnit(rightRes.Unit)
	}
	if leftDim != "" && rightDim != "" && leftDim != rightDim && !req.AllowCrossDimension {
		return nil, apperr.New(http.StatusUnprocessableEntity, "INCOMPATIBLE_PHYSICAL_UNITS",
			"cannot correlate %s.%s (%s/%s) with %s.%s (%s/%s) across distinct physical dimensions (set allowCrossDimension=true to explicitly allow)",
			req.Left.ObjectType, req.Left.Property, leftDim, leftRes.Unit,
			req.Right.ObjectType, req.Right.Property, rightDim, rightRes.Unit)
	}

	rightPoints := rightRes.Points
	unitConverted := false
	alignedDim := ""
	if leftDim != "" && leftDim == rightDim {
		alignedDim = leftDim
		if leftRes.Unit != "" && rightRes.Unit != "" && spec.CanonicalUnit(leftRes.Unit) != spec.CanonicalUnit(rightRes.Unit) {
			converted := make([]TimeSeriesPoint, len(rightRes.Points))
			for i, pt := range rightRes.Points {
				cv, cerr := spec.ConvertUnit(pt.Value, rightRes.Unit, leftRes.Unit)
				if cerr != nil {
					return nil, apperr.New(http.StatusUnprocessableEntity, "INCOMPATIBLE_PHYSICAL_UNITS",
						"failed to align correlation unit %q -> %q: %v", rightRes.Unit, leftRes.Unit, cerr)
				}
				converted[i] = TimeSeriesPoint{Timestamp: pt.Timestamp, Value: cv, Quality: pt.Quality}
			}
			rightPoints = converted
			unitConverted = true
		}
	}

	alignedCnt, bestPLag, bestP, bestSLag, bestS, lags := ComputeCrossCorrelation(leftRes.Points, rightPoints, stepDur, maxLag)
	return &TimeSeriesCorrelateResult{
		OntologyVersion:     leftRes.OntologyVersion,
		Interval:            interval,
		StepIntervalSeconds: roundPoint(stepDur.Seconds()),
		AlignedPointCount:   alignedCnt,
		MaxLagSteps:         maxLag,
		LeftUnit:            spec.CanonicalUnit(leftRes.Unit),
		RightUnit:           spec.CanonicalUnit(rightRes.Unit),
		Dimension:           alignedDim,
		UnitConverted:       unitConverted,
		BestPearsonLag:      bestPLag,
		BestPearson:         bestP,
		BestSpearmanLag:     bestSLag,
		BestSpearman:        bestS,
		Lags:                lags,
	}, nil
}

// OverlayTimeSeriesEvents extracts security-trimmed ontology state transitions, property mutations,
// and visible [ActionLog] / action execution markers within [From, To] for a target object.
func (s *Service) OverlayTimeSeriesEvents(ctx context.Context, c Caller, req TimeSeriesEventsOverlayRequest) (*TimeSeriesEventsOverlayResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	typ := strings.TrimSpace(req.ObjectType)
	pk := strings.TrimSpace(req.PK)
	if typ == "" || pk == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "objectType and pk are required")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultEventsOverlayLimit
	}
	if limit > MaxEventsOverlayLimit {
		limit = MaxEventsOverlayLimit
	}
	var fromPtr, toPtr *time.Time
	if fs := strings.TrimSpace(req.From); fs != "" {
		t, ok := parseTimestampAny(fs)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q (use RFC3339)", fs)
		}
		u := t.UTC()
		fromPtr = &u
	}
	if ts := strings.TrimSpace(req.To); ts != "" {
		t, ok := parseTimestampAny(ts)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q (use RFC3339)", ts)
		}
		u := t.UTC()
		toPtr = &u
	}
	if fromPtr != nil && toPtr != nil && !fromPtr.Before(*toPtr) {
		return nil, apperr.BadRequest("INVALID_QUERY", "'from' timestamp must be strictly before 'to'")
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	// Verify object visibility (OpenFGA + RestrictedView + Markings + Scenario).
	if _, _, err := s.Get(ctx, c, req.OntologyVersion, typ, pk); err != nil {
		return nil, err
	}

	propFilter := map[string]bool{}
	for _, pn := range req.Properties {
		pn = strings.TrimSpace(pn)
		if pn == "" {
			continue
		}
		if ot.Properties[pn] == nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "unknown property %q on %s", pn, typ)
		}
		propFilter[pn] = true
	}

	includeActions := req.IncludeActions == nil || *req.IncludeActions
	inWindow := func(ts time.Time) bool {
		if fromPtr != nil && ts.Before(*fromPtr) {
			return false
		}
		if toPtr != nil && ts.After(*toPtr) {
			return false
		}
		return true
	}

	actorCtx := c.ActorContext()
	isMaskedOnProps := func(propName string, props map[string]any) bool {
		p := ot.Properties[propName]
		if p == nil {
			return true
		}
		if p.MaskingPolicy == nil {
			return false
		}
		if props == nil {
			return false
		}
		unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, actorCtx, props)
		return err != nil || !unmasked
	}

	events := make([]TimeSeriesOverlayEvent, 0)
	seenActionRID := map[string]bool{}

	// 1. State transitions & non-redacted property changes from security-trimmed obj_history snapshots.
	if _, hasHistory := s.Store.(HistoryStore); hasHistory {
		hist, herr := s.History(ctx, c, req.OntologyVersion, typ, pk, min(limit*2, 1000))
		if herr == nil && hist != nil {
			stateMachineProp := ""
			if ot.StateMachine != nil {
				stateMachineProp = ot.StateMachine.Property
			}
			for _, sn := range hist.Snapshots {
				ts := sn.RecordedAt.UTC()
				if !inWindow(ts) {
					continue
				}
				redSet := make(map[string]bool, len(sn.Redacted))
				for _, r := range sn.Redacted {
					redSet[r] = true
				}
				changed := sn.ChangedFields
				if len(changed) == 0 && sn.AfterProps != nil {
					for k := range sn.AfterProps {
						if k != ot.PrimaryKey {
							changed = append(changed, k)
						}
					}
					sort.Strings(changed)
				}
				var visibleChanged []string
				for _, field := range changed {
					if redSet[field] {
						continue
					}
					if isMaskedOnProps(field, sn.BeforeProps) || isMaskedOnProps(field, sn.AfterProps) {
						continue
					}
					if len(propFilter) > 0 && !propFilter[field] {
						continue
					}
					var fromV, toV any
					if sn.BeforeProps != nil {
						fromV = sn.BeforeProps[field]
					}
					if sn.AfterProps != nil {
						toV = sn.AfterProps[field]
					}
					if fmt.Sprint(fromV) == fmt.Sprint(toV) && sn.Op != "CREATE" {
						continue
					}
					visibleChanged = append(visibleChanged, field)
					kind := "PROPERTY_CHANGE"
					if field == stateMachineProp {
						kind = "STATE_TRANSITION"
					}
					summary := fmt.Sprintf("%s: %v → %v", field, fromV, toV)
					if fromV == nil {
						summary = fmt.Sprintf("%s: %v", field, toV)
					}
					events = append(events, TimeSeriesOverlayEvent{
						Timestamp:  ts,
						Kind:       kind,
						ObjectType: typ,
						PK:         pk,
						Property:   field,
						FromValue:  fromV,
						ToValue:    toV,
						ActionRID:  sn.ActionRID,
						Actor:      sn.Actor,
						Summary:    summary,
					})
				}
				if includeActions && strings.TrimSpace(sn.ActionRID) != "" && !seenActionRID[sn.ActionRID] {
					seenActionRID[sn.ActionRID] = true
					sum := fmt.Sprintf("Action %s (%s)", sn.ActionRID, sn.Op)
					if len(visibleChanged) > 0 {
						sum = fmt.Sprintf("Action %s updated %s", sn.ActionRID, strings.Join(visibleChanged, ", "))
					}
					events = append(events, TimeSeriesOverlayEvent{
						Timestamp:  ts,
						Kind:       "ACTION_EXECUTED",
						ObjectType: typ,
						PK:         pk,
						ActionRID:  sn.ActionRID,
						Actor:      sn.Actor,
						Summary:    sum,
					})
				}
			}
		}
	}

	// 2. Enrich or add authorized [ActionLog] virtual records touching (typ, pk).
	if includeActions && ont.InterfaceTypes[spec.ActionLogInterfaceName] != nil {
		for _, lt := range ont.LinkTypes {
			if lt == nil || !lt.IsVirtual() || lt.Virtual.Kind != spec.VirtualActionLog || lt.Virtual.ObjectType != typ {
				continue
			}
			// Navigate from concrete object to its virtual [<Action>Log] objects using existing security-trimmed Links().
			navName := ""
			if lt.From.ObjectType == typ {
				navName = lt.From.APIName
			} else if lt.To.ObjectType == typ {
				navName = lt.To.APIName
			}
			if navName == "" {
				continue
			}
			logPage, lerr := s.Links(ctx, c, req.OntologyVersion, typ, pk, navName, min(limit, MaxPageSize))
			if lerr != nil || logPage == nil {
				continue
			}
			for _, lv := range logPage.Data {
				rid := lv.PK
				rawTS, _ := lv.Properties["executedAt"]
				var ts time.Time
				switch x := rawTS.(type) {
				case time.Time:
					ts = x.UTC()
				case string:
					if parsed, ok := parseTimestampAny(x); ok {
						ts = parsed.UTC()
					}
				}
				if ts.IsZero() || !inWindow(ts) {
					continue
				}
				actType, _ := lv.Properties["actionType"].(string)
				if actType == "" {
					actType = lt.Virtual.ActionType
				}
				actorID, _ := lv.Properties["actorId"].(string)
				statusStr, _ := lv.Properties["status"].(string)
				if seenActionRID[rid] {
					for i := range events {
						if events[i].Kind == "ACTION_EXECUTED" && events[i].ActionRID == rid {
							events[i].ActionType = actType
							if actorID != "" {
								events[i].Actor = actorID
							}
							events[i].Summary = fmt.Sprintf("%s (%s)", actType, statusStr)
						}
					}
					continue
				}
				seenActionRID[rid] = true
				events = append(events, TimeSeriesOverlayEvent{
					Timestamp:  ts,
					Kind:       "ACTION_EXECUTED",
					ObjectType: typ,
					PK:         pk,
					ActionType: actType,
					ActionRID:  rid,
					Actor:      actorID,
					Summary:    fmt.Sprintf("%s (%s)", actType, statusStr),
				})
			}
		}
	}

	sort.Slice(events, func(i, j int) bool {
		if !events[i].Timestamp.Equal(events[j].Timestamp) {
			return events[i].Timestamp.Before(events[j].Timestamp)
		}
		if events[i].Kind != events[j].Kind {
			return events[i].Kind < events[j].Kind
		}
		return events[i].Summary < events[j].Summary
	})
	if len(events) > limit {
		events = events[len(events)-limit:]
	}

	res := &TimeSeriesEventsOverlayResult{
		ObjectType:      typ,
		PK:              pk,
		OntologyVersion: ont.Version,
		Events:          events,
	}
	if fromPtr != nil {
		res.From = fromPtr.Format(time.RFC3339)
	}
	if toPtr != nil {
		res.To = toPtr.Format(time.RFC3339)
	}
	return res, nil
}

func (h *Handler) timeseriesCorrelate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TimeSeriesCorrelateRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.CorrelateTimeSeries(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "TIMESERIES_CORRELATE", req.Left.ObjectType, req.Left.PK, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "TIMESERIES_CORRELATE",
		ObjectType:    req.Left.ObjectType,
		ObjectPK:      req.Left.PK,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Lags),
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"rightObjectType": req.Right.ObjectType,
			"rightPk":         req.Right.PK,
			"maxLagSteps":     res.MaxLagSteps,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) timeseriesEventsOverlay(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TimeSeriesEventsOverlayRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.OverlayTimeSeriesEvents(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "TIMESERIES_EVENTS_OVERLAY", req.ObjectType, req.PK, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "TIMESERIES_EVENTS_OVERLAY",
		ObjectType:    res.ObjectType,
		ObjectPK:      res.PK,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Events),
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"eventCount": len(res.Events),
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

// Unused import guard for slices in case helper expands later.
var _ = slices.Contains[[]string, string]
