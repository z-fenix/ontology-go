package query

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const (
	// MaxFormulaSeriesInputs bounds how many external timeseries inputs one formula request can load.
	MaxFormulaSeriesInputs = 10
	// MaxFormulaSteps bounds how many sequential operators one formula pipeline can execute.
	MaxFormulaSteps = 20
	// MaxFormulaWindow caps trailing rolling window sizes.
	MaxFormulaWindow = 500
	// MaxDetectedTimeWindows caps how many contiguous anomaly windows one detectWindows step returns.
	MaxDetectedTimeWindows = 500
	// MaxForecastHorizonSteps caps future prediction steps for the deterministic forecast operator.
	MaxForecastHorizonSteps = 365
)

// TimeSeriesFormulaRef references one object timeseries property to load as a named input series.
type TimeSeriesFormulaRef struct {
	Alias      string `json:"alias"`
	ObjectType string `json:"objectType"`
	PK         string `json:"pk"`
	Property   string `json:"property"`
	Interval   string `json:"interval,omitempty"`
	Agg        string `json:"agg,omitempty"`
}

// TimeSeriesFormulaStep declares one stateless pure-Go transformation step in a Quiver formula pipeline.
type TimeSeriesFormulaStep struct {
	Output         string   `json:"output"`
	Op             string   `json:"op"`                       // rollingMean | rollingStd | rollingMin | rollingMax | derivative | cumsum | shift | binaryOp | zscoreAnomaly | detectWindows | convertUnit
	Input          string   `json:"input,omitempty"`          // source series alias for unary operators
	Left           string   `json:"left,omitempty"`           // left series alias for binaryOp
	Right          string   `json:"right,omitempty"`          // right series alias for binaryOp
	BinaryOp       string   `json:"binaryOp,omitempty"`       // add | sub | mul | div
	Window         int      `json:"window,omitempty"`         // rolling / zscore window (>= 2)
	Shift          string   `json:"shift,omitempty"`          // signed duration e.g. "1h", "-15m", "1d"
	Sigma          float64  `json:"sigma,omitempty"`          // zscoreAnomaly sigma threshold (default 2.5)
	ThresholdOp    string   `json:"thresholdOp,omitempty"`    // detectWindows: gt | gte | lt | lte (omit to consume upstream Anomaly flags)
	ThresholdValue *float64 `json:"thresholdValue,omitempty"` // detectWindows: finite threshold value when thresholdOp is set
	MinDuration    string   `json:"minDuration,omitempty"`    // detectWindows: minimum contiguous window duration (e.g. "5m")
	MaxGap         string   `json:"maxGap,omitempty"`         // detectWindows: merge adjacent runs separated by <= maxGap (e.g. "10m")
	FromUnit       string   `json:"fromUnit,omitempty"`       // convertUnit: source unit (defaults to input series unit)
	ToUnit         string   `json:"toUnit,omitempty"`         // convertUnit: target physical unit in the same dimension
	Method         string   `json:"method,omitempty"`         // forecast: linear | holt_winters
	ForecastMethod string   `json:"forecastMethod,omitempty"` // forecast: alias for method
	HorizonSteps   int      `json:"horizonSteps,omitempty"`   // forecast: future horizon steps (1..365)
	PeriodSteps    int      `json:"periodSteps,omitempty"`    // forecast: optional seasonal period (>= 2) for additive holt_winters
	Damping        *float64 `json:"damping,omitempty"`        // forecast: optional trend damping phi in (0, 1]
	Alpha          *float64 `json:"alpha,omitempty"`          // forecast: optional level smoothing in (0, 1)
	Beta           *float64 `json:"beta,omitempty"`           // forecast: optional trend smoothing in (0, 1)
	Gamma          *float64 `json:"gamma,omitempty"`          // forecast: optional seasonal smoothing in (0, 1)
}

// TimeSeriesFormulaRequest evaluates a deterministic multi-step formula over authorized timeseries inputs.
type TimeSeriesFormulaRequest struct {
	Series          []TimeSeriesFormulaRef  `json:"series"`
	From            string                  `json:"from,omitempty"`
	To              string                  `json:"to,omitempty"`
	Limit           int                     `json:"limit,omitempty"`
	Steps           []TimeSeriesFormulaStep `json:"steps"`
	OntologyVersion *int64                  `json:"ontologyVersion,omitempty"`
}

