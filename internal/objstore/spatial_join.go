package objstore

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
)

// Guardrails for cross-object zero-foreign-key spatial joins (ObjectSet.spatialSearchAround).
const (
	MaxSpatialJoinDistanceMeters = 500_000.0
	MaxSpatialJoinSourceObjects  = 5000
)

var (
	// ErrVirtualSpatialJoinUnsupported is returned when a virtual object type participates in spatialSearchAround.
	ErrVirtualSpatialJoinUnsupported = errors.New("virtual table is not supported in spatialSearchAround")
	// ErrSpatialJoinSourceTooLarge is returned when the visible source object set exceeds MaxSpatialJoinSourceObjects.
	ErrSpatialJoinSourceTooLarge = errors.New("spatialSearchAround source exceeds maximum visible objects")
)

// SpatialSearchAroundObjectSet pivots from Source to TargetType using a geometric predicate
// between SourceField and TargetField without requiring any declared foreign-key or M:N link.
type SpatialSearchAroundObjectSet struct {
	Source         ObjectSetDef  `json:"source"`
	From           *ObjectSetDef `json:"from,omitempty"`
	SourceField    string        `json:"sourceField"`
	TargetType     string        `json:"targetType"`
	TargetField    string        `json:"targetField"`
	Predicate      string        `json:"predicate"` // intersects | within | contains | withinDistance
	DistanceMeters *float64      `json:"distanceMeters,omitempty"`
}

// EffectiveSource returns Source when populated, falling back to the optional From alias.
func (s *SpatialSearchAroundObjectSet) EffectiveSource() *ObjectSetDef {
	if s == nil {
		return nil
	}
	if _, err := s.Source.op(); err == nil {
		return &s.Source
	}
	if s.From != nil {
		return s.From
	}
	return &s.Source
}

// ValidateSpatialJoinPredicate checks predicate and distanceMeters guardrails (withinDistance <= 500,000m).
func ValidateSpatialJoinPredicate(predicate string, distanceMeters *float64) (string, float64, error) {
	pred := strings.TrimSpace(predicate)
	switch pred {
	case "intersects", "within", "contains":
		if distanceMeters != nil {
			return "", 0, fmt.Errorf("%w: distanceMeters is only valid with spatialSearchAround predicate \"withinDistance\"", ErrInvalidQuery)
		}
		return pred, 0, nil
	case "withinDistance":
		if distanceMeters == nil {
			return "", 0, fmt.Errorf("%w: spatialSearchAround predicate \"withinDistance\" requires distanceMeters", ErrInvalidQuery)
		}
		d := *distanceMeters
		if math.IsNaN(d) || math.IsInf(d, 0) || d < 0 {
			return "", 0, fmt.Errorf("%w: spatialSearchAround distanceMeters must be a finite number >= 0", ErrInvalidQuery)
		}
		if d > MaxSpatialJoinDistanceMeters {
			return "", 0, fmt.Errorf("%w: spatialSearchAround distanceMeters (%v) exceeds maximum %g meters",
				ErrInvalidQuery, d, MaxSpatialJoinDistanceMeters)
		}
		return pred, d, nil
	default:
		return "", 0, fmt.Errorf("%w: unsupported spatialSearchAround predicate %q (expected intersects, within, contains, or withinDistance)",
			ErrInvalidQuery, predicate)
	}
}

// PointToSegmentDistanceMeters computes the spherical WGS84 distance in meters from pt to the
// geodesic segment [a, b] (where a and b are [lon, lat] degrees) using local tangent projection + Haversine.
func PointToSegmentDistanceMeters(pt GeoPoint, a, b [2]float64) float64 {
	aPt := GeoPoint{Lat: a[1], Lon: a[0]}
	bPt := GeoPoint{Lat: b[1], Lon: b[0]}
	dA := HaversineMeters(pt, aPt)
	dB := HaversineMeters(pt, bPt)
	best := math.Min(dA, dB)

	meanLatRad := ((a[1] + b[1] + pt.Lat) / 3.0) * math.Pi / 180.0
	cosLat := math.Cos(meanLatRad)
	if math.Abs(cosLat) < 1e-6 {
		return best
	}
	ax, ay := a[0]*cosLat, a[1]
	bx, by := b[0]*cosLat, b[1]
	px, py := pt.Lon*cosLat, pt.Lat
	dx, dy := bx-ax, by-ay
	lenSq := dx*dx + dy*dy
	if lenSq <= 1e-24 {
		return best
	}
	t := ((px-ax)*dx + (py-ay)*dy) / lenSq
	if t <= 0 || t >= 1 {
		return best
	}
	proj := GeoPoint{
		Lat: a[1] + t*(b[1]-a[1]),
		Lon: a[0] + t*(b[0]-a[0]),
	}
	if dProj := HaversineMeters(pt, proj); dProj < best {
		return dProj
	}
	return best
}

