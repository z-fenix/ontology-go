package objstore

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// RangeBucket defines a half-open numeric interval [From, To) for range bucketing.
type RangeBucket struct {
	Label string   `json:"label,omitempty"`
	From  *float64 `json:"from,omitempty"` // inclusive lower bound (nil = -inf)
	To    *float64 `json:"to,omitempty"`   // exclusive upper bound (nil = +inf)
}

// GroupBucket declares one structured grouping dimension (exact value, dateHistogram, numeric range, geohash, or arrayUnnest).
type GroupBucket struct {
	Field     string        `json:"field"`
	Kind      string        `json:"kind,omitempty"`      // exact (default) | dateHistogram | range | geohash | arrayUnnest
	Name      string        `json:"name,omitempty"`      // key in AggRow.Group (defaults to Field)
	Interval  string        `json:"interval,omitempty"`  // hour | day | week | month | quarter | year (for dateHistogram)
	TimeZone  string        `json:"timeZone,omitempty"`  // IANA timezone, default "UTC" (for dateHistogram)
	Ranges    []RangeBucket `json:"ranges,omitempty"`    // numeric intervals (for range)
	Precision int           `json:"precision,omitempty"` // 1..8 (for geohash)
}

// GroupCol identifies one SELECT group expression and how scanAggRows decodes it.
type groupCol struct {
	key        string
	prop       *spec.Property // nil for computed bucket strings (dateHistogram / range / geohash)
	isGeohash  bool
	ptGeomSQL  string
	nonNullSQL string
}

func geohashGroupIndex(groups []groupCol) int {
	for i, g := range groups {
		if g.isGeohash {
			return i
		}
	}
	return -1
}

func geohashNonNullConds(groups []groupCol) []string {
	var conds []string
	for _, g := range groups {
		if g.isGeohash && g.nonNullSQL != "" {
			conds = append(conds, g.nonNullSQL)
		}
	}
	return conds
}

func hasGeohashBucket(buckets []GroupBucket) bool {
	for _, gb := range buckets {
		if strings.EqualFold(strings.TrimSpace(gb.Kind), "geohash") {
			return true
		}
	}
	return false
}

// GroupBucketKey returns the output map key in AggRow.Group for gb.
func GroupBucketKey(gb GroupBucket) string {
	if strings.TrimSpace(gb.Name) != "" {
		return strings.TrimSpace(gb.Name)
	}
	return strings.TrimSpace(gb.Field)
}

// RangeBucketLabel returns the display/group label for rb.
func RangeBucketLabel(rb RangeBucket) string {
	if strings.TrimSpace(rb.Label) != "" {
		return strings.TrimSpace(rb.Label)
	}
	lo := "-∞"
	hi := "+∞"
	if rb.From != nil {
		lo = strconv.FormatFloat(*rb.From, 'f', -1, 64)
	}
	if rb.To != nil {
		hi = strconv.FormatFloat(*rb.To, 'f', -1, 64)
	}
	if rb.From != nil {
		return fmt.Sprintf("[%s, %s)", lo, hi)
	}
	return fmt.Sprintf("(%s, %s)", lo, hi)
}

var validDateIntervals = map[string]bool{
	"hour":    true,
	"day":     true,
	"week":    true,
	"month":   true,
	"quarter": true,
	"year":    true,
}

// ValidateDateInterval normalizes and validates a dateHistogram interval.
func ValidateDateInterval(raw string) (string, error) {
	iv := strings.ToLower(strings.TrimSpace(raw))
	if iv == "" {
		iv = "day"
	}
	if !validDateIntervals[iv] {
		return "", fmt.Errorf("%w: unsupported dateHistogram interval %q (expected hour, day, week, month, quarter, year)", ErrInvalidQuery, raw)
	}
	return iv, nil
}

// ValidateTimeZone verifies an IANA timezone name (defaulting empty to "UTC").
func ValidateTimeZone(raw string) (string, *time.Location, error) {
	tz := strings.TrimSpace(raw)
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "", nil, fmt.Errorf("%w: invalid timeZone %q: %v", ErrInvalidQuery, tz, err)
	}
	return tz, loc, nil
}

// ResolvePercentile checks if mt is a percentile metric (percentile, p50, p90, p95, p99) and returns p in (0, 1).
func ResolvePercentile(mt Metric) (float64, bool, error) {
	op := strings.ToLower(strings.TrimSpace(mt.Op))
	switch op {
	case "p50":
		return 0.50, true, nil
	case "p90":
		return 0.90, true, nil
	case "p95":
		return 0.95, true, nil
	case "p99":
		return 0.99, true, nil
	case "percentile":
		if mt.Percentile == nil {
			return 0, true, fmt.Errorf("%w: percentile metric requires percentile parameter in (0, 1)", ErrInvalidQuery)
		}
		p := *mt.Percentile
		if math.IsNaN(p) || math.IsInf(p, 0) || p <= 0 || p >= 1 {
			return 0, true, fmt.Errorf("%w: percentile must be strictly between 0 and 1, got %v", ErrInvalidQuery, p)
		}
		return p, true, nil
	default:
		return 0, false, nil
	}
}