// TimeSeriesFormulaPoint extends TimeSeriesPoint with optional anomaly band and forecast interval metadata.
type TimeSeriesFormulaPoint struct {
	Timestamp time.Time `json:"ts"`
	Value     float64   `json:"value"`
	Mean      *float64  `json:"mean,omitempty"`
	UpperBand *float64  `json:"upperBand,omitempty"`
	LowerBand *float64  `json:"lowerBand,omitempty"`
	ZScore    *float64  `json:"zscore,omitempty"`
	Anomaly   bool      `json:"anomaly,omitempty"`
	Forecast  bool      `json:"forecast,omitempty"`
	Lower80   *float64  `json:"lower80,omitempty"`
	Upper80   *float64  `json:"upper80,omitempty"`
	Lower95   *float64  `json:"lower95,omitempty"`
	Upper95   *float64  `json:"upper95,omitempty"`
}

// TimeWindow is one contiguous anomaly or threshold-breach interval emitted by detectWindows.
type TimeWindow struct {
	Start           time.Time `json:"start"`
	End             time.Time `json:"end"`
	DurationSeconds float64   `json:"durationSeconds"`
	PointCount      int       `json:"pointCount"`
	PeakValue       float64   `json:"peakValue"`
	MeanValue       float64   `json:"meanValue"`
	Ongoing         bool      `json:"ongoing"`
	ObjectType      string    `json:"objectType,omitempty"`
	PK              string    `json:"pk,omitempty"`
}

// TimeSeriesFormulaSeries is one named input or derived series returned in TimeSeriesFormulaResult.
type TimeSeriesFormulaSeries struct {
	Alias            string                   `json:"alias"`
	Op               string                   `json:"op,omitempty"`
	Unit             string                   `json:"unit,omitempty"`
	Dimension        string                   `json:"dimension,omitempty"`
	AnomalyCount     int                      `json:"anomalyCount,omitempty"`
	Points           []TimeSeriesFormulaPoint `json:"points"`
	Windows          []TimeWindow             `json:"windows,omitempty"`
	DetectedWindows  []TimeWindow             `json:"detectedWindows,omitempty"`
	WindowsTruncated bool                     `json:"windowsTruncated,omitempty"`
}

// TimeSeriesFormulaResult is returned by POST /api/v1/ontologies/{ont}/timeseries/formula.
type TimeSeriesFormulaResult struct {
	OntologyVersion int64                     `json:"ontologyVersion"`
	Series          []TimeSeriesFormulaSeries `json:"series"`
}

func parseSignedTimeSeriesDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, apperr.BadRequest("INVALID_FORMULA", "shift duration is required")
	}
	sign := time.Duration(1)
	if strings.HasPrefix(s, "-") {
		sign = -1
		s = strings.TrimSpace(s[1:])
	} else if strings.HasPrefix(s, "+") {
		s = strings.TrimSpace(s[1:])
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n < 0 || n > 3650 {
			return 0, apperr.BadRequest("INVALID_FORMULA", "invalid shift duration %q", raw)
		}
		return sign * time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, apperr.BadRequest("INVALID_FORMULA", "invalid shift duration %q: %v", raw, err)
	}
	return sign * d, nil
}

func parseNonNegativeWindowDuration(raw, field string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || s == "0" || s == "0s" || s == "0m" || s == "0h" || s == "0d" {
		return 0, nil
	}
	if strings.HasPrefix(s, "-") {
		return 0, apperr.BadRequest("INVALID_FORMULA", "%s must be a non-negative duration, got %q", field, raw)
	}
	d, err := parseTimeSeriesInterval(s)
	if err != nil || d < 0 {
		return 0, apperr.BadRequest("INVALID_FORMULA", "invalid %s duration %q", field, raw)
	}
	return d, nil
}

// RunTimeSeriesFormulaPipeline executes a stateless pure-Go formula pipeline over named input series.
func RunTimeSeriesFormulaPipeline(inputs map[string][]TimeSeriesPoint, units map[string]string, steps []TimeSeriesFormulaStep) ([]TimeSeriesFormulaSeries, error) {
	return RunTimeSeriesFormulaPipelineWithUnits(inputs, units, nil, nil, steps)
}

// RunTimeSeriesFormulaPipelineWithOrigins executes a stateless pure-Go formula pipeline while preserving
// (objectType, pk) lineage from input series through derived steps so detectWindows can attach drill-down targets.
func RunTimeSeriesFormulaPipelineWithOrigins(
	inputs map[string][]TimeSeriesPoint,
	units map[string]string,
	origins map[string][2]string,
	steps []TimeSeriesFormulaStep,
) ([]TimeSeriesFormulaSeries, error) {
	return RunTimeSeriesFormulaPipelineWithUnits(inputs, units, nil, origins, steps)
}