// GeoShapeBoundaryDistanceMeters returns the minimum spherical distance in meters from pt to any
// boundary edge or vertex of g (even when pt lies inside g).
func GeoShapeBoundaryDistanceMeters(g *GeoShape, pt GeoPoint) float64 {
	if g == nil {
		return math.Inf(1)
	}
	best := math.Inf(1)
	for _, seg := range g.allSegments() {
		if d := PointToSegmentDistanceMeters(pt, seg[0], seg[1]); d < best {
			best = d
		}
	}
	if math.IsInf(best, 1) {
		for _, v := range g.allVertices() {
			if d := HaversineMeters(pt, GeoPoint{Lat: v[1], Lon: v[0]}); d < best {
				best = d
			}
		}
	}
	return best
}

// GeoShapeDistanceMeters returns the minimum spherical WGS84 distance in meters between shapes a and b
// (0 when they intersect or overlap).
func GeoShapeDistanceMeters(a, b *GeoShape) float64 {
	if a == nil || b == nil {
		return math.Inf(1)
	}
	if GeoShapeIntersects(a, b) {
		return 0
	}
	best := math.Inf(1)
	for _, v := range a.allVertices() {
		if d := GeoShapeMinDistanceMeters(b, GeoPoint{Lat: v[1], Lon: v[0]}); d < best {
			best = d
		}
	}
	for _, v := range b.allVertices() {
		if d := GeoShapeMinDistanceMeters(a, GeoPoint{Lat: v[1], Lon: v[0]}); d < best {
			best = d
		}
	}
	return best
}

// ShapeFromPropertyValue converts a geopoint or geoshape property value into a validated *GeoShape.
func ShapeFromPropertyValue(base spec.BaseType, val any) (*GeoShape, error) {
	if val == nil {
		return nil, fmt.Errorf("geometry value is nil")
	}
	return shapeFromValue(base, val)
}

// EvalSpatialJoinPredicate evaluates a spatialSearchAround predicate between srcShape and tgtShape in pure Go (zero CGO).
func EvalSpatialJoinPredicate(predicate string, distanceMeters float64, srcShape, tgtShape *GeoShape) (bool, error) {
	if srcShape == nil || tgtShape == nil {
		return false, nil
	}
	switch predicate {
	case "intersects":
		return GeoShapeIntersects(tgtShape, srcShape), nil
	case "within":
		return GeoShapeContains(srcShape, tgtShape), nil
	case "contains":
		return GeoShapeContains(tgtShape, srcShape), nil
	case "withinDistance":
		return GeoShapeDistanceMeters(srcShape, tgtShape) <= distanceMeters, nil
	default:
		return false, fmt.Errorf("%w: unsupported spatialSearchAround predicate %q", ErrInvalidQuery, predicate)
	}
}

