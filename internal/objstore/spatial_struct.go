package objstore

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acme/ontology/internal/spec"
)

// EarthRadiusMeters is the WGS84 mean spherical radius in meters.
const EarthRadiusMeters = 6371008.8

// GeoPoint is a WGS84 geographic coordinate.
type GeoPoint struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// Validate checks that p has finite coordinates within WGS84 bounds.
func (p GeoPoint) Validate() error {
	if math.IsNaN(p.Lat) || math.IsInf(p.Lat, 0) || p.Lat < -90 || p.Lat > 90 {
		return fmt.Errorf("latitude %v out of range [-90, 90]", p.Lat)
	}
	if math.IsNaN(p.Lon) || math.IsInf(p.Lon, 0) || p.Lon < -180 || p.Lon > 180 {
		return fmt.Errorf("longitude %v out of range [-180, 180]", p.Lon)
	}
	return nil
}

// WithinDistanceCmp matches geopoint properties within DistanceMeters of Center.
type WithinDistanceCmp struct {
	Field          string   `json:"field"`
	Center         GeoPoint `json:"center"`
	DistanceMeters float64  `json:"distanceMeters"`
}

// WithinBoundingBoxCmp matches geopoint properties inside the axis-aligned WGS84 box [TopLeft, BottomRight].
type WithinBoundingBoxCmp struct {
	Field       string   `json:"field"`
	TopLeft     GeoPoint `json:"topLeft"`
	BottomRight GeoPoint `json:"bottomRight"`
}

// ParseGeoPoint Value decodes and validates a geopoint from map[string]any, GeoPoint, or JSON bytes/string.
func ParseGeoPointValue(v any) (GeoPoint, error) {
	switch x := v.(type) {
	case GeoPoint:
		return x, x.Validate()
	case *GeoPoint:
		if x == nil {
			return GeoPoint{}, fmt.Errorf("nil geopoint")
		}
		return *x, x.Validate()
	case map[string]any:
		latRaw, hasLat := x["lat"]
		lonRaw, hasLon := x["lon"]
		if !hasLat || !hasLon {
			return GeoPoint{}, fmt.Errorf("geopoint requires numeric 'lat' and 'lon' fields")
		}
		for k := range x {
			if k != "lat" && k != "lon" {
				return GeoPoint{}, fmt.Errorf("geopoint has unexpected field %q", k)
			}
		}
		lat, ok1 := toFloat64(latRaw)
		lon, ok2 := toFloat64(lonRaw)
		if !ok1 || !ok2 {
			return GeoPoint{}, fmt.Errorf("geopoint 'lat' and 'lon' must be numbers")
		}
		gp := GeoPoint{Lat: lat, Lon: lon}
		return gp, gp.Validate()
	case string:
		var m map[string]any
		if err := json.Unmarshal([]byte(x), &m); err != nil {
			return GeoPoint{}, err
		}
		return ParseGeoPointValue(m)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return GeoPoint{}, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return GeoPoint{}, fmt.Errorf("geopoint expects an object {lat, lon}")
	}
	return ParseGeoPointValue(m)
}

// ValidateStructValue validates a struct value against declared StructFields (if any).
// When fields is empty, any JSON object map is accepted (untyped struct).
func ValidateStructValue(ont *spec.CompiledOntology, fields map[string]*spec.StructField, v any) (map[string]any, error) {
	var m map[string]any
	switch x := v.(type) {
	case map[string]any:
		m = x
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("expected struct object: %w", err)
		}
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil || m == nil {
			return nil, fmt.Errorf("expected struct JSON object, got %T", v)
		}
	}
	if len(fields) == 0 {
		return m, nil
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		sf := fields[k]
		if sf == nil {
			return nil, fmt.Errorf("unknown struct field %q", k)
		}
		if val == nil {
			out[k] = nil
			continue
		}
		norm, err := validateTypedValue(ont, sf.Type, sf.Constraints, sf.ValueType, sf.Fields, val)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", k, err)
		}
		out[k] = norm
	}
	for fname, sf := range fields {
		if sf.Required {
			if val, exists := out[fname]; !exists || val == nil {
				return nil, fmt.Errorf("required struct field %q is missing", fname)
			}
		}
	}
	return out, nil
}