// RunTimeSeriesFormulaPipelineWithUnits executes a stateless pure-Go formula pipeline while preserving
// physical unit/dimension metadata (VT004) and (objectType, pk) lineage across all operators.
func RunTimeSeriesFormulaPipelineWithUnits(
	inputs map[string][]TimeSeriesPoint,
	units map[string]string,
	dimensions map[string]string,
	origins map[string][2]string,
	steps []TimeSeriesFormulaStep,
) ([]TimeSeriesFormulaSeries, error) {
	if len(steps) == 0 {
		return nil, apperr.BadRequest("INVALID_FORMULA", "steps must declare at least one operator")
	}
	if len(steps) > MaxFormulaSteps {
		return nil, apperr.BadRequest("INVALID_FORMULA", "steps exceeds maximum %d", MaxFormulaSteps)
	}
	state := make(map[string][]TimeSeriesFormulaPoint, len(inputs)+len(steps))
	stepUnits := make(map[string]string, len(inputs)+len(steps))
	stepDims := make(map[string]string, len(inputs)+len(steps))
	for alias, u := range units {
		stepUnits[alias] = strings.TrimSpace(u)
	}
	for alias, d := range dimensions {
		stepDims[alias] = strings.TrimSpace(d)
	}
	for alias := range inputs {
		if stepDims[alias] == "" && stepUnits[alias] != "" {
			if d, ok := spec.DimensionOfUnit(stepUnits[alias]); ok {
				stepDims[alias] = d
			}
		}
	}
	stepOrigins := make(map[string][2]string, len(inputs)+len(steps))
	for alias, org := range origins {
		stepOrigins[alias] = org
	}
	order := make([]string, 0, len(inputs)+len(steps))
	inputKeys := make([]string, 0, len(inputs))
	for alias := range inputs {
		inputKeys = append(inputKeys, alias)
	}
	sort.Strings(inputKeys)

	results := make([]TimeSeriesFormulaSeries, 0, len(inputs)+len(steps))
	for _, alias := range inputKeys {
		rawPts := inputs[alias]
		pts := make([]TimeSeriesFormulaPoint, len(rawPts))
		for i, p := range rawPts {
			pts[i] = TimeSeriesFormulaPoint{Timestamp: p.Timestamp.UTC(), Value: p.Value}
		}
		state[alias] = pts
		order = append(order, alias)
		results = append(results, TimeSeriesFormulaSeries{
			Alias:     alias,
			Op:        "input",
			Unit:      stepUnits[alias],
			Dimension: stepDims[alias],
			Points:    pts,
		})
	}

	resolveSeriesDim := func(alias string) (string, string) {
		u := strings.TrimSpace(stepUnits[alias])
		d := strings.TrimSpace(stepDims[alias])
		if d == "" && u != "" {
			if inferred, ok := spec.DimensionOfUnit(u); ok {
				d = inferred
			}
		}
		return u, d
	}

	for idx, step := range steps {
		outAlias := strings.TrimSpace(step.Output)
		if outAlias == "" {
			return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d].output is required", idx)
		}
		op := strings.TrimSpace(step.Op)
		var outPts []TimeSeriesFormulaPoint
		var anomalyCount int
		var outUnit string
		var outDim string
		var outWindows []TimeWindow
		var outWindowsTruncated bool
		var outOrigin [2]string

		switch op {
		case "rollingMean", "rollingStd", "rollingMin", "rollingMax":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			w := step.Window
			if w < 2 || w > MaxFormulaWindow {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: %s window must be between 2 and %d", idx, op, MaxFormulaWindow)
			}
			outOrigin = stepOrigins[inAlias]
			outUnit, outDim = resolveSeriesDim(inAlias)
			outPts = make([]TimeSeriesFormulaPoint, len(src))
			for i := range src {
				start := i - w + 1
				if start < 0 {
					start = 0
				}
				win := src[start : i+1]
				var val float64
				switch op {
				case "rollingMean":
					sum := 0.0
					for _, p := range win {
						sum += p.Value
					}
					val = sum / float64(len(win))
				case "rollingStd":
					sum := 0.0
					for _, p := range win {
						sum += p.Value
					}
					mean := sum / float64(len(win))
					varSq := 0.0
					for _, p := range win {
						d := p.Value - mean
						varSq += d * d
					}
					val = math.Sqrt(varSq / float64(len(win)))
				case "rollingMin":
					val = win[0].Value
					for _, p := range win[1:] {
						if p.Value < val {
							val = p.Value
						}
					}
				case "rollingMax":
					val = win[0].Value
					for _, p := range win[1:] {
						if p.Value > val {
							val = p.Value
						}
					}
				}
				outPts[i] = TimeSeriesFormulaPoint{Timestamp: src[i].Timestamp, Value: val}
			}

		case "derivative":
			src, ok := state[strings.TrimSpace(step.Input)]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			outOrigin = stepOrigins[strings.TrimSpace(step.Input)]
			outPts = make([]TimeSeriesFormulaPoint, 0, max(0, len(src)-1))
			for i := 1; i < len(src); i++ {
				dt := src[i].Timestamp.Sub(src[i-1].Timestamp).Seconds()
				if dt <= 0 {
					continue
				}
				outPts = append(outPts, TimeSeriesFormulaPoint{
					Timestamp: src[i].Timestamp,
					Value:     (src[i].Value - src[i-1].Value) / dt,
				})
			}

		case "cumsum":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			outOrigin = stepOrigins[inAlias]
			outUnit, outDim = resolveSeriesDim(inAlias)
			outPts = make([]TimeSeriesFormulaPoint, len(src))
			running := 0.0
			for i, p := range src {
				running += p.Value
				outPts[i] = TimeSeriesFormulaPoint{Timestamp: p.Timestamp, Value: running}
			}

		case "shift":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			outOrigin = stepOrigins[inAlias]
			delta, derr := parseSignedTimeSeriesDuration(step.Shift)
			if derr != nil {
				return nil, derr
			}
			outUnit, outDim = resolveSeriesDim(inAlias)
			outPts = make([]TimeSeriesFormulaPoint, len(src))
			for i, p := range src {
				outPts[i] = TimeSeriesFormulaPoint{Timestamp: p.Timestamp.Add(delta).UTC(), Value: p.Value}
			}

		case "binaryOp":
			leftAlias := strings.TrimSpace(step.Left)
			rightAlias := strings.TrimSpace(step.Right)
			left, okL := state[leftAlias]
			right, okR := state[rightAlias]
			if !okL {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown left series %q", idx, step.Left)
			}
			if !okR {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown right series %q", idx, step.Right)
			}
			if stepOrigins[leftAlias] == stepOrigins[rightAlias] {
				outOrigin = stepOrigins[leftAlias]
			}
			bop := strings.ToLower(strings.TrimSpace(step.BinaryOp))
			switch bop {
			case "add", "sub", "mul", "div":
			default:
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unsupported binaryOp %q (use add, sub, mul, or div)", idx, step.BinaryOp)
			}
			leftU, leftDim := resolveSeriesDim(leftAlias)
			rightU, rightDim := resolveSeriesDim(rightAlias)
			var targetU string
			convertOperands := false
			if bop == "add" || bop == "sub" {
				if leftDim != "" && rightDim != "" && leftDim != rightDim {
					return nil, apperr.New(http.StatusUnprocessableEntity, "INCOMPATIBLE_PHYSICAL_UNITS",
						"steps[%d]: cannot %s series %q (%s/%s) and %q (%s/%s) across distinct physical dimensions",
						idx, bop, leftAlias, leftDim, leftU, rightAlias, rightDim, rightU)
				}
				if leftDim != "" && leftDim == rightDim && leftU != "" && rightU != "" {
					targetU = strings.TrimSpace(step.ToUnit)
					if targetU == "" {
						targetU = spec.CanonicalUnit(leftU)
					} else {
						targetU = spec.CanonicalUnit(targetU)
						if !spec.ValidUnitForDimension(leftDim, targetU) {
							return nil, apperr.New(http.StatusUnprocessableEntity, "INCOMPATIBLE_PHYSICAL_UNITS",
								"steps[%d]: toUnit %q does not belong to physical dimension %q", idx, step.ToUnit, leftDim)
						}
					}
					outUnit = targetU
					outDim = leftDim
					convertOperands = spec.CanonicalUnit(leftU) != targetU || spec.CanonicalUnit(rightU) != targetU
				} else if leftU != "" && rightU == "" {
					outUnit = leftU
					outDim = leftDim
				} else if rightU != "" && leftU == "" {
					outUnit = rightU
					outDim = rightDim
				}
			}
			rightByMS := make(map[int64]float64, len(right))
			for _, rp := range right {
				rightByMS[rp.Timestamp.UnixMilli()] = rp.Value
			}
			outPts = make([]TimeSeriesFormulaPoint, 0, min(len(left), len(right)))
			for _, lp := range left {
				rv, matched := rightByMS[lp.Timestamp.UnixMilli()]
				if !matched {
					continue
				}
				lv := lp.Value
				if convertOperands {
					var cerr error
					if spec.CanonicalUnit(leftU) != targetU {
						lv, cerr = spec.ConvertUnit(lv, leftU, targetU)
						if cerr != nil {
							return nil, apperr.New(http.StatusUnprocessableEntity, "INCOMPATIBLE_PHYSICAL_UNITS",
								"steps[%d]: convert left unit %q -> %q: %v", idx, leftU, targetU, cerr)
						}
					}
					if spec.CanonicalUnit(rightU) != targetU {
						rv, cerr = spec.ConvertUnit(rv, rightU, targetU)
						if cerr != nil {
							return nil, apperr.New(http.StatusUnprocessableEntity, "INCOMPATIBLE_PHYSICAL_UNITS",
								"steps[%d]: convert right unit %q -> %q: %v", idx, rightU, targetU, cerr)
						}
					}
				}
				var val float64
				switch bop {
				case "add":
					val = lv + rv
				case "sub":
					val = lv - rv
				case "mul":
					val = lv * rv
				case "div":
					if rv == 0 {
						continue
					}
					val = lv / rv
				}
				if math.IsNaN(val) || math.IsInf(val, 0) {
					continue
				}
				outPts = append(outPts, TimeSeriesFormulaPoint{Timestamp: lp.Timestamp, Value: val})
			}

		case "zscoreAnomaly":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			w := step.Window
			if w == 0 {
				w = 5
			}
			if w < 2 || w > MaxFormulaWindow {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: zscoreAnomaly window must be between 2 and %d", idx, MaxFormulaWindow)
			}
			sigma := step.Sigma
			if sigma == 0 {
				sigma = 2.5
			}
			if sigma <= 0 || math.IsNaN(sigma) || math.IsInf(sigma, 0) {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: zscoreAnomaly sigma must be > 0", idx)
			}
			outOrigin = stepOrigins[inAlias]
			outUnit, outDim = resolveSeriesDim(inAlias)
			outPts = make([]TimeSeriesFormulaPoint, len(src))
			for i := range src {
				start := i - w + 1
				if start < 0 {
					start = 0
				}
				win := src[start : i+1]
				sum := 0.0
				for _, p := range win {
					sum += p.Value
				}
				mean := sum / float64(len(win))
				varSq := 0.0
				for _, p := range win {
					d := p.Value - mean
					varSq += d * d
				}
				std := math.Sqrt(varSq / float64(len(win)))
				z := 0.0
				if std > 0 {
					z = (src[i].Value - mean) / std
				}
				upper := mean + sigma*std
				lower := mean - sigma*std
				anom := std > 0 && math.Abs(z) >= sigma
				if anom {
					anomalyCount++
				}
				mCopy, uCopy, lCopy, zCopy := mean, upper, lower, z
				outPts[i] = TimeSeriesFormulaPoint{
					Timestamp: src[i].Timestamp,
					Value:     src[i].Value,
					Mean:      &mCopy,
					UpperBand: &uCopy,
					LowerBand: &lCopy,
					ZScore:    &zCopy,
					Anomaly:   anom,
				}
			}

		case "detectWindows":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			outOrigin = stepOrigins[inAlias]
			outUnit, outDim = resolveSeriesDim(inAlias)
			top := strings.ToLower(strings.TrimSpace(step.ThresholdOp))
			var tVal float64
			if top != "" {
				switch top {
				case "gt", "gte", "lt", "lte":
				default:
					return nil, apperr.BadRequest("INVALID_FORMULA",
						"steps[%d]: unsupported thresholdOp %q (expected gt, gte, lt, or lte)", idx, step.ThresholdOp)
				}
				if step.ThresholdValue == nil || math.IsNaN(*step.ThresholdValue) || math.IsInf(*step.ThresholdValue, 0) {
					return nil, apperr.BadRequest("INVALID_FORMULA",
						"steps[%d]: detectWindows with thresholdOp %q requires a finite thresholdValue", idx, top)
				}
				tVal = *step.ThresholdValue
			} else if step.ThresholdValue != nil {
				return nil, apperr.BadRequest("INVALID_FORMULA",
					"steps[%d]: detectWindows thresholdValue requires thresholdOp (gt, gte, lt, or lte)", idx)
			}
			minDur, derr := parseNonNegativeWindowDuration(step.MinDuration, "minDuration")
			if derr != nil {
				return nil, derr
			}
			maxGap, gerr := parseNonNegativeWindowDuration(step.MaxGap, "maxGap")
			if gerr != nil {
				return nil, gerr
			}
			outPts, outWindows, outWindowsTruncated, anomalyCount = evalDetectWindows(src, top, tVal, minDur, maxGap, outOrigin)

		case "detectAnomalies":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			method := strings.ToLower(strings.TrimSpace(step.Method))
			if method == "" {
				method = "rolling_zscore"
			}
			if method != "rolling_zscore" && method != "rolling_mad" {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unsupported detectAnomalies method %q (expected rolling_zscore or rolling_mad)", idx, step.Method)
			}
			w := step.Window
			if w == 0 {
				w = 10
			}
			if w < 3 || w > MaxFormulaWindow {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: detectAnomalies window must be between 3 and %d", idx, MaxFormulaWindow)
			}
			sigma := step.Sigma
			if sigma == 0 {
				sigma = 3.0
			}
			if sigma <= 0 || math.IsNaN(sigma) || math.IsInf(sigma, 0) {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: detectAnomalies sigma must be > 0", idx)
			}
			minDur, derr := parseNonNegativeWindowDuration(step.MinDuration, "minDuration")
			if derr != nil {
				return nil, derr
			}
			maxGap, gerr := parseNonNegativeWindowDuration(step.MaxGap, "maxGap")
			if gerr != nil {
				return nil, gerr
			}
			outOrigin = stepOrigins[inAlias]
			outUnit, outDim = resolveSeriesDim(inAlias)
			rawPts := evalDetectAnomaliesPoints(src, method, w, sigma)
			outPts, outWindows, outWindowsTruncated, anomalyCount = evalDetectWindows(rawPts, "", 0, minDur, maxGap, outOrigin)

		case "convertUnit":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			fromU := strings.TrimSpace(step.FromUnit)
			if fromU == "" {
				fromU = strings.TrimSpace(stepUnits[inAlias])
			}
			toU := strings.TrimSpace(step.ToUnit)
			if fromU == "" || toU == "" {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: convertUnit requires fromUnit (or input series unit) and toUnit", idx)
			}
			if _, cerr := spec.ConvertUnit(0, fromU, toU); cerr != nil {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: convertUnit: %v", idx, cerr)
			}
			outOrigin = stepOrigins[inAlias]
			outUnit = spec.CanonicalUnit(toU)
			if d, ok := spec.DimensionOfUnit(outUnit); ok {
				outDim = d
			}
			outPts = make([]TimeSeriesFormulaPoint, len(src))
			for i, pt := range src {
				cv, cerr := spec.ConvertUnit(pt.Value, fromU, toU)
				if cerr != nil {
					return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: convertUnit: %v", idx, cerr)
				}
				cp := pt
				cp.Value = cv
				if pt.Mean != nil {
					if mv, merr := spec.ConvertUnit(*pt.Mean, fromU, toU); merr == nil {
						cp.Mean = &mv
					}
				}
				if pt.UpperBand != nil {
					if uv, uerr := spec.ConvertUnit(*pt.UpperBand, fromU, toU); uerr == nil {
						cp.UpperBand = &uv
					}
				}
				if pt.LowerBand != nil {
					if lv, lerr := spec.ConvertUnit(*pt.LowerBand, fromU, toU); lerr == nil {
						cp.LowerBand = &lv
					}
				}
				outPts[i] = cp
			}

		case "forecast":
			inAlias := strings.TrimSpace(step.Input)
			src, ok := state[inAlias]
			if !ok {
				return nil, apperr.BadRequest("INVALID_FORMULA", "steps[%d]: unknown input series %q", idx, step.Input)
			}
			fPts, ferr := runForecastStep(src, step, idx)
			if ferr != nil {
				return nil, ferr
			}
			outOrigin = stepOrigins[inAlias]
			outUnit, outDim = resolveSeriesDim(inAlias)
			outPts = fPts

		default:
			return nil, apperr.BadRequest("INVALID_FORMULA",
				"steps[%d]: unsupported operator %q (expected rollingMean, rollingStd, rollingMin, rollingMax, derivative, cumsum, shift, binaryOp, zscoreAnomaly, detectWindows, detectAnomalies, convertUnit, or forecast)",
				idx, op)
		}

		state[outAlias] = outPts
		stepUnits[outAlias] = outUnit
		stepDims[outAlias] = outDim
		stepOrigins[outAlias] = outOrigin
		order = append(order, outAlias)
		var detectedWins []TimeWindow
		if len(outWindows) > 0 {
			detectedWins = outWindows
		}
		results = append(results, TimeSeriesFormulaSeries{
			Alias:            outAlias,
			Op:               op,
			Unit:             outUnit,
			Dimension:        outDim,
			AnomalyCount:     anomalyCount,
			Points:           outPts,
			Windows:          outWindows,
			DetectedWindows:  detectedWins,
			WindowsTruncated: outWindowsTruncated,
		})
	}
	_ = order
	return results, nil
}