// objectSetTouchesVirtual reports whether def references any virtual table or virtual action log ObjectType.
func objectSetTouchesVirtual(ont *spec.CompiledOntology, def *ObjectSetDef, depth int) bool {
	if ont == nil || def == nil || depth > MaxObjectSetDepth {
		return false
	}
	isVirt := func(typ string) bool {
		ot := ont.ObjectTypes[typ]
		return ot != nil && (ot.IsVirtualTable() || ot.IsVirtual())
	}
	switch {
	case def.Base != nil:
		if def.Base.ObjectType != "" {
			return isVirt(def.Base.ObjectType)
		}
		if def.Base.InterfaceType != "" {
			for _, impl := range implementingTypesOf(ont, def.Base.InterfaceType) {
				if isVirt(impl) {
					return true
				}
			}
		}
	case def.Filter != nil:
		return objectSetTouchesVirtual(ont, &def.Filter.From, depth+1)
	case def.SearchAround != nil:
		return objectSetTouchesVirtual(ont, &def.SearchAround.From, depth+1)
	case def.NarrowTo != nil:
		if def.NarrowTo.ObjectType != "" && !strings.HasPrefix(def.NarrowTo.ObjectType, "@") && isVirt(def.NarrowTo.ObjectType) {
			return true
		}
		return objectSetTouchesVirtual(ont, &def.NarrowTo.From, depth+1)
	case def.SpatialSearchAround != nil:
		if isVirt(def.SpatialSearchAround.TargetType) {
			return true
		}
		return objectSetTouchesVirtual(ont, def.SpatialSearchAround.EffectiveSource(), depth+1)
	case len(def.Union) > 0:
		for i := range def.Union {
			if objectSetTouchesVirtual(ont, &def.Union[i], depth+1) {
				return true
			}
		}
	case len(def.Intersect) > 0:
		for i := range def.Intersect {
			if objectSetTouchesVirtual(ont, &def.Intersect[i], depth+1) {
				return true
			}
		}
	case def.Subtract != nil:
		return objectSetTouchesVirtual(ont, &def.Subtract.Left, depth+1) ||
			objectSetTouchesVirtual(ont, &def.Subtract.Right, depth+1)
	}
	return false
}

func checkGeoProperty(prop *spec.Property, owner, field, role string) error {
	if prop == nil {
		return fmt.Errorf("%w: unknown %s property %s.%s", ErrInvalidQuery, role, owner, field)
	}
	if prop.Type.Base != spec.TGeoPoint && prop.Type.Base != spec.TGeoShape {
		return fmt.Errorf("%w: spatialSearchAround %s %s.%s must be geopoint or geoshape, got %s",
			ErrInvalidQuery, role, owner, field, prop.Type)
	}
	return nil
}

func spatialPredicateSQL(b *builder, pred string, dist float64, srcCol string, srcBase spec.BaseType, tgtCol string, tgtBase spec.BaseType) string {
	switch pred {
	case "withinDistance":
		srcGeog := srcCol
		if srcBase == spec.TGeoShape {
			srcGeog = "(" + srcCol + ")::geography"
		}
		tgtGeog := tgtCol
		if tgtBase == spec.TGeoShape {
			tgtGeog = "(" + tgtCol + ")::geography"
		}
		distArg := b.raw(dist, "::double precision")
		return fmt.Sprintf("(%s IS NOT NULL AND %s IS NOT NULL AND ST_DWithin(%s, %s, %s))",
			srcCol, tgtCol, tgtGeog, srcGeog, distArg)
	default:
		srcGeom := srcCol
		if srcBase == spec.TGeoPoint {
			srcGeom = "(" + srcCol + ")::geometry"
		}
		tgtGeom := tgtCol
		if tgtBase == spec.TGeoPoint {
			tgtGeom = "(" + tgtCol + ")::geometry"
		}
		fn := "ST_Intersects"
		switch pred {
		case "within":
			fn = "ST_Within"
		case "contains":
			fn = "ST_Contains"
		}
		return fmt.Sprintf("(%s IS NOT NULL AND %s IS NOT NULL AND %s(%s, %s))",
			srcCol, tgtCol, fn, tgtGeom, srcGeom)
	}
}

