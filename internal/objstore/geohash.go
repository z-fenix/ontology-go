package objstore

import (
	"fmt"
	"math"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// Geohash clustering guardrails matching PostGIS ST_GeoHash(geom, precision).
const (
	MinGeohashPrecision = 1
	MaxGeohashPrecision = 8
	MaxGeohashBuckets   = 10000
)

const geohashAlphabet = "0123456789bcdefghjkmnpqrstuvwxyz"

var geohashDecodeTable = func() [128]int8 {
	var t [128]int8
	for i := range t {
		t[i] = -1
	}
	for i := 0; i < len(geohashAlphabet); i++ {
		t[geohashAlphabet[i]] = int8(i)
	}
	return t
}()

// GeoBoundingBox is an axis-aligned WGS84 envelope for a spatial cluster or geohash cell.
type GeoBoundingBox struct {
	MinLat float64 `json:"minLat"`
	MinLon float64 `json:"minLon"`
	MaxLat float64 `json:"maxLat"`
	MaxLon float64 `json:"maxLon"`
}

// ValidateGeohashPrecision checks that prec is within [1, 8].
func ValidateGeohashPrecision(prec int) error {
	if prec < MinGeohashPrecision || prec > MaxGeohashPrecision {
		return fmt.Errorf("%w: geohash bucket precision must be between %d and %d, got %d",
			ErrInvalidQuery, MinGeohashPrecision, MaxGeohashPrecision, prec)
	}
	return nil
}

// EncodeGeohash encodes a WGS84 (lat, lon) coordinate into a standard Niemeyer base-32 Geohash
// of length precision (1..8), matching PostGIS ST_GeoHash(ST_SetSRID(ST_MakePoint(lon, lat), 4326), precision).
func EncodeGeohash(lat, lon float64, precision int) (string, error) {
	if err := ValidateGeohashPrecision(precision); err != nil {
		return "", err
	}
	if err := (GeoPoint{Lat: lat, Lon: lon}).Validate(); err != nil {
		return "", err
	}
	minLat, maxLat := -90.0, 90.0
	minLon, maxLon := -180.0, 180.0
	isLon := true
	bit := 0
	ch := 0
	var out strings.Builder
	out.Grow(precision)
	for out.Len() < precision {
		if isLon {
			mid := (minLon + maxLon) / 2
			if lon >= mid {
				ch = (ch << 1) | 1
				minLon = mid
			} else {
				ch = ch << 1
				maxLon = mid
			}
		} else {
			mid := (minLat + maxLat) / 2
			if lat >= mid {
				ch = (ch << 1) | 1
				minLat = mid
			} else {
				ch = ch << 1
				maxLat = mid
			}
		}
		isLon = !isLon
		bit++
		if bit == 5 {
			out.WriteByte(geohashAlphabet[ch])
			bit = 0
			ch = 0
		}
	}
	return out.String(), nil
}

// DecodeGeohashBounds decodes a standard base-32 Geohash string into its exact WGS84 bounding box
// and geometric cell center.
func DecodeGeohashBounds(hash string) (GeoBoundingBox, GeoPoint, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" {
		return GeoBoundingBox{}, GeoPoint{}, fmt.Errorf("geohash cannot be empty")
	}
	minLat, maxLat := -90.0, 90.0
	minLon, maxLon := -180.0, 180.0
	isLon := true
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if c >= 128 || geohashDecodeTable[c] < 0 {
			return GeoBoundingBox{}, GeoPoint{}, fmt.Errorf("invalid geohash character %q in %q", c, hash)
		}
		v := int(geohashDecodeTable[c])
		for mask := 16; mask > 0; mask >>= 1 {
			if isLon {
				mid := (minLon + maxLon) / 2
				if v&mask != 0 {
					minLon = mid
				} else {
					maxLon = mid
				}
			} else {
				mid := (minLat + maxLat) / 2
				if v&mask != 0 {
					minLat = mid
				} else {
					maxLat = mid
				}
			}
			isLon = !isLon
		}
	}
	bbox := GeoBoundingBox{
		MinLat: minLat,
		MinLon: minLon,
		MaxLat: maxLat,
		MaxLon: maxLon,
	}
	center := GeoPoint{
		Lat: (minLat + maxLat) / 2,
		Lon: (minLon + maxLon) / 2,
	}
	return bbox, center, nil
}