func validateTypedValue(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, vtName string, subFields map[string]*spec.StructField, v any) (any, error) {
	var norm any
	switch t.Base {
	case spec.TString, spec.TAttachment:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expected string, got %T", v)
		}
		norm = s
	case spec.TInteger:
		n, ok := toInt64(v)
		if !ok || n < math.MinInt32 || n > math.MaxInt32 {
			return nil, fmt.Errorf("expected 32-bit integer, got %v", v)
		}
		norm = n
	case spec.TLong:
		n, ok := toInt64(v)
		if !ok {
			return nil, fmt.Errorf("expected integer, got %v", v)
		}
		norm = n
	case spec.TDouble:
		f, ok := toFloat64(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("expected finite number, got %v", v)
		}
		norm = f
	case spec.TDecimal:
		tmp := &spec.Property{APIName: "decimal", Type: t}
		s, err := encodeValue(tmp, v)
		if err != nil {
			return nil, err
		}
		norm = s
	case spec.TBoolean:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("expected boolean, got %T", v)
		}
		norm = b
	case spec.TDate:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expected date YYYY-MM-DD, got %T", v)
		}
		if _, err := time.Parse(time.DateOnly, s); err != nil {
			return nil, fmt.Errorf("expected date YYYY-MM-DD, got %q", s)
		}
		norm = s
	case spec.TTimestamp:
		switch x := v.(type) {
		case string:
			tm, err := time.Parse(time.RFC3339Nano, x)
			if err != nil {
				return nil, fmt.Errorf("expected RFC 3339 timestamp, got %q", x)
			}
			norm = tm.UTC().Format(time.RFC3339Nano)
		case time.Time:
			norm = x.UTC().Format(time.RFC3339Nano)
		default:
			return nil, fmt.Errorf("expected timestamp, got %T", v)
		}
	case spec.TGeoPoint:
		gp, err := ParseGeoPointValue(v)
		if err != nil {
			return nil, err
		}
		norm = map[string]any{"lat": gp.Lat, "lon": gp.Lon}
	case spec.TStruct:
		m, err := ValidateStructValue(ont, subFields, v)
		if err != nil {
			return nil, err
		}
		norm = m
	case spec.TArray:
		list, ok := v.([]any)
		if !ok {
			raw, err := json.Marshal(v)
			if err != nil || json.Unmarshal(raw, &list) != nil {
				return nil, fmt.Errorf("expected array, got %T", v)
			}
		}
		out := make([]any, len(list))
		for i, item := range list {
			if item == nil {
				return nil, fmt.Errorf("array element %d must not be null", i)
			}
			if t.Elem != nil {
				el, err := validateTypedValue(ont, *t.Elem, spec.Constraints{}, "", nil, item)
				if err != nil {
					return nil, fmt.Errorf("element %d: %w", i, err)
				}
				out[i] = el
			} else {
				out[i] = item
			}
		}
		norm = out
	default:
		return nil, fmt.Errorf("unsupported type %s", t)
	}

	if err := checkScalarConstraints(c, norm); err != nil {
		return nil, err
	}
	if ont != nil && vtName != "" {
		if vt := ont.ValueTypes[vtName]; vt != nil {
			if err := checkScalarConstraints(vt.Constraints, norm); err != nil {
				return nil, fmt.Errorf("valueType %s: %w", vtName, err)
			}
		}
	}
	return norm, nil
}