func compileSpatialSearchAround(b *builder, sa *SpatialSearchAroundObjectSet, depth int, noteType func(string)) (string, SetTarget, error) {
	if sa == nil {
		return "", SetTarget{}, fmt.Errorf("%w: spatialSearchAround is required", ErrInvalidQuery)
	}
	srcDef := sa.EffectiveSource()
	if srcDef == nil {
		return "", SetTarget{}, fmt.Errorf("%w: spatialSearchAround.source is required", ErrInvalidQuery)
	}
	srcField := strings.TrimSpace(sa.SourceField)
	tgtType := strings.TrimSpace(sa.TargetType)
	tgtField := strings.TrimSpace(sa.TargetField)
	if srcField == "" || tgtType == "" || tgtField == "" {
		return "", SetTarget{}, fmt.Errorf("%w: spatialSearchAround requires sourceField, targetType, and targetField", ErrInvalidQuery)
	}
	pred, dist, err := ValidateSpatialJoinPredicate(sa.Predicate, sa.DistanceMeters)
	if err != nil {
		return "", SetTarget{}, err
	}

	// Reject virtual object types on either side with dedicated 400 VIRTUAL_SPATIAL_JOIN_UNSUPPORTED.
	if objectSetTouchesVirtual(b.ont, srcDef, depth+1) {
		return "", SetTarget{}, fmt.Errorf("%w: source objectSet references a virtual object type", ErrVirtualSpatialJoinUnsupported)
	}
	tgtOT := b.ont.ObjectTypes[tgtType]
	if tgtOT == nil {
		return "", SetTarget{}, fmt.Errorf("%w: object type %q", ErrUnknownType, tgtType)
	}
	if tgtOT.IsVirtualTable() || tgtOT.IsVirtual() {
		return "", SetTarget{}, fmt.Errorf("%w: targetType %q is virtual", ErrVirtualSpatialJoinUnsupported, tgtType)
	}

	// If Scenario CoW pure-Go overlay precomputed the visible matched target PKs for this node, bind them directly
	// BEFORE compiling srcDef so no orphaned SQL parameters from srcDef are left in b.args.
	if b.spatialOverrides != nil {
		if pks, ok := b.spatialOverrides[sa]; ok {
			typArg := b.raw(tgtOT.APIName, "::text")
			if len(pks) == 0 {
				return fmt.Sprintf(`(SELECT %s AS "_type", ''::text AS "_pk" WHERE FALSE)`, typArg),
					SetTarget{Kind: SetTargetObject, Name: tgtOT.APIName}, nil
			}
			pksArg := b.raw(pks, "::text[]")
			return fmt.Sprintf(`(SELECT %s AS "_type", unnest(%s) AS "_pk")`, typArg, pksArg),
				SetTarget{Kind: SetTargetObject, Name: tgtOT.APIName}, nil
		}
	}

	srcKeysSQL, srcTarget, err := compileSetKeysSQL(b, srcDef, depth+1, noteType)
	if err != nil {
		return "", SetTarget{}, err
	}
	noteType(tgtOT.APIName)
	tgtMeta, err := meta(b.ont, tgtOT.APIName)
	if err != nil {
		return "", SetTarget{}, err
	}

	// Validate targetField and record QueryField for field-level permission & markings checks.
	tgtAlias := b.alias()
	tgtColSQL, tgtProp, err := b.propExpr(tgtMeta, tgtAlias, tgtField)
	if err != nil {
		return "", SetTarget{}, err
	}
	if err := checkGeoProperty(tgtProp, tgtOT.APIName, tgtField, "targetField"); err != nil {
		return "", SetTarget{}, err
	}

	// Validate sourceField (recording QueryField on source type(s) for dual-side 403 FIELD_NOT_PERMITTED checks).
	var srcRelSQL string
	var srcColSQL string
	var srcBase spec.BaseType
	srcAlias := b.alias()
	switch srcTarget.Kind {
	case SetTargetObject:
		srcMeta, merr := meta(b.ont, srcTarget.Name)
		if merr != nil {
			return "", SetTarget{}, merr
		}
		noteType(srcMeta.ot.APIName)
		colSQL, sProp, perr := b.propExpr(srcMeta, srcAlias, srcField)
		if perr != nil {
			return "", SetTarget{}, perr
		}
		if err := checkGeoProperty(sProp, srcMeta.ot.APIName, srcField, "sourceField"); err != nil {
			return "", SetTarget{}, err
		}
		rel, rerr := b.relationFrom(srcMeta)
		if rerr != nil {
			return "", SetTarget{}, rerr
		}
		srcRelSQL = rel
		srcColSQL = colSQL
		srcBase = sProp.Type.Base
	case SetTargetInterface:
		it := b.ont.InterfaceTypes[srcTarget.Name]
		if it == nil {
			return "", SetTarget{}, fmt.Errorf("%w: interface type %q", ErrUnknownType, srcTarget.Name)
		}
		ip, ok := it.Properties[srcField]
		if !ok {
			return "", SetTarget{}, fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, srcField, srcTarget.Name)
		}
		if err := checkGeoProperty(ip, "@"+srcTarget.Name, srcField, "sourceField"); err != nil {
			return "", SetTarget{}, err
		}
		impls := implementingTypesOf(b.ont, srcTarget.Name)
		for _, impl := range impls {
			noteType(impl)
			b.fields = append(b.fields, QueryField{Type: impl, Field: srcField})
		}
		unionSQL, uerr := buildInterfaceUnionSQL(b, it, impls, nil)
		if uerr != nil {
			return "", SetTarget{}, uerr
		}
		srcRelSQL = unionSQL
		srcColSQL = ident(srcAlias, ColumnName(ip))
		srcBase = ip.Type.Base
	default:
		return "", SetTarget{}, fmt.Errorf("%w: unsupported spatialSearchAround source target %v", ErrInvalidQuery, srcTarget)
	}

	tgtRel, err := b.relationFrom(tgtMeta)
	if err != nil {
		return "", SetTarget{}, err
	}
	tgtAcc, err := b.accessCond(tgtMeta, tgtAlias)
	if err != nil {
		return "", SetTarget{}, err
	}
	setAlias := b.alias()
	predSQL := spatialPredicateSQL(b, pred, dist, srcColSQL, srcBase, tgtColSQL, tgtProp.Type.Base)
	typArg := b.raw(tgtOT.APIName, "::text")

	if srcTarget.Kind == SetTargetObject {
		srcMeta, _ := meta(b.ont, srcTarget.Name)
		srcAcc, err := b.accessCond(srcMeta, srcAlias)
		if err != nil {
			return "", SetTarget{}, err
		}
		sql := fmt.Sprintf(
			`(SELECT DISTINCT %s AS "_type", %s AS "_pk" FROM %s %s JOIN %s %s ON %s = %s."_pk" AND NOT %s AND (%s) JOIN %s %s ON NOT %s AND (%s) AND %s)`,
			typArg, ident(tgtAlias, "_pk"),
			srcKeysSQL, ident(setAlias),
			srcRelSQL, ident(srcAlias), ident(srcAlias, "_pk"), ident(setAlias), ident(srcAlias, "_deleted"), srcAcc,
			tgtRel, ident(tgtAlias), ident(tgtAlias, "_deleted"), tgtAcc, predSQL,
		)
		return sql, SetTarget{Kind: SetTargetObject, Name: tgtOT.APIName}, nil
	}

	sql := fmt.Sprintf(
		`(SELECT DISTINCT %s AS "_type", %s AS "_pk" FROM %s %s JOIN %s %s ON %s."_type" = %s."_type" AND %s."_pk" = %s."_pk" JOIN %s %s ON NOT %s AND (%s) AND %s)`,
		typArg, ident(tgtAlias, "_pk"),
		srcKeysSQL, ident(setAlias),
		srcRelSQL, ident(srcAlias), ident(srcAlias), ident(setAlias), ident(srcAlias), ident(setAlias),
		tgtRel, ident(tgtAlias), ident(tgtAlias, "_deleted"), tgtAcc, predSQL,
	)
	return sql, SetTarget{Kind: SetTargetObject, Name: tgtOT.APIName}, nil
}

