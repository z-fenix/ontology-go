package objstore

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// GeoShapeCmp filters a geopoint or geoshape property against a GeoJSON geometry
// (withinPolygon, intersects, geoContains).
type GeoShapeCmp struct {
	Field string         `json:"field"`
	Shape map[string]any `json:"shape"`
}

// GeoShape is a validated GeoJSON geometry (Point, LineString, Polygon, or MultiPolygon) in WGS84 (SRID 4326).
type GeoShape struct {
	Type        string `json:"type"`
	Coordinates any    `json:"coordinates"`

	// Parsed coordinate forms populated by ParseGeoShapeValue for exact CoW in-memory spatial evaluation.
	point        [2]float64
	line         [][2]float64
	polygon      [][][2]float64
	multiPolygon [][][][2]float64
}

// ToMap returns a canonical GeoJSON map suitable for JSON serialization.
func (g *GeoShape) ToMap() map[string]any {
	if g == nil {
		return nil
	}
	return map[string]any{
		"type":        g.Type,
		"coordinates": g.Coordinates,
	}
}

// MarshalGeoJSON returns a compact canonical GeoJSON string.
func (g *GeoShape) MarshalGeoJSON() (string, error) {
	b, err := json.Marshal(g.ToMap())
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Bounds returns the WGS84 axis-aligned bounding box (minLon, minLat, maxLon, maxLat) of g.
func (g *GeoShape) Bounds() (minLon, minLat, maxLon, maxLat float64, ok bool) {
	if g == nil {
		return 0, 0, 0, 0, false
	}
	verts := g.allVertices()
	if len(verts) == 0 {
		return 0, 0, 0, 0, false
	}
	minLon, maxLon = verts[0][0], verts[0][0]
	minLat, maxLat = verts[0][1], verts[0][1]
	for _, v := range verts[1:] {
		if v[0] < minLon {
			minLon = v[0]
		}
		if v[0] > maxLon {
			maxLon = v[0]
		}
		if v[1] < minLat {
			minLat = v[1]
		}
		if v[1] > maxLat {
			maxLat = v[1]
		}
	}
	return minLon, minLat, maxLon, maxLat, true
}

// ParseGeoShapeValue validates a GeoJSON Point, LineString, Polygon, or MultiPolygon in WGS84.
// Rejects out-of-range coordinates, unclosed rings, degenerate rings, and self-intersecting rings.
func ParseGeoShapeValue(v any) (*GeoShape, error) {
	if v == nil {
		return nil, fmt.Errorf("geoshape cannot be null")
	}
	switch x := v.(type) {
	case *GeoShape:
		if x == nil {
			return nil, fmt.Errorf("geoshape cannot be nil")
		}
		return ParseGeoShapeValue(x.ToMap())
	case GeoShape:
		return ParseGeoShapeValue(x.ToMap())
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return nil, fmt.Errorf("geoshape string cannot be empty")
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			return nil, fmt.Errorf("invalid GeoJSON: %w", err)
		}
		return ParseGeoShapeValue(m)
	case []byte:
		return ParseGeoShapeValue(string(x))
	case map[string]any:
		typ, _ := x["type"].(string)
		coords, hasCoords := x["coordinates"]
		if !hasCoords || coords == nil {
			return nil, fmt.Errorf("geoshape requires coordinates")
		}
		switch typ {
		case "Point":
			pt, err := parseGeoCoord(coords)
			if err != nil {
				return nil, fmt.Errorf("geoshape Point: %w", err)
			}
			return &GeoShape{
				Type:        "Point",
				Coordinates: []float64{pt[0], pt[1]},
				point:       pt,
			}, nil
		case "LineString":
			line, err := parseGeoCoordList(coords, 2)
			if err != nil {
				return nil, fmt.Errorf("geoshape LineString: %w", err)
			}
			return &GeoShape{
				Type:        "LineString",
				Coordinates: coordListToAny(line),
				line:        line,
			}, nil
		case "Polygon":
			rings, err := parseGeoPolygon(coords)
			if err != nil {
				return nil, fmt.Errorf("geoshape Polygon: %w", err)
			}
			return &GeoShape{
				Type:        "Polygon",
				Coordinates: polygonToAny(rings),
				polygon:     rings,
			}, nil
		case "MultiPolygon":
			polys, err := parseGeoMultiPolygon(coords)
			if err != nil {
				return nil, fmt.Errorf("geoshape MultiPolygon: %w", err)
			}
			return &GeoShape{
				Type:         "MultiPolygon",
				Coordinates:  multiPolygonToAny(polys),
				multiPolygon: polys,
			}, nil
		default:
			return nil, fmt.Errorf("unsupported geoshape type %q (expected Point, LineString, Polygon, or MultiPolygon)", typ)
		}
	default:
		return nil, fmt.Errorf("geoshape expects GeoJSON object or string, got %T", v)
	}
}