func checkScalarConstraints(c spec.Constraints, v any) error {
	if v == nil || c.IsZero() {
		return nil
	}
	if s, ok := v.(string); ok {
		if c.Regex != nil {
			if re, err := regexp.Compile(*c.Regex); err == nil && !re.MatchString(s) {
				return fmt.Errorf("value %q does not match %s", s, *c.Regex)
			}
		}
		n := utf8.RuneCountInString(s)
		if c.MinLen != nil && n < *c.MinLen {
			return fmt.Errorf("length %d is below minLength %d", n, *c.MinLen)
		}
		if c.MaxLen != nil && n > *c.MaxLen {
			return fmt.Errorf("length %d exceeds maxLength %d", n, *c.MaxLen)
		}
	}
	if len(c.Enum) > 0 {
		key := fmt.Sprint(v)
		if n, ok := toInt64(v); ok {
			key = strconv.FormatInt(n, 10)
		}
		found := false
		for _, e := range c.Enum {
			if e == key {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("value %q is not one of %v", key, c.Enum)
		}
	}
	if f, ok := toFloat64(v); ok {
		if c.Min != nil && f < *c.Min {
			return fmt.Errorf("value %v is below min %v", f, *c.Min)
		}
		if c.Max != nil && f > *c.Max {
			return fmt.Errorf("value %v exceeds max %v", f, *c.Max)
		}
	}
	return nil
}

// structFieldExpr resolves a dotted struct subfield expression (e.g. "hangarInfo.zone.bay") on m.
func (b *builder) structFieldExpr(m *tableMeta, alias, rootName, tail string) (string, *spec.Property, error) {
	c, ok := m.byProp[rootName]
	if !ok {
		return "", nil, fmt.Errorf("%w: unknown property %s.%s", ErrInvalidQuery, m.ot.APIName, rootName)
	}
	if c.prop.Type.Base != spec.TStruct || len(c.prop.Fields) == 0 {
		return "", nil, fmt.Errorf("%w: property %s.%s is not a typed struct", ErrInvalidQuery, m.ot.APIName, rootName)
	}
	subPath := strings.Split(tail, ".")
	sf, ok := spec.LookupStructField(c.prop.Fields, subPath)
	if !ok {
		return "", nil, fmt.Errorf("%w: unknown struct field %s.%s.%s", ErrInvalidQuery, m.ot.APIName, rootName, tail)
	}
	// Record the parent struct property so clearance & visibleToRelation checks guard subfield access too.
	b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: rootName})

	colSQL := ident(alias, c.name)
	pathArg := b.raw(subPath, "::text[]")
	var expr string
	switch sf.Type.Base {
	case spec.TString, spec.TAttachment:
		expr = fmt.Sprintf("(%s #>> %s)", colSQL, pathArg)
	case spec.TInteger:
		expr = fmt.Sprintf("(%s #>> %s)::integer", colSQL, pathArg)
	case spec.TLong:
		expr = fmt.Sprintf("(%s #>> %s)::bigint", colSQL, pathArg)
	case spec.TDouble:
		expr = fmt.Sprintf("(%s #>> %s)::double precision", colSQL, pathArg)
	case spec.TDecimal:
		expr = fmt.Sprintf("(%s #>> %s)::numeric", colSQL, pathArg)
	case spec.TBoolean:
		expr = fmt.Sprintf("(%s #>> %s)::boolean", colSQL, pathArg)
	case spec.TDate:
		expr = fmt.Sprintf("(%s #>> %s)::date", colSQL, pathArg)
	case spec.TTimestamp:
		expr = fmt.Sprintf("(%s #>> %s)::timestamptz", colSQL, pathArg)
	default:
		// TGeoPoint, TArray, TStruct keep JSONB extraction so spatial/contains operators work directly.
		expr = fmt.Sprintf("(%s #> %s)", colSQL, pathArg)
	}
	synth := &spec.Property{
		APIName:     rootName + "." + tail,
		Type:        sf.Type,
		Required:    sf.Required,
		ValueType:   sf.ValueType,
		Constraints: sf.Constraints,
		Fields:      sf.Fields,
		FieldOrder:  sf.FieldOrder,
	}
	return expr, synth, nil
}

// geoWithinDistanceSQL compiles a withinDistance spatial predicate using PostGIS GEOGRAPHY(Point, 4326)
// when b.postGIS is enabled, or exact WGS84 spherical Haversine SQL on standard PostgreSQL.
func (b *builder) geoWithinDistanceSQL(m *tableMeta, alias string, wd *WithinDistanceCmp) (string, error) {
	if err := wd.Center.Validate(); err != nil {
		return "", fmt.Errorf("%w: withinDistance center: %v", ErrInvalidQuery, err)
	}
	if math.IsNaN(wd.DistanceMeters) || math.IsInf(wd.DistanceMeters, 0) || wd.DistanceMeters < 0 {
		return "", fmt.Errorf("%w: withinDistance distanceMeters must be >= 0", ErrInvalidQuery)
	}
	col, prop, err := b.propExpr(m, alias, wd.Field)
	if err != nil {
		return "", err
	}
	if prop.Type.Base != spec.TGeoPoint {
		return "", fmt.Errorf("%w: withinDistance requires a geopoint property, got %s (%s)", ErrInvalidQuery, wd.Field, prop.Type)
	}
	latExpr := fmt.Sprintf("(%s->>'lat')::double precision", col)
	lonExpr := fmt.Sprintf("(%s->>'lon')::double precision", col)
	cLat := b.raw(wd.Center.Lat, "::double precision")
	cLon := b.raw(wd.Center.Lon, "::double precision")
	dist := b.raw(wd.DistanceMeters, "::double precision")

	if b.postGIS {
		return fmt.Sprintf("(%s IS NOT NULL AND ST_DWithin(ST_SetSRID(ST_MakePoint(%s, %s), 4326)::geography, ST_SetSRID(ST_MakePoint(%s, %s), 4326)::geography, %s))",
			col, lonExpr, latExpr, cLon, cLat, dist), nil
	}
	// Exact WGS84 spherical Haversine distance in meters (zero PostGIS extension required).
	haversine := fmt.Sprintf(
		"(%[1]g * 2.0 * asin(LEAST(1.0, sqrt(power(sin(radians((%[2]s - %[4]s) / 2.0)), 2) + cos(radians(%[4]s)) * cos(radians(%[2]s)) * power(sin(radians((%[3]s - %[5]s) / 2.0)), 2)))))",
		EarthRadiusMeters, latExpr, lonExpr, cLat, cLon,
	)
	return fmt.Sprintf("(%s IS NOT NULL AND %s <= %s)", col, haversine, dist), nil
}