// collectSpatialSearchArounds collects every SpatialSearchAroundObjectSet node in post-order (innermost first).
func collectSpatialSearchArounds(def *ObjectSetDef, out *[]*SpatialSearchAroundObjectSet) {
	if def == nil {
		return
	}
	switch {
	case def.Filter != nil:
		collectSpatialSearchArounds(&def.Filter.From, out)
	case def.SearchAround != nil:
		collectSpatialSearchArounds(&def.SearchAround.From, out)
	case def.NarrowTo != nil:
		collectSpatialSearchArounds(&def.NarrowTo.From, out)
	case def.SpatialSearchAround != nil:
		collectSpatialSearchArounds(def.SpatialSearchAround.EffectiveSource(), out)
		*out = append(*out, def.SpatialSearchAround)
	case len(def.Union) > 0:
		for i := range def.Union {
			collectSpatialSearchArounds(&def.Union[i], out)
		}
	case len(def.Intersect) > 0:
		for i := range def.Intersect {
			collectSpatialSearchArounds(&def.Intersect[i], out)
		}
	case def.Subtract != nil:
		collectSpatialSearchArounds(&def.Subtract.Left, out)
		collectSpatialSearchArounds(&def.Subtract.Right, out)
	}
}

// prepareSpatialJoins enforces the <= 5,000 visible source count guardrail for every spatialSearchAround node
// in def and performs pure-Go zero-CGO spatial reconciliation whenever a ScenarioOverlay touches source or target types.
func (s *Store) prepareSpatialJoins(ctx context.Context, db DB, ont *spec.CompiledOntology, def *ObjectSetDef, vis VisMap, ov *ScenarioOverlay) (map[*SpatialSearchAroundObjectSet][]string, error) {
	var nodes []*SpatialSearchAroundObjectSet
	collectSpatialSearchArounds(def, &nodes)
	if len(nodes) == 0 {
		return nil, nil
	}
	overrides := map[*SpatialSearchAroundObjectSet][]string{}
	for _, sa := range nodes {
		srcDef := sa.EffectiveSource()
		if objectSetTouchesVirtual(ont, srcDef, 0) {
			return nil, fmt.Errorf("%w: source objectSet references a virtual object type", ErrVirtualSpatialJoinUnsupported)
		}
		tgtOT := ont.ObjectTypes[strings.TrimSpace(sa.TargetType)]
		if tgtOT == nil {
			return nil, fmt.Errorf("%w: object type %q", ErrUnknownType, sa.TargetType)
		}
		if tgtOT.IsVirtualTable() || tgtOT.IsVirtual() {
			return nil, fmt.Errorf("%w: targetType %q is virtual", ErrVirtualSpatialJoinUnsupported, sa.TargetType)
		}

		// Step 1: Count caller-visible source objects with LIMIT 5001 short-circuit (zero unauthorized count leak).
		cb := newBuilder(ctx, ont, vis)
		cb.overlay = ov
		cb.spatialOverrides = overrides
		srcKeysSQL, srcTarget, err := compileSetKeysSQL(cb, srcDef, 0, nil)
		if err != nil {
			return nil, err
		}
		var srcCount int
		countSQL := fmt.Sprintf(`SELECT count(*) FROM (SELECT 1 FROM %s "_src_lim" LIMIT %d) "_cnt"`, srcKeysSQL, MaxSpatialJoinSourceObjects+1)
		if err := db.QueryRow(ctx, countSQL, cb.args...).Scan(&srcCount); err != nil {
			return nil, err
		}
		if srcCount > MaxSpatialJoinSourceObjects {
			return nil, fmt.Errorf("%w: source objectSet contains more than %d visible objects",
				ErrSpatialJoinSourceTooLarge, MaxSpatialJoinSourceObjects)
		}

		// Step 2: When X-Onto-Scenario touches either source type(s) or targetType, reconcile spatial membership
		// in pure Go using Haversine + ray-casting/polygon intersection (zero CGO).
		if ov == nil {
			continue
		}
		srcTypes := []string{}
		if srcTarget.Kind == SetTargetObject {
			srcTypes = []string{srcTarget.Name}
		} else {
			srcTypes = implementingTypesOf(ont, srcTarget.Name)
		}
		srcDirty := false
		for _, st := range srcTypes {
			if len(ov.Objects[st]) > 0 {
				srcDirty = true
				break
			}
		}
		tgtDirty := len(ov.Objects[tgtOT.APIName]) > 0
		if !srcDirty && !tgtDirty {
			continue
		}

		matchedPKs, err := s.evalSpatialJoinWithOverlay(ctx, db, ont, sa, srcDef, srcTarget, tgtOT, vis, ov, overrides)
		if err != nil {
			return nil, err
		}
		overrides[sa] = matchedPKs
	}
	if len(overrides) == 0 {
		return nil, nil
	}
	return overrides, nil
}