func medianFloat64(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2.0
}

func evalDetectAnomaliesPoints(src []TimeSeriesFormulaPoint, method string, w int, sigma float64) []TimeSeriesFormulaPoint {
	out := make([]TimeSeriesFormulaPoint, len(src))
	vals := make([]float64, 0, w)
	devs := make([]float64, 0, w)
	for i := range src {
		start := i - w + 1
		if start < 0 {
			start = 0
		}
		win := src[start : i+1]
		var center, scale float64
		if method == "rolling_mad" {
			vals = vals[:0]
			for _, p := range win {
				vals = append(vals, p.Value)
			}
			center = medianFloat64(vals)
			devs = devs[:0]
			sumAbs := 0.0
			for _, v := range vals {
				d := math.Abs(v - center)
				devs = append(devs, d)
				sumAbs += d
			}
			mad := medianFloat64(devs)
			if mad > 0 {
				scale = 1.4826 * mad
			} else if len(devs) > 0 {
				// Flat baseline fallback: catch spikes off constant baselines while pure flatlines keep scale=0.
				meanAbsDev := sumAbs / float64(len(devs))
				if meanAbsDev > 0 {
					scale = 1.2533141373155001 * meanAbsDev
				}
			}
		} else {
			sum := 0.0
			for _, p := range win {
				sum += p.Value
			}
			center = sum / float64(len(win))
			varSq := 0.0
			for _, p := range win {
				d := p.Value - center
				varSq += d * d
			}
			scale = math.Sqrt(varSq / float64(len(win)))
		}
		score := 0.0
		if scale > 0 {
			score = (src[i].Value - center) / scale
		}
		upper := center + sigma*scale
		lower := center - sigma*scale
		anom := scale > 0 && math.Abs(score) >= sigma
		cCopy, uCopy, lCopy, zCopy := center, upper, lower, score
		out[i] = TimeSeriesFormulaPoint{
			Timestamp: src[i].Timestamp,
			Value:     src[i].Value,
			Mean:      &cCopy,
			UpperBand: &uCopy,
			LowerBand: &lCopy,
			ZScore:    &zCopy,
			Anomaly:   anom,
		}
	}
	return out
}