func parseGeoCoord(v any) ([2]float64, error) {
	arr, err := toAnySlice(v)
	if err != nil || len(arr) < 2 {
		return [2]float64{}, fmt.Errorf("coordinate must be [lon, lat]")
	}
	lon, ok1 := toFloat64(arr[0])
	lat, ok2 := toFloat64(arr[1])
	if !ok1 || !ok2 || math.IsNaN(lon) || math.IsInf(lon, 0) || math.IsNaN(lat) || math.IsInf(lat, 0) {
		return [2]float64{}, fmt.Errorf("coordinate values must be finite numbers")
	}
	if lon < -180 || lon > 180 || lat < -90 || lat > 90 {
		return [2]float64{}, fmt.Errorf("coordinate [%v, %v] out of WGS84 range (lon -180..180, lat -90..90)", lon, lat)
	}
	return [2]float64{lon, lat}, nil
}

func parseGeoCoordList(v any, minLen int) ([][2]float64, error) {
	arr, err := toAnySlice(v)
	if err != nil || len(arr) < minLen {
		return nil, fmt.Errorf("expected at least %d coordinates", minLen)
	}
	out := make([][2]float64, len(arr))
	for i, item := range arr {
		pt, err := parseGeoCoord(item)
		if err != nil {
			return nil, fmt.Errorf("position %d: %w", i, err)
		}
		out[i] = pt
	}
	return out, nil
}

func parseGeoPolygon(v any) ([][][2]float64, error) {
	rawRings, err := toAnySlice(v)
	if err != nil || len(rawRings) == 0 {
		return nil, fmt.Errorf("polygon requires at least one linear ring")
	}
	rings := make([][][2]float64, len(rawRings))
	for i, rr := range rawRings {
		ring, err := parseGeoCoordList(rr, 4)
		if err != nil {
			return nil, fmt.Errorf("ring %d: %w", i, err)
		}
		first, last := ring[0], ring[len(ring)-1]
		if first[0] != last[0] || first[1] != last[1] {
			return nil, fmt.Errorf("ring %d is not closed (first %v != last %v)", i, first, last)
		}
		if ringSelfIntersects(ring) {
			return nil, fmt.Errorf("ring %d self-intersects (fails ST_IsValid)", i)
		}
		if math.Abs(signedRingArea(ring)) < 1e-15 {
			return nil, fmt.Errorf("ring %d has zero area", i)
		}
		rings[i] = ring
	}
	return rings, nil
}

func parseGeoMultiPolygon(v any) ([][][][2]float64, error) {
	rawPolys, err := toAnySlice(v)
	if err != nil || len(rawPolys) == 0 {
		return nil, fmt.Errorf("multiPolygon requires at least one polygon")
	}
	out := make([][][][2]float64, len(rawPolys))
	for i, rp := range rawPolys {
		p, err := parseGeoPolygon(rp)
		if err != nil {
			return nil, fmt.Errorf("polygon %d: %w", i, err)
		}
		out[i] = p
	}
	return out, nil
}

func toAnySlice(v any) ([]any, error) {
	switch x := v.(type) {
	case []any:
		return x, nil
	case []float64:
		out := make([]any, len(x))
		for i, f := range x {
			out[i] = f
		}
		return out, nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		var out []any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
}

func coordListToAny(pts [][2]float64) [][]float64 {
	out := make([][]float64, len(pts))
	for i, p := range pts {
		out[i] = []float64{p[0], p[1]}
	}
	return out
}

func polygonToAny(rings [][][2]float64) [][][]float64 {
	out := make([][][]float64, len(rings))
	for i, r := range rings {
		out[i] = coordListToAny(r)
	}
	return out
}

func multiPolygonToAny(polys [][][][2]float64) [][][][]float64 {
	out := make([][][][]float64, len(polys))
	for i, p := range polys {
		out[i] = polygonToAny(p)
	}
	return out
}

func signedRingArea(ring [][2]float64) float64 {
	var sum float64
	for i := 0; i < len(ring)-1; i++ {
		sum += ring[i][0]*ring[i+1][1] - ring[i+1][0]*ring[i][1]
	}
	return 0.5 * sum
}

func ringSelfIntersects(ring [][2]float64) bool {
	n := len(ring) - 1
	for i := 0; i < n; i++ {
		a1, a2 := ring[i], ring[i+1]
		for j := i + 1; j < n; j++ {
			// Skip adjacent edges (including closing wrap-around edge).
			if j == i+1 || (i == 0 && j == n-1) {
				continue
			}
			if segmentsIntersect(a1, a2, ring[j], ring[j+1]) {
				return true
			}
		}
	}
	return false
}

func orient2D(a, b, c [2]float64) float64 {
	return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0])
}