func (s *Store) evalSpatialJoinWithOverlay(
	ctx context.Context,
	db DB,
	ont *spec.CompiledOntology,
	sa *SpatialSearchAroundObjectSet,
	srcDef *ObjectSetDef,
	srcTarget SetTarget,
	tgtOT *spec.ObjectType,
	vis VisMap,
	ov *ScenarioOverlay,
	overrides map[*SpatialSearchAroundObjectSet][]string,
) ([]string, error) {
	pred, dist, err := ValidateSpatialJoinPredicate(sa.Predicate, sa.DistanceMeters)
	if err != nil {
		return nil, err
	}

	// 1. Collect all caller-visible source objects (<= 5000) under the active ScenarioOverlay.
	sb := newBuilder(ctx, ont, vis)
	sb.overlay = ov
	sb.spatialOverrides = overrides
	srcKeysSQL, _, err := compileSetKeysSQL(sb, srcDef, 0, nil)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, fmt.Sprintf(`SELECT "_type", "_pk" FROM %s "_src_keys"`, srcKeysSQL), sb.args...)
	if err != nil {
		return nil, err
	}
	var srcRefs []ObjectRef
	var ref ObjectRef
	if _, err := pgx.ForEachRow(rows, []any{&ref.Type, &ref.PK}, func() error {
		srcRefs = append(srcRefs, ref)
		return nil
	}); err != nil {
		return nil, err
	}
	if len(srcRefs) == 0 {
		return []string{}, nil
	}

	srcObjs, err := getManyScoped(ctx, db, ont, srcRefs, vis)
	if err != nil {
		return nil, err
	}
	srcShapes := make([]*GeoShape, 0, len(srcRefs))
	for _, r := range srcRefs {
		o := srcObjs[r]
		if o == nil {
			continue
		}
		ot := ont.ObjectTypes[o.Ref.Type]
		if ot == nil {
			continue
		}
		val, propType, ok := resolveEvalGeoField(ot, o.Props, sa.SourceField)
		if !ok || val == nil {
			continue
		}
		sh, serr := ShapeFromPropertyValue(propType, val)
		if serr == nil && sh != nil {
			srcShapes = append(srcShapes, sh)
		}
	}
	if len(srcShapes) == 0 {
		return []string{}, nil
	}

	// 2. Determine whether source objects were modified/deleted in Scenario.
	srcTypes := []string{srcTarget.Name}
	if srcTarget.Kind == SetTargetInterface {
		srcTypes = implementingTypesOf(ont, srcTarget.Name)
	}
	srcDirty := false
	for _, st := range srcTypes {
		if len(ov.Objects[st]) > 0 {
			srcDirty = true
			break
		}
	}

	matched := map[string]bool{}
	tgtOverlays := ov.Objects[tgtOT.APIName]

	if !srcDirty {
		// Source geometries are unchanged from baseline: use PostGIS pushdown for untouched target rows,
		// then exclude touched/deleted target rows and evaluate overlaid target rows in pure Go.
		bb := newBuilder(ctx, ont, vis)
		bb.overlay = nil
		bb.spatialOverrides = overrides
		baseSQL, _, berr := compileSpatialSearchAround(bb, sa, 0, func(string) {})
		if berr != nil {
			return nil, berr
		}
		bRows, qerr := db.Query(ctx, fmt.Sprintf(`SELECT "_pk" FROM %s "_base_sp"`, baseSQL), bb.args...)
		if qerr != nil {
			return nil, qerr
		}
		var pk string
		if _, ferr := pgx.ForEachRow(bRows, []any{&pk}, func() error {
			if _, touched := tgtOverlays[pk]; !touched {
				matched[pk] = true
			}
			return nil
		}); ferr != nil {
			return nil, ferr
		}
	} else {
		// Source geometries changed in Scenario: load visible untouched target rows and evaluate in pure Go.
		tb := newBuilder(ctx, ont, vis)
		tb.overlay = nil
		tm, merr := meta(ont, tgtOT.APIName)
		if merr != nil {
			return nil, merr
		}
		rel, rerr := tb.relationFrom(tm)
		if rerr != nil {
			return nil, rerr
		}
		sel, scanObj, serr := tb.selectObjectList(tm, "t0")
		if serr != nil {
			return nil, serr
		}
		acc, aerr := tb.accessCond(tm, "t0")
		if aerr != nil {
			return nil, aerr
		}
		tRows, qerr := db.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s "t0" WHERE NOT "t0"."_deleted" AND (%s)`, sel, rel, acc), tb.args...)
		if qerr != nil {
			return nil, qerr
		}
		baseTargets, cerr := pgx.CollectRows(tRows, func(row pgx.CollectableRow) (*Object, error) { return scanObj(row.Scan) })
		if cerr != nil {
			return nil, cerr
		}
		for _, tgt := range baseTargets {
			if _, touched := tgtOverlays[tgt.Ref.PK]; touched {
				continue
			}
			if evalTargetAgainstShapes(tgtOT, tgt.Props, sa.TargetField, pred, dist, srcShapes) {
				matched[tgt.Ref.PK] = true
			}
		}
	}

	// 3. Evaluate all non-deleted Scenario-overlaid target rows in pure Go after checking SQL visibility on overlay relation.
	if len(tgtOverlays) > 0 {
		ob := newBuilder(ctx, ont, vis)
		ob.overlay = ov
		tm, merr := meta(ont, tgtOT.APIName)
		if merr != nil {
			return nil, merr
		}
		ovRel, rerr := ob.relationFrom(tm)
		if rerr != nil {
			return nil, rerr
		}
		sel, scanObj, serr := ob.selectObjectList(tm, "t0")
		if serr != nil {
			return nil, serr
		}
		acc, aerr := ob.accessCond(tm, "t0")
		if aerr != nil {
			return nil, aerr
		}
		touchedPKs := sortedKeys(tgtOverlays)
		pkArg := ob.raw(touchedPKs, "::text[]")
		oRows, qerr := db.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s "t0" WHERE NOT "t0"."_deleted" AND "t0"."_pk" = ANY(%s) AND (%s)`, sel, ovRel, pkArg, acc), ob.args...)
		if qerr != nil {
			return nil, qerr
		}
		ovTargets, cerr := pgx.CollectRows(oRows, func(row pgx.CollectableRow) (*Object, error) { return scanObj(row.Scan) })
		if cerr != nil {
			return nil, cerr
		}
		for _, tgt := range ovTargets {
			if evalTargetAgainstShapes(tgtOT, tgt.Props, sa.TargetField, pred, dist, srcShapes) {
				matched[tgt.Ref.PK] = true
			}
		}
	}

	out := make([]string, 0, len(matched))
	for pk := range matched {
		out = append(out, pk)
	}
	sort.Strings(out)
	return out, nil
}

func resolveEvalGeoField(ot *spec.ObjectType, props map[string]any, field string) (any, spec.BaseType, bool) {
	val, tr, err := lookupEvalProp(ot, props, field)
	if err != nil {
		return nil, "", false
	}
	if tr.Base != spec.TGeoPoint && tr.Base != spec.TGeoShape {
		return nil, "", false
	}
	return val, tr.Base, true
}

func evalTargetAgainstShapes(tgtOT *spec.ObjectType, props map[string]any, targetField, pred string, dist float64, srcShapes []*GeoShape) bool {
	val, propType, ok := resolveEvalGeoField(tgtOT, props, targetField)
	if !ok || val == nil {
		return false
	}
	tgtShape, err := ShapeFromPropertyValue(propType, val)
	if err != nil || tgtShape == nil {
		return false
	}
	for _, srcShape := range srcShapes {
		hit, herr := EvalSpatialJoinPredicate(pred, dist, srcShape, tgtShape)
		if herr == nil && hit {
			return true
		}
	}
	return false
}