// EvalPercentile computes continuous linear-interpolated percentile matching PostgreSQL percentile_cont(p).
func EvalPercentile(vals []float64, p float64) any {
	if len(vals) == 0 {
		return nil
	}
	cp := append([]float64(nil), vals...)
	sort.Float64s(cp)
	if len(cp) == 1 {
		return cp[0]
	}
	pos := p * float64(len(cp)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return cp[lo]
	}
	return cp[lo] + (pos-float64(lo))*(cp[hi]-cp[lo])
}

// EvalDateHistogramBucket truncates a timestamp or date value into an ISO bucket key matching PostgreSQL date_trunc.
func EvalDateHistogramBucket(raw any, prop *spec.Property, interval, tzName string) (any, error) {
	if raw == nil {
		return nil, nil
	}
	iv, err := ValidateDateInterval(interval)
	if err != nil {
		return nil, err
	}
	_, loc, err := ValidateTimeZone(tzName)
	if err != nil {
		return nil, err
	}
	var ts time.Time
	switch v := raw.(type) {
	case time.Time:
		ts = v
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return nil, nil
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			ts = t
		} else if t, err := time.Parse(time.RFC3339, s); err == nil {
			ts = t
		} else if t, err := time.Parse("2006-01-02", s); err == nil {
			ts = t
			if prop != nil && prop.Type.Base == spec.TDate {
				loc = time.UTC
			}
		} else {
			return nil, nil
		}
	default:
		return nil, nil
	}
	if prop == nil || prop.Type.Base != spec.TDate {
		ts = ts.In(loc)
	}
	y, m, d := ts.Date()
	var trunc time.Time
	switch iv {
	case "hour":
		trunc = time.Date(y, m, d, ts.Hour(), 0, 0, 0, loc)
	case "day":
		trunc = time.Date(y, m, d, 0, 0, 0, 0, loc)
	case "week":
		// PostgreSQL date_trunc('week', ...) starts on Monday.
		wd := int(ts.Weekday())
		if wd == 0 {
			wd = 7
		}
		trunc = time.Date(y, m, d-(wd-1), 0, 0, 0, 0, loc)
	case "month":
		trunc = time.Date(y, m, 1, 0, 0, 0, 0, loc)
	case "quarter":
		qm := time.Month(((int(m)-1)/3)*3 + 1)
		trunc = time.Date(y, qm, 1, 0, 0, 0, 0, loc)
	case "year":
		trunc = time.Date(y, 1, 1, 0, 0, 0, 0, loc)
	}
	return trunc.Format("2006-01-02T15:04:05"), nil
}

// EvalRangeBucket maps a numeric value to its matching [From, To) RangeBucket label (or nil if none match).
func EvalRangeBucket(raw any, ranges []RangeBucket) any {
	if raw == nil {
		return nil
	}
	var f float64
	switch v := raw.(type) {
	case float64:
		f = v
	case float32:
		f = float64(v)
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case int32:
		f = float64(v)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return nil
		}
		f = parsed
	default:
		return nil
	}
	for _, rb := range ranges {
		if rb.From != nil && f < *rb.From {
			continue
		}
		if rb.To != nil && f >= *rb.To {
			continue
		}
		return RangeBucketLabel(rb)
	}
	return nil
}

// GroupFields collects every field referenced by groupBy and groupByBuckets (for QueryFields permission checking).
func GroupFields(groupBy []string, buckets []GroupBucket) []string {
	out := make([]string, 0, len(groupBy)+len(buckets))
	out = append(out, groupBy...)
	for _, gb := range buckets {
		if strings.TrimSpace(gb.Field) != "" {
			out = append(out, strings.TrimSpace(gb.Field))
		}
	}
	return out
}