func onSegment(a, b, p [2]float64) bool {
	const eps = 1e-12
	return p[0] >= math.Min(a[0], b[0])-eps && p[0] <= math.Max(a[0], b[0])+eps &&
		p[1] >= math.Min(a[1], b[1])-eps && p[1] <= math.Max(a[1], b[1])+eps
}

func segmentsIntersect(a1, a2, b1, b2 [2]float64) bool {
	const eps = 1e-12
	o1 := orient2D(a1, a2, b1)
	o2 := orient2D(a1, a2, b2)
	o3 := orient2D(b1, b2, a1)
	o4 := orient2D(b1, b2, a2)
	if ((o1 > eps && o2 < -eps) || (o1 < -eps && o2 > eps)) &&
		((o3 > eps && o4 < -eps) || (o3 < -eps && o4 > eps)) {
		return true
	}
	if math.Abs(o1) <= eps && onSegment(a1, a2, b1) {
		return true
	}
	if math.Abs(o2) <= eps && onSegment(a1, a2, b2) {
		return true
	}
	if math.Abs(o3) <= eps && onSegment(b1, b2, a1) {
		return true
	}
	if math.Abs(o4) <= eps && onSegment(b1, b2, a2) {
		return true
	}
	return false
}

// PointInRing tests whether point [lon, lat] lies inside or on the boundary of a closed linear ring.
func PointInRing(pt [2]float64, ring [][2]float64) bool {
	const eps = 1e-12
	inside := false
	for i := 0; i < len(ring)-1; i++ {
		a, b := ring[i], ring[i+1]
		if math.Abs(orient2D(a, b, pt)) <= eps && onSegment(a, b, pt) {
			return true
		}
		if (a[1] > pt[1]) != (b[1] > pt[1]) {
			xIntersect := a[0] + (pt[1]-a[1])*(b[0]-a[0])/(b[1]-a[1])
			if pt[0] < xIntersect {
				inside = !inside
			}
		}
	}
	return inside
}

// PointInPolygon tests whether pt lies inside the exterior ring and outside all interior hole rings.
func PointInPolygon(pt [2]float64, rings [][][2]float64) bool {
	if len(rings) == 0 || !PointInRing(pt, rings[0]) {
		return false
	}
	for _, hole := range rings[1:] {
		if PointInRing(pt, hole) {
			return false
		}
	}
	return true
}

func (g *GeoShape) allVertices() [][2]float64 {
	switch g.Type {
	case "Point":
		return [][2]float64{g.point}
	case "LineString":
		return g.line
	case "Polygon":
		var out [][2]float64
		for _, r := range g.polygon {
			out = append(out, r...)
		}
		return out
	case "MultiPolygon":
		var out [][2]float64
		for _, p := range g.multiPolygon {
			for _, r := range p {
				out = append(out, r...)
			}
		}
		return out
	}
	return nil
}

func (g *GeoShape) allSegments() [][2][2]float64 {
	var out [][2][2]float64
	addSeq := func(seq [][2]float64) {
		for i := 0; i < len(seq)-1; i++ {
			out = append(out, [2][2]float64{seq[i], seq[i+1]})
		}
	}
	switch g.Type {
	case "LineString":
		addSeq(g.line)
	case "Polygon":
		for _, r := range g.polygon {
			addSeq(r)
		}
	case "MultiPolygon":
		for _, p := range g.multiPolygon {
			for _, r := range p {
				addSeq(r)
			}
		}
	}
	return out
}

func (g *GeoShape) containsPoint(pt [2]float64) bool {
	switch g.Type {
	case "Point":
		return math.Abs(g.point[0]-pt[0]) <= 1e-12 && math.Abs(g.point[1]-pt[1]) <= 1e-12
	case "LineString":
		for i := 0; i < len(g.line)-1; i++ {
			if math.Abs(orient2D(g.line[i], g.line[i+1], pt)) <= 1e-12 && onSegment(g.line[i], g.line[i+1], pt) {
				return true
			}
		}
		return false
	case "Polygon":
		return PointInPolygon(pt, g.polygon)
	case "MultiPolygon":
		for _, poly := range g.multiPolygon {
			if PointInPolygon(pt, poly) {
				return true
			}
		}
		return false
	}
	return false
}