// GeoShapeCentroid computes the WGS84 centroid of a validated GeoShape, matching PostGIS ST_Centroid.
func GeoShapeCentroid(g *GeoShape) (GeoPoint, error) {
	if g == nil {
		return GeoPoint{}, fmt.Errorf("nil geoshape")
	}
	switch g.Type {
	case "Point":
		pt := GeoPoint{Lat: g.point[1], Lon: g.point[0]}
		return pt, pt.Validate()
	case "LineString":
		if len(g.line) == 0 {
			return GeoPoint{}, fmt.Errorf("empty linestring")
		}
		if len(g.line) == 1 {
			return GeoPoint{Lat: g.line[0][1], Lon: g.line[0][0]}, nil
		}
		var sumLen, sumLon, sumLat float64
		for i := 0; i < len(g.line)-1; i++ {
			a, b := g.line[i], g.line[i+1]
			segLen := math.Hypot(b[0]-a[0], b[1]-a[1])
			sumLen += segLen
			sumLon += segLen * (a[0] + b[0]) / 2
			sumLat += segLen * (a[1] + b[1]) / 2
		}
		if sumLen > 0 {
			return GeoPoint{Lat: sumLat / sumLen, Lon: sumLon / sumLen}, nil
		}
		return vertexMeanPoint(g.line), nil
	case "Polygon":
		cx, cy, area := polygonAreaCentroid(g.polygon)
		if area > 1e-15 {
			return GeoPoint{Lat: cy, Lon: cx}, nil
		}
		return vertexMeanPoint(g.allVertices()), nil
	case "MultiPolygon":
		var totalArea, sumX, sumY float64
		for _, poly := range g.multiPolygon {
			cx, cy, area := polygonAreaCentroid(poly)
			if area > 0 {
				totalArea += area
				sumX += cx * area
				sumY += cy * area
			}
		}
		if totalArea > 1e-15 {
			return GeoPoint{Lat: sumY / totalArea, Lon: sumX / totalArea}, nil
		}
		return vertexMeanPoint(g.allVertices()), nil
	default:
		return GeoPoint{}, fmt.Errorf("unsupported geoshape type %q", g.Type)
	}
}

func ringAreaAndCentroid(ring [][2]float64) (cx, cy, absArea float64) {
	if len(ring) < 4 {
		return 0, 0, 0
	}
	var crossSum, sx, sy float64
	for i := 0; i < len(ring)-1; i++ {
		x0, y0 := ring[i][0], ring[i][1]
		x1, y1 := ring[i+1][0], ring[i+1][1]
		cr := x0*y1 - x1*y0
		crossSum += cr
		sx += (x0 + x1) * cr
		sy += (y0 + y1) * cr
	}
	if math.Abs(crossSum) < 1e-15 {
		return 0, 0, 0
	}
	return sx / (3 * crossSum), sy / (3 * crossSum), 0.5 * math.Abs(crossSum)
}

func polygonAreaCentroid(rings [][][2]float64) (cx, cy, netArea float64) {
	if len(rings) == 0 {
		return 0, 0, 0
	}
	exX, exY, exArea := ringAreaAndCentroid(rings[0])
	if exArea == 0 {
		return 0, 0, 0
	}
	netArea = exArea
	sumX := exX * exArea
	sumY := exY * exArea
	for _, hole := range rings[1:] {
		hx, hy, hArea := ringAreaAndCentroid(hole)
		if hArea > 0 {
			netArea -= hArea
			sumX -= hx * hArea
			sumY -= hy * hArea
		}
	}
	if netArea <= 1e-15 {
		return exX, exY, exArea
	}
	return sumX / netArea, sumY / netArea, netArea
}

func vertexMeanPoint(verts [][2]float64) GeoPoint {
	if len(verts) == 0 {
		return GeoPoint{}
	}
	var sumLon, sumLat float64
	for _, v := range verts {
		sumLon += v[0]
		sumLat += v[1]
	}
	n := float64(len(verts))
	return GeoPoint{Lat: sumLat / n, Lon: sumLon / n}
}

// ExtractObjectGeoPoint extracts a WGS84 GeoPoint from a geopoint or geoshape property value
// (automatically taking GeoShapeCentroid for geoshape properties). Returns (zero, false, nil) when val is nil.
func ExtractObjectGeoPoint(base spec.BaseType, val any) (GeoPoint, bool, error) {
	if val == nil {
		return GeoPoint{}, false, nil
	}
	switch base {
	case spec.TGeoPoint:
		gp, err := ParseGeoPointValue(val)
		if err != nil {
			return GeoPoint{}, false, err
		}
		return gp, true, nil
	case spec.TGeoShape:
		gs, err := ParseGeoShapeValue(val)
		if err != nil {
			return GeoPoint{}, false, err
		}
		gp, err := GeoShapeCentroid(gs)
		if err != nil {
			return GeoPoint{}, false, err
		}
		return gp, true, nil
	default:
		return GeoPoint{}, false, fmt.Errorf("%w: geohash requires a geopoint or geoshape property", ErrInvalidQuery)
	}
}