func evalDetectWindows(
	src []TimeSeriesFormulaPoint,
	thresholdOp string,
	thresholdVal float64,
	minDur, maxGap time.Duration,
	origin [2]string,
) ([]TimeSeriesFormulaPoint, []TimeWindow, bool, int) {
	isHit := func(p TimeSeriesFormulaPoint) bool {
		switch thresholdOp {
		case "gt":
			return p.Value > thresholdVal
		case "gte":
			return p.Value >= thresholdVal
		case "lt":
			return p.Value < thresholdVal
		case "lte":
			return p.Value <= thresholdVal
		default:
			return p.Anomaly
		}
	}

	type rawRun struct {
		indices []int
	}
	var runs []rawRun
	for i, p := range src {
		if !isHit(p) {
			continue
		}
		if len(runs) == 0 {
			runs = append(runs, rawRun{indices: []int{i}})
			continue
		}
		last := &runs[len(runs)-1]
		prevIdx := last.indices[len(last.indices)-1]
		if i == prevIdx+1 {
			last.indices = append(last.indices, i)
			continue
		}
		// Bridge gaps <= maxGap between consecutive triggered runs.
		if maxGap > 0 && src[i].Timestamp.Sub(src[prevIdx].Timestamp) <= maxGap {
			last.indices = append(last.indices, i)
			continue
		}
		runs = append(runs, rawRun{indices: []int{i}})
	}

	survivingIdx := make(map[int]bool, len(src))
	windows := make([]TimeWindow, 0, len(runs))
	for _, r := range runs {
		firstIdx := r.indices[0]
		lastIdx := r.indices[len(r.indices)-1]
		startTS := src[firstIdx].Timestamp.UTC()
		endTS := src[lastIdx].Timestamp.UTC()
		dur := endTS.Sub(startTS)
		if minDur > 0 && dur < minDur {
			continue
		}
		sum := 0.0
		peak := src[firstIdx].Value
		peakScore := -1.0
		for _, idx := range r.indices {
			pt := src[idx]
			survivingIdx[idx] = true
			sum += pt.Value
			switch thresholdOp {
			case "lt", "lte":
				if pt.Value < peak {
					peak = pt.Value
				}
			case "gt", "gte":
				if pt.Value > peak {
					peak = pt.Value
				}
			default:
				score := math.Abs(pt.Value)
				if pt.ZScore != nil {
					score = math.Abs(*pt.ZScore)
				}
				if score > peakScore {
					peakScore = score
					peak = pt.Value
				}
			}
		}
		windows = append(windows, TimeWindow{
			Start:           startTS,
			End:             endTS,
			DurationSeconds: roundPoint(dur.Seconds()),
			PointCount:      len(r.indices),
			PeakValue:       roundPoint(peak),
			MeanValue:       roundPoint(sum / float64(len(r.indices))),
			Ongoing:         lastIdx == len(src)-1,
			ObjectType:      origin[0],
			PK:              origin[1],
		})
	}

	truncated := false
	if len(windows) > MaxDetectedTimeWindows {
		truncated = true
		windows = windows[len(windows)-MaxDetectedTimeWindows:]
	}

	outPts := make([]TimeSeriesFormulaPoint, len(src))
	anomalyPts := 0
	for i, p := range src {
		cp := p
		cp.Anomaly = survivingIdx[i]
		if cp.Anomaly {
			anomalyPts++
		}
		outPts[i] = cp
	}
	return outPts, windows, truncated, anomalyPts
}