// GeoShapeContains reports whether outer contains every vertex of inner without crossing outside.
func GeoShapeContains(outer, inner *GeoShape) bool {
	if outer == nil || inner == nil {
		return false
	}
	verts := inner.allVertices()
	if len(verts) == 0 {
		return false
	}
	for _, v := range verts {
		if !outer.containsPoint(v) {
			return false
		}
	}
	// Midpoints of inner segments must also stay inside outer (guards concave polygons).
	for _, seg := range inner.allSegments() {
		mid := [2]float64{(seg[0][0] + seg[1][0]) / 2, (seg[0][1] + seg[1][1]) / 2}
		if !outer.containsPoint(mid) {
			return false
		}
	}
	return true
}

// GeoShapeIntersects reports whether two GeoShapes share any point, edge intersection, or interior overlap.
func GeoShapeIntersects(a, b *GeoShape) bool {
	if a == nil || b == nil {
		return false
	}
	for _, v := range a.allVertices() {
		if b.containsPoint(v) {
			return true
		}
	}
	for _, v := range b.allVertices() {
		if a.containsPoint(v) {
			return true
		}
	}
	segsA, segsB := a.allSegments(), b.allSegments()
	for _, sa := range segsA {
		for _, sb := range segsB {
			if segmentsIntersect(sa[0], sa[1], sb[0], sb[1]) {
				return true
			}
		}
	}
	return false
}

// GeoShapeMinDistanceMeters returns 0 if center lies inside g, else the minimum spherical Haversine distance
// to any boundary segment or vertex of g.
func GeoShapeMinDistanceMeters(g *GeoShape, center GeoPoint) float64 {
	if g == nil {
		return math.Inf(1)
	}
	if g.containsPoint([2]float64{center.Lon, center.Lat}) {
		return 0
	}
	best := math.Inf(1)
	for _, seg := range g.allSegments() {
		if d := PointToSegmentDistanceMeters(center, seg[0], seg[1]); d < best {
			best = d
		}
	}
	for _, v := range g.allVertices() {
		if d := HaversineMeters(GeoPoint{Lat: v[1], Lon: v[0]}, center); d < best {
			best = d
		}
	}
	return best
}

func shapeFromValue(base spec.BaseType, val any) (*GeoShape, error) {
	if base == spec.TGeoPoint {
		gp, err := ParseGeoPointValue(val)
		if err != nil {
			return nil, err
		}
		return &GeoShape{
			Type:        "Point",
			Coordinates: []float64{gp.Lon, gp.Lat},
			point:       [2]float64{gp.Lon, gp.Lat},
		}, nil
	}
	return ParseGeoShapeValue(val)
}

// geoShapePredicateSQL compiles withinPolygon (ST_Within), intersects (ST_Intersects), or
// geoContains (ST_Contains) against native PostGIS GEOMETRY(Geometry, 4326) / GEOGRAPHY(Point, 4326).
func (b *builder) geoShapePredicateSQL(m *tableMeta, alias, op string, gc *GeoShapeCmp) (string, error) {
	shape, err := ParseGeoShapeValue(gc.Shape)
	if err != nil {
		return "", fmt.Errorf("%w: %s shape: %v", ErrInvalidQuery, op, err)
	}
	if op == "withinPolygon" && shape.Type != "Polygon" && shape.Type != "MultiPolygon" {
		return "", fmt.Errorf("%w: withinPolygon requires a Polygon or MultiPolygon GeoJSON shape, got %s", ErrInvalidQuery, shape.Type)
	}
	col, prop, err := b.propExpr(m, alias, gc.Field)
	if err != nil {
		return "", err
	}
	if prop.Type.Base != spec.TGeoPoint && prop.Type.Base != spec.TGeoShape {
		return "", fmt.Errorf("%w: %s requires a geopoint or geoshape property, got %s (%s)", ErrInvalidQuery, op, gc.Field, prop.Type)
	}
	if op == "geoContains" && prop.Type.Base != spec.TGeoShape {
		return "", fmt.Errorf("%w: geoContains requires a geoshape property, got %s (%s)", ErrInvalidQuery, gc.Field, prop.Type)
	}
	rawJSON, err := shape.MarshalGeoJSON()
	if err != nil {
		return "", fmt.Errorf("%w: %s marshal: %v", ErrInvalidQuery, op, err)
	}
	arg := b.raw(rawJSON, "::text")
	targetGeom := fmt.Sprintf("ST_SetSRID(ST_GeomFromGeoJSON(%s), 4326)", arg)
	colGeom := col
	if prop.Type.Base == spec.TGeoPoint {
		colGeom = "(" + col + ")::geometry"
	}
	fn := "ST_Intersects"
	switch op {
	case "withinPolygon":
		fn = "ST_Within"
	case "geoContains":
		fn = "ST_Contains"
	}
	return fmt.Sprintf("(%s IS NOT NULL AND ST_IsValid(%s) AND %s(%s, %s))",
		col, targetGeom, fn, colGeom, targetGeom), nil
}