// geoWithinBoundingBoxSQL compiles a withinBoundingBox spatial predicate (handling antimeridian wraparound).
func (b *builder) geoWithinBoundingBoxSQL(m *tableMeta, alias string, wb *WithinBoundingBoxCmp) (string, error) {
	if err := wb.TopLeft.Validate(); err != nil {
		return "", fmt.Errorf("%w: withinBoundingBox topLeft: %v", ErrInvalidQuery, err)
	}
	if err := wb.BottomRight.Validate(); err != nil {
		return "", fmt.Errorf("%w: withinBoundingBox bottomRight: %v", ErrInvalidQuery, err)
	}
	if wb.TopLeft.Lat < wb.BottomRight.Lat {
		return "", fmt.Errorf("%w: withinBoundingBox topLeft.lat (%v) must be >= bottomRight.lat (%v)",
			ErrInvalidQuery, wb.TopLeft.Lat, wb.BottomRight.Lat)
	}
	col, prop, err := b.propExpr(m, alias, wb.Field)
	if err != nil {
		return "", err
	}
	if prop.Type.Base != spec.TGeoPoint {
		return "", fmt.Errorf("%w: withinBoundingBox requires a geopoint property, got %s (%s)", ErrInvalidQuery, wb.Field, prop.Type)
	}
	latExpr := fmt.Sprintf("(%s->>'lat')::double precision", col)
	lonExpr := fmt.Sprintf("(%s->>'lon')::double precision", col)
	minLat := b.raw(wb.BottomRight.Lat, "::double precision")
	maxLat := b.raw(wb.TopLeft.Lat, "::double precision")
	leftLon := b.raw(wb.TopLeft.Lon, "::double precision")
	rightLon := b.raw(wb.BottomRight.Lon, "::double precision")

	lonCond := fmt.Sprintf("%s BETWEEN %s AND %s", lonExpr, leftLon, rightLon)
	if wb.TopLeft.Lon > wb.BottomRight.Lon {
		// Bounding box crosses the 180° antimeridian.
		lonCond = fmt.Sprintf("(%s >= %s OR %s <= %s)", lonExpr, leftLon, lonExpr, rightLon)
	}
	return fmt.Sprintf("(%s IS NOT NULL AND %s BETWEEN %s AND %s AND %s)", col, latExpr, minLat, maxLat, lonCond), nil
}

// HaversineMeters computes the WGS84 spherical distance in meters between two GeoPoints.
func HaversineMeters(a, b GeoPoint) float64 {
	const degToRad = math.Pi / 180.0
	dLat := (b.Lat - a.Lat) * degToRad
	dLon := (b.Lon - a.Lon) * degToRad
	lat1 := a.Lat * degToRad
	lat2 := b.Lat * degToRad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLon/2)*math.Sin(dLon/2)
	if h > 1 {
		h = 1
	}
	return 2 * EarthRadiusMeters * math.Asin(math.Sqrt(h))
}

// InBoundingBox reports whether pt lies within [topLeft, bottomRight] (inclusive, antimeridian-aware).
func InBoundingBox(pt, topLeft, bottomRight GeoPoint) bool {
	if pt.Lat < bottomRight.Lat || pt.Lat > topLeft.Lat {
		return false
	}
	if topLeft.Lon <= bottomRight.Lon {
		return pt.Lon >= topLeft.Lon && pt.Lon <= bottomRight.Lon
	}
	return pt.Lon >= topLeft.Lon || pt.Lon <= bottomRight.Lon
}