// EvaluateTimeSeriesFormula loads every requested input series through GetTimeSeriesPoints (enforcing full
// OpenFGA, RestrictedView, CBAC Marking, and Clearance checks) and executes the deterministic formula pipeline.
func (s *Service) EvaluateTimeSeriesFormula(ctx context.Context, c Caller, req TimeSeriesFormulaRequest) (*TimeSeriesFormulaResult, error) {
	if len(req.Series) == 0 {
		return nil, apperr.BadRequest("INVALID_FORMULA", "series must include at least one timeseries input")
	}
	if len(req.Series) > MaxFormulaSeriesInputs {
		return nil, apperr.BadRequest("INVALID_FORMULA", "series exceeds maximum %d inputs", MaxFormulaSeriesInputs)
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

	inputs := make(map[string][]TimeSeriesPoint, len(req.Series))
	units := make(map[string]string, len(req.Series))
	dimensions := make(map[string]string, len(req.Series))
	origins := make(map[string][2]string, len(req.Series))
	var ontVer int64
	for i, ref := range req.Series {
		alias := strings.TrimSpace(ref.Alias)
		if alias == "" {
			return nil, apperr.BadRequest("INVALID_FORMULA", "series[%d].alias is required", i)
		}
		if _, dup := inputs[alias]; dup {
			return nil, apperr.BadRequest("INVALID_FORMULA", "duplicate series alias %q", alias)
		}
		ptsRes, err := s.GetTimeSeriesPoints(ctx, c, ref.ObjectType, ref.PK, ref.Property, TimeSeriesPointsRequest{
			From:            fromPtr,
			To:              toPtr,
			Interval:        ref.Interval,
			Agg:             ref.Agg,
			Limit:           req.Limit,
			OntologyVersion: req.OntologyVersion,
		})
		if err != nil {
			return nil, err
		}
		ontVer = ptsRes.OntologyVersion
		inputs[alias] = ptsRes.Points
		units[alias] = ptsRes.Unit
		dimensions[alias] = ptsRes.Dimension
		origins[alias] = [2]string{ref.ObjectType, ref.PK}
	}

	outSeries, err := RunTimeSeriesFormulaPipelineWithUnits(inputs, units, dimensions, origins, req.Steps)
	if err != nil {
		return nil, err
	}
	return &TimeSeriesFormulaResult{
		OntologyVersion: ontVer,
		Series:          outSeries,
	}, nil
}

func (h *Handler) timeseriesFormula(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TimeSeriesFormulaRequest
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
	res, err := h.Service.EvaluateTimeSeriesFormula(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "TIMESERIES_FORMULA", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	firstType, firstPK := "", ""
	if len(req.Series) > 0 {
		firstType = req.Series[0].ObjectType
		firstPK = req.Series[0].PK
	}
	totalPts := 0
	for _, sr := range res.Series {
		totalPts += len(sr.Points)
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "TIMESERIES_FORMULA",
		ObjectType:    firstType,
		ObjectPK:      firstPK,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: totalPts,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"inputSeriesCount": len(req.Series),
			"stepCount":        len(req.Steps),
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