func compileGroupBucketSQL(b *builder, resolveProp func(field string) (string, *spec.Property, error), gb GroupBucket) (string, groupCol, error) {
	field := strings.TrimSpace(gb.Field)
	if field == "" {
		return "", groupCol{}, fmt.Errorf("%w: groupByBuckets entry requires a field", ErrInvalidQuery)
	}
	colSQL, prop, err := resolveProp(field)
	if err != nil {
		return "", groupCol{}, err
	}
	key := GroupBucketKey(gb)
	kind := strings.ToLower(strings.TrimSpace(gb.Kind))
	if kind == "" || kind == "exact" {
		return exprCastForRead(colSQL, prop), groupCol{key: key, prop: prop}, nil
	}
	switch kind {
	case "datehistogram", "date_histogram":
		base := prop.Type.Base
		if base != spec.TTimestamp && base != spec.TDate {
			return "", groupCol{}, fmt.Errorf("%w: dateHistogram requires a date or timestamp field, %s is %s", ErrInvalidQuery, field, prop.Type)
		}
		iv, err := ValidateDateInterval(gb.Interval)
		if err != nil {
			return "", groupCol{}, err
		}
		tz, _, err := ValidateTimeZone(gb.TimeZone)
		if err != nil {
			return "", groupCol{}, err
		}
		var truncExpr string
		if base == spec.TDate {
			truncExpr = fmt.Sprintf("to_char(date_trunc(%s, (%s)::timestamp), 'YYYY-MM-DD\"T\"HH24:MI:SS')", b.raw(iv, "::text"), colSQL)
		} else {
			truncExpr = fmt.Sprintf("to_char(date_trunc(%s, (%s) AT TIME ZONE %s), 'YYYY-MM-DD\"T\"HH24:MI:SS')", b.raw(iv, "::text"), colSQL, b.raw(tz, "::text"))
		}
		return truncExpr, groupCol{key: key}, nil

	case "range", "rangebuckets", "range_buckets":
		if !numeric(prop.Type.Base) {
			return "", groupCol{}, fmt.Errorf("%w: range bucket requires a numeric field, %s is %s", ErrInvalidQuery, field, prop.Type)
		}
		if len(gb.Ranges) == 0 {
			return "", groupCol{}, fmt.Errorf("%w: range bucket on %s requires at least one range", ErrInvalidQuery, field)
		}
		numExpr := "(" + colSQL + ")::double precision"
		var cases []string
		for _, rb := range gb.Ranges {
			if rb.From == nil && rb.To == nil {
				return "", groupCol{}, fmt.Errorf("%w: range bucket on %s must specify from and/or to", ErrInvalidQuery, field)
			}
			if rb.From != nil && rb.To != nil && *rb.From >= *rb.To {
				return "", groupCol{}, fmt.Errorf("%w: range bucket [%v, %v) has from >= to", ErrInvalidQuery, *rb.From, *rb.To)
			}
			var conds []string
			if rb.From != nil {
				conds = append(conds, fmt.Sprintf("%s >= %s", numExpr, b.raw(*rb.From, "::double precision")))
			}
			if rb.To != nil {
				conds = append(conds, fmt.Sprintf("%s < %s", numExpr, b.raw(*rb.To, "::double precision")))
			}
			cases = append(cases, fmt.Sprintf("WHEN %s THEN %s", strings.Join(conds, " AND "), b.raw(RangeBucketLabel(rb), "::text")))
		}
		expr := fmt.Sprintf("CASE WHEN %s IS NULL THEN NULL %s ELSE NULL END", colSQL, strings.Join(cases, " "))
		return expr, groupCol{key: key}, nil

	case "geohash":
		base := prop.Type.Base
		if base != spec.TGeoPoint && base != spec.TGeoShape {
			return "", groupCol{}, fmt.Errorf("%w: geohash bucket requires a geopoint or geoshape field, %s is %s", ErrInvalidQuery, field, prop.Type)
		}
		if err := ValidateGeohashPrecision(gb.Precision); err != nil {
			return "", groupCol{}, err
		}
		ptGeom := "(" + colSQL + ")::geometry"
		if base == spec.TGeoShape {
			ptGeom = "ST_Centroid(" + colSQL + ")"
		}
		expr := fmt.Sprintf("ST_GeoHash(%s, %s)", ptGeom, b.raw(gb.Precision, "::integer"))
		return expr, groupCol{
			key:        key,
			isGeohash:  true,
			ptGeomSQL:  ptGeom,
			nonNullSQL: fmt.Sprintf("(%s IS NOT NULL)", colSQL),
		}, nil

	case "arrayunnest", "array_unnest":
		if prop.Type.Base != spec.TArray || prop.Type.Elem == nil || !prop.Type.Elem.Base.IsScalar() {
			return "", groupCol{}, fmt.Errorf("%w: arrayUnnest bucket requires an array<scalar> field, %s is %s", ErrInvalidQuery, field, prop.Type)
		}
		elemPGType, err := PGType(*prop.Type.Elem)
		if err != nil {
			return "", groupCol{}, fmt.Errorf("%w: unsupported arrayUnnest element type %s", ErrInvalidQuery, prop.Type.Elem)
		}
		unjAlias := b.alias()
		b.lateralJoinClauses = append(b.lateralJoinClauses, fmt.Sprintf(
			"CROSS JOIN LATERAL jsonb_array_elements_text(CASE WHEN %[1]s IS NOT NULL AND jsonb_typeof(%[1]s) = 'array' THEN %[1]s ELSE '[]'::jsonb END) AS %[2]s(val)",
			colSQL, ident(unjAlias),
		))
		elemProp := &spec.Property{APIName: key, Type: *prop.Type.Elem}
		castExpr := fmt.Sprintf("(%s)::%s", ident(unjAlias, "val"), elemPGType)
		return exprCastForRead(castExpr, elemProp), groupCol{key: key, prop: elemProp}, nil

	default:
		return "", groupCol{}, fmt.Errorf("%w: unsupported groupByBuckets kind %q (expected exact, dateHistogram, range, geohash, arrayUnnest)", ErrInvalidQuery, gb.Kind)
	}
}
