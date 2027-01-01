package query

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// objectSetTouchesVirtualType reports whether any node in def references a virtual table or action log.
func objectSetTouchesVirtualType(ont *spec.CompiledOntology, def *objstore.ObjectSetDef, depth int) bool {
	if ont == nil || def == nil || depth > objstore.MaxObjectSetDepth {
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
			for _, impl := range implementingTypes(ont, def.Base.InterfaceType) {
				if isVirt(impl) {
					return true
				}
			}
		}
	case def.Filter != nil:
		return objectSetTouchesVirtualType(ont, &def.Filter.From, depth+1)
	case def.SearchAround != nil:
		return objectSetTouchesVirtualType(ont, &def.SearchAround.From, depth+1)
	case def.NarrowTo != nil:
		if def.NarrowTo.ObjectType != "" && !strings.HasPrefix(def.NarrowTo.ObjectType, "@") && isVirt(def.NarrowTo.ObjectType) {
			return true
		}
		return objectSetTouchesVirtualType(ont, &def.NarrowTo.From, depth+1)
	case def.SpatialSearchAround != nil:
		if isVirt(def.SpatialSearchAround.TargetType) {
			return true
		}
		return objectSetTouchesVirtualType(ont, def.SpatialSearchAround.EffectiveSource(), depth+1)
	case len(def.Union) > 0:
		for i := range def.Union {
			if objectSetTouchesVirtualType(ont, &def.Union[i], depth+1) {
				return true
			}
		}
	case len(def.Intersect) > 0:
		for i := range def.Intersect {
			if objectSetTouchesVirtualType(ont, &def.Intersect[i], depth+1) {
				return true
			}
		}
	case def.Subtract != nil:
		return objectSetTouchesVirtualType(ont, &def.Subtract.Left, depth+1) ||
			objectSetTouchesVirtualType(ont, &def.Subtract.Right, depth+1)
	}
	return false
}

// objectSetHasVirtualSpatialJoin reports whether def contains a spatialSearchAround node where
// either the source subtree or the targetType involves a virtual ObjectType (VIRTUAL <-> MATERIALIZED
// or VIRTUAL <-> VIRTUAL).
func objectSetHasVirtualSpatialJoin(ont *spec.CompiledOntology, def *objstore.ObjectSetDef) bool {
	return objectSetHasVirtualSpatialJoinDepth(ont, def, 0)
}

func objectSetHasVirtualSpatialJoinDepth(ont *spec.CompiledOntology, def *objstore.ObjectSetDef, depth int) bool {
	if ont == nil || def == nil || depth > objstore.MaxObjectSetDepth {
		return false
	}
	switch {
	case def.SpatialSearchAround != nil:
		sa := def.SpatialSearchAround
		tgtOT := ont.ObjectTypes[strings.TrimSpace(sa.TargetType)]
		if tgtOT != nil && (tgtOT.IsVirtualTable() || tgtOT.IsVirtual()) {
			return true
		}
		if objectSetTouchesVirtualType(ont, sa.EffectiveSource(), depth+1) {
			return true
		}
		return objectSetHasVirtualSpatialJoinDepth(ont, sa.EffectiveSource(), depth+1)
	case def.Filter != nil:
		return objectSetHasVirtualSpatialJoinDepth(ont, &def.Filter.From, depth+1)
	case def.SearchAround != nil:
		return objectSetHasVirtualSpatialJoinDepth(ont, &def.SearchAround.From, depth+1)
	case def.NarrowTo != nil:
		return objectSetHasVirtualSpatialJoinDepth(ont, &def.NarrowTo.From, depth+1)
	case len(def.Union) > 0:
		for i := range def.Union {
			if objectSetHasVirtualSpatialJoinDepth(ont, &def.Union[i], depth+1) {
				return true
			}
		}
	case len(def.Intersect) > 0:
		for i := range def.Intersect {
			if objectSetHasVirtualSpatialJoinDepth(ont, &def.Intersect[i], depth+1) {
				return true
			}
		}
	case def.Subtract != nil:
		return objectSetHasVirtualSpatialJoinDepth(ont, &def.Subtract.Left, depth+1) ||
			objectSetHasVirtualSpatialJoinDepth(ont, &def.Subtract.Right, depth+1)
	}
	return false
}

// inspectCrossStorageTarget validates and resolves the output SetTarget of an ObjectSet containing
// cross-storage virtual spatial joins without triggering objstore's SQL-only virtual rejection.
func inspectCrossStorageTarget(ont *spec.CompiledOntology, def *objstore.ObjectSetDef, depth int) (objstore.SetTarget, error) {
	if def == nil || depth > objstore.MaxObjectSetDepth {
		return objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "invalid objectSet")
	}
	switch {
	case def.Base != nil:
		if def.Base.ObjectType != "" {
			if ont.ObjectTypes[def.Base.ObjectType] == nil {
				return objstore.SetTarget{}, apperr.NotFound("unknown object type %q", def.Base.ObjectType)
			}
			return objstore.SetTarget{Kind: objstore.SetTargetObject, Name: def.Base.ObjectType}, nil
		}
		if def.Base.InterfaceType != "" {
			if ont.InterfaceTypes[def.Base.InterfaceType] == nil {
				return objstore.SetTarget{}, apperr.NotFound("unknown interface type %q", def.Base.InterfaceType)
			}
			return objstore.SetTarget{Kind: objstore.SetTargetInterface, Name: def.Base.InterfaceType}, nil
		}
	case def.Filter != nil:
		return inspectCrossStorageTarget(ont, &def.Filter.From, depth+1)
	case def.SpatialSearchAround != nil:
		sa := def.SpatialSearchAround
		if _, _, err := objstore.ValidateSpatialJoinPredicate(sa.Predicate, sa.DistanceMeters); err != nil {
			return objstore.SetTarget{}, queryErr(err)
		}
		tgt := strings.TrimSpace(sa.TargetType)
		if ont.ObjectTypes[tgt] == nil {
			return objstore.SetTarget{}, apperr.NotFound("unknown object type %q", tgt)
		}
		if _, err := inspectCrossStorageTarget(ont, sa.EffectiveSource(), depth+1); err != nil {
			return objstore.SetTarget{}, err
		}
		return objstore.SetTarget{Kind: objstore.SetTargetObject, Name: tgt}, nil
	case def.SearchAround != nil:
		srcT, err := inspectCrossStorageTarget(ont, &def.SearchAround.From, depth+1)
		if err != nil {
			return objstore.SetTarget{}, err
		}
		cur := srcT.Name
		for _, hop := range strings.Split(strings.TrimSpace(def.SearchAround.Link), ".") {
			nav, ok := ont.Navigate(cur, strings.TrimSpace(hop))
			if !ok {
				return objstore.SetTarget{}, apperr.BadRequest("INVALID_LINK", "unknown link %q on %s", hop, cur)
			}
			cur = nav.Target
		}
		return objstore.SetTarget{Kind: objstore.SetTargetObject, Name: cur}, nil
	case def.NarrowTo != nil:
		targetObj, targetIf, err := objstore.ResolveNarrowTarget(def.NarrowTo)
		if err != nil {
			return objstore.SetTarget{}, queryErr(err)
		}
		if targetObj != "" {
			return objstore.SetTarget{Kind: objstore.SetTargetObject, Name: targetObj}, nil
		}
		return objstore.SetTarget{Kind: objstore.SetTargetInterface, Name: targetIf}, nil
	case len(def.Union) > 0:
		return inspectCrossStorageTarget(ont, &def.Union[0], depth+1)
	case len(def.Intersect) > 0:
		return inspectCrossStorageTarget(ont, &def.Intersect[0], depth+1)
	case def.Subtract != nil:
		return inspectCrossStorageTarget(ont, &def.Subtract.Left, depth+1)
	}
	return objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "unsupported objectSet node")
}

func computeUnionBBox(shapes []*objstore.GeoShape, expandMeters float64) (topLeft, bottomRight objstore.GeoPoint, valid bool) {
	minLon, minLat := math.Inf(1), math.Inf(1)
	maxLon, maxLat := math.Inf(-1), math.Inf(-1)
	for _, sh := range shapes {
		sMinLon, sMinLat, sMaxLon, sMaxLat, ok := sh.Bounds()
		if !ok {
			continue
		}
		if sMinLon < minLon {
			minLon = sMinLon
		}
		if sMinLat < minLat {
			minLat = sMinLat
		}
		if sMaxLon > maxLon {
			maxLon = sMaxLon
		}
		if sMaxLat > maxLat {
			maxLat = sMaxLat
		}
	}
	if math.IsInf(minLon, 1) || math.IsInf(minLat, 1) {
		return objstore.GeoPoint{}, objstore.GeoPoint{}, false
	}
	// Expand by distanceMeters + small geodesic safety margin (~2%).
	marginMeters := expandMeters*1.02 + 10.0
	dLat := marginMeters / 110574.0
	maxAbsLat := math.Max(math.Abs(minLat), math.Abs(maxLat)) + dLat
	if maxAbsLat >= 89.5 {
		return objstore.GeoPoint{}, objstore.GeoPoint{}, false
	}
	cosLat := math.Cos(maxAbsLat * math.Pi / 180.0)
	if cosLat < 0.01 {
		return objstore.GeoPoint{}, objstore.GeoPoint{}, false
	}
	dLon := marginMeters / (111320.0 * cosLat)
	minLat = math.Max(-90.0, minLat-dLat)
	maxLat = math.Min(90.0, maxLat+dLat)
	if minLon-dLon < -180.0 || maxLon+dLon > 180.0 {
		// Crosses antimeridian: skip axis-aligned bbox prefilter to guarantee zero false negatives.
		return objstore.GeoPoint{}, objstore.GeoPoint{}, false
	}
	minLon -= dLon
	maxLon += dLon
	return objstore.GeoPoint{Lat: maxLat, Lon: minLon}, objstore.GeoPoint{Lat: minLat, Lon: maxLon}, true
}

func bboxGeoJSONPolygon(topLeft, bottomRight objstore.GeoPoint) map[string]any {
	return map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{topLeft.Lon, bottomRight.Lat},
			{bottomRight.Lon, bottomRight.Lat},
			{bottomRight.Lon, topLeft.Lat},
			{topLeft.Lon, topLeft.Lat},
			{topLeft.Lon, bottomRight.Lat},
		}},
	}
}

func (s *Service) collectVisibleObjectsBySearch(
	ctx context.Context,
	c Caller,
	version *int64,
	typ string,
	where *objstore.Where,
	maxLimit int,
) ([]*objstore.Object, error) {
	var out []*objstore.Object
	var token string
	for {
		ps := MaxPageSize
		if maxLimit > 0 {
			rem := maxLimit - len(out)
			if rem <= 0 {
				break
			}
			if rem < ps {
				ps = rem
			}
		}
		page, err := s.Search(ctx, c, typ, SearchRequest{
			Where:           where,
			PageSize:        ps,
			PageToken:       token,
			OntologyVersion: version,
		})
		if err != nil {
			return nil, err
		}
		for i := range page.Data {
			v := page.Data[i]
			out = append(out, &objstore.Object{
				Ref:      objstore.ObjectRef{Type: v.Type, PK: v.PK},
				RID:      v.RID,
				Version:  v.Version,
				Markings: v.Markings,
				Props:    v.Properties,
			})
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	return out, nil
}

func (s *Service) evalCrossStorageObjectSet(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	def *objstore.ObjectSetDef,
	version *int64,
	depth int,
) ([]*objstore.Object, objstore.SetTarget, error) {
	if def == nil || depth > objstore.MaxObjectSetDepth {
		return nil, objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "invalid objectSet")
	}

	// Fast-path simple Base / Filter(Base) subtrees directly through s.Search (works on PG, virtual, and stub stores).
	if simpleTyp, simpleWhere, isSimple := extractSimpleTemporalObjectSet(def); isSimple {
		objs, err := s.collectVisibleObjectsBySearch(ctx, c, version, simpleTyp, simpleWhere, 0)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		return objs, objstore.SetTarget{Kind: objstore.SetTargetObject, Name: simpleTyp}, nil
	}

	// Fast-path other subtrees that do NOT touch any virtual spatial join: delegate directly to s.ObjectSetSearch.
	if !objectSetHasVirtualSpatialJoinDepth(ont, def, depth) {
		target, err := inspectCrossStorageTarget(ont, def, depth)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		var out []*objstore.Object
		var token string
		for {
			page, serr := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
				ObjectSet:       *def,
				PageSize:        MaxPageSize,
				PageToken:       token,
				OntologyVersion: version,
			})
			if serr != nil {
				return nil, objstore.SetTarget{}, serr
			}
			for i := range page.Data {
				v := page.Data[i]
				out = append(out, &objstore.Object{
					Ref:      objstore.ObjectRef{Type: v.Type, PK: v.PK},
					RID:      v.RID,
					Version:  v.Version,
					Markings: v.Markings,
					Props:    v.Properties,
				})
			}
			if page.NextPageToken == "" {
				break
			}
			token = page.NextPageToken
		}
		return out, target, nil
	}

	switch {
	case def.SpatialSearchAround != nil:
		return s.evalCrossStorageSpatialJoin(ctx, c, ont, def.SpatialSearchAround, version, depth)

	case def.Filter != nil:
		src, target, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.Filter.From, version, depth+1)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		if def.Filter.Where == nil {
			return src, target, nil
		}
		if target.Kind == objstore.SetTargetObject {
			qf, qerr := objstore.QueryFields(ont, target.Name, def.Filter.Where, nil)
			if qerr != nil {
				return nil, objstore.SetTarget{}, queryErr(qerr)
			}
			if _, ferr := s.checkFieldsWithScope(ctx, c, ont, qf); ferr != nil {
				return nil, objstore.SetTarget{}, ferr
			}
		}
		out := make([]*objstore.Object, 0, len(src))
		for _, o := range src {
			ot := ont.ObjectTypes[o.Ref.Type]
			if ot == nil {
				continue
			}
			ok, merr := evalWhereForActor(ctx, ot, o.Props, def.Filter.Where)
			if merr != nil {
				return nil, objstore.SetTarget{}, queryErr(merr)
			}
			if ok {
				out = append(out, o)
			}
		}
		return out, target, nil

	case def.SearchAround != nil:
		src, _, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.SearchAround.From, version, depth+1)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		hops := strings.Split(strings.TrimSpace(def.SearchAround.Link), ".")
		cur := src
		var targetName string
		for _, hop := range hops {
			hop = strings.TrimSpace(hop)
			if hop == "" {
				continue
			}
			seen := map[objstore.ObjectRef]bool{}
			next := make([]*objstore.Object, 0)
			for _, o := range cur {
				page, lerr := s.Links(ctx, c, version, o.Ref.Type, o.Ref.PK, hop, MaxPageSize)
				if lerr != nil {
					if isNotFoundOrForbidden(lerr) {
						continue
					}
					return nil, objstore.SetTarget{}, lerr
				}
				for i := range page.Data {
					v := page.Data[i]
					ref := objstore.ObjectRef{Type: v.Type, PK: v.PK}
					if !seen[ref] {
						seen[ref] = true
						targetName = v.Type
						next = append(next, &objstore.Object{
							Ref:      ref,
							RID:      v.RID,
							Version:  v.Version,
							Markings: v.Markings,
							Props:    v.Properties,
						})
					}
				}
			}
			cur = next
		}
		if targetName == "" {
			t, terr := inspectCrossStorageTarget(ont, def, depth)
			if terr != nil {
				return nil, objstore.SetTarget{}, terr
			}
			return cur, t, nil
		}
		return cur, objstore.SetTarget{Kind: objstore.SetTargetObject, Name: targetName}, nil

	case def.NarrowTo != nil:
		src, _, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.NarrowTo.From, version, depth+1)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		targetObj, targetIf, err := objstore.ResolveNarrowTarget(def.NarrowTo)
		if err != nil {
			return nil, objstore.SetTarget{}, queryErr(err)
		}
		out := make([]*objstore.Object, 0, len(src))
		if targetObj != "" {
			for _, o := range src {
				if o.Ref.Type == targetObj {
					out = append(out, o)
				}
			}
			return out, objstore.SetTarget{Kind: objstore.SetTargetObject, Name: targetObj}, nil
		}
		for _, o := range src {
			if ot := ont.ObjectTypes[o.Ref.Type]; ot != nil && ot.ImplementsInterface(targetIf) {
				out = append(out, o)
			}
		}
		return out, objstore.SetTarget{Kind: objstore.SetTargetInterface, Name: targetIf}, nil

	case len(def.Union) > 0:
		seen := map[objstore.ObjectRef]bool{}
		var out []*objstore.Object
		var target objstore.SetTarget
		for i := range def.Union {
			part, t, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.Union[i], version, depth+1)
			if err != nil {
				return nil, objstore.SetTarget{}, err
			}
			if i == 0 {
				target = t
			}
			for _, o := range part {
				if !seen[o.Ref] {
					seen[o.Ref] = true
					out = append(out, o)
				}
			}
		}
		return out, target, nil

	case len(def.Intersect) > 0:
		first, target, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.Intersect[0], version, depth+1)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		cur := make(map[objstore.ObjectRef]*objstore.Object, len(first))
		for _, o := range first {
			cur[o.Ref] = o
		}
		for i := 1; i < len(def.Intersect); i++ {
			part, _, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.Intersect[i], version, depth+1)
			if err != nil {
				return nil, objstore.SetTarget{}, err
			}
			next := map[objstore.ObjectRef]*objstore.Object{}
			for _, o := range part {
				if _, ok := cur[o.Ref]; ok {
					next[o.Ref] = o
				}
			}
			cur = next
		}
		out := make([]*objstore.Object, 0, len(cur))
		for _, o := range first {
			if _, ok := cur[o.Ref]; ok {
				out = append(out, o)
			}
		}
		return out, target, nil

	case def.Subtract != nil:
		left, target, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.Subtract.Left, version, depth+1)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		right, _, err := s.evalCrossStorageObjectSet(ctx, c, ont, &def.Subtract.Right, version, depth+1)
		if err != nil {
			return nil, objstore.SetTarget{}, err
		}
		drop := make(map[objstore.ObjectRef]bool, len(right))
		for _, o := range right {
			drop[o.Ref] = true
		}
		out := make([]*objstore.Object, 0, len(left))
		for _, o := range left {
			if !drop[o.Ref] {
				out = append(out, o)
			}
		}
		return out, target, nil
	}
	return nil, objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "unsupported cross-storage objectSet node")
}

func (s *Service) evalCrossStorageSpatialJoin(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	sa *objstore.SpatialSearchAroundObjectSet,
	version *int64,
	depth int,
) ([]*objstore.Object, objstore.SetTarget, error) {
	pred, dist, err := objstore.ValidateSpatialJoinPredicate(sa.Predicate, sa.DistanceMeters)
	if err != nil {
		return nil, objstore.SetTarget{}, queryErr(err)
	}
	srcField := strings.TrimSpace(sa.SourceField)
	tgtType := strings.TrimSpace(sa.TargetType)
	tgtField := strings.TrimSpace(sa.TargetField)
	if srcField == "" || tgtType == "" || tgtField == "" {
		return nil, objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "spatialSearchAround requires sourceField, targetType, and targetField")
	}
	tgtOT, err := objectType(ont, tgtType)
	if err != nil {
		return nil, objstore.SetTarget{}, err
	}
	if err := s.checkObjectTypePurpose(ont, c, tgtOT); err != nil {
		return nil, objstore.SetTarget{}, err
	}
	tgtProp := tgtOT.Properties[tgtField]
	if tgtProp == nil || (tgtProp.Type.Base != spec.TGeoPoint && tgtProp.Type.Base != spec.TGeoShape) {
		return nil, objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "spatialSearchAround targetField %s.%s must be geopoint or geoshape", tgtType, tgtField)
	}

	// Enforce dual-side field clearance, Markings, Purpose, and Cipher checks BEFORE reading any rows!
	srcTarget, err := inspectCrossStorageTarget(ont, sa.EffectiveSource(), depth+1)
	if err != nil {
		return nil, objstore.SetTarget{}, err
	}
	dualFields := []objstore.QueryField{{Type: tgtOT.APIName, Field: tgtField}}
	switch srcTarget.Kind {
	case objstore.SetTargetObject:
		srcOT, serr := objectType(ont, srcTarget.Name)
		if serr != nil {
			return nil, objstore.SetTarget{}, serr
		}
		if err := s.checkObjectTypePurpose(ont, c, srcOT); err != nil {
			return nil, objstore.SetTarget{}, err
		}
		sp := srcOT.Properties[srcField]
		if sp == nil || (sp.Type.Base != spec.TGeoPoint && sp.Type.Base != spec.TGeoShape) {
			return nil, objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "spatialSearchAround sourceField %s.%s must be geopoint or geoshape", srcOT.APIName, srcField)
		}
		dualFields = append(dualFields, objstore.QueryField{Type: srcOT.APIName, Field: srcField})
	case objstore.SetTargetInterface:
		it := ont.InterfaceTypes[srcTarget.Name]
		if it == nil {
			return nil, objstore.SetTarget{}, apperr.NotFound("unknown interface type %q", srcTarget.Name)
		}
		ip := it.Properties[srcField]
		if ip == nil || (ip.Type.Base != spec.TGeoPoint && ip.Type.Base != spec.TGeoShape) {
			return nil, objstore.SetTarget{}, apperr.BadRequest("INVALID_QUERY", "spatialSearchAround sourceField @%s.%s must be geopoint or geoshape", srcTarget.Name, srcField)
		}
		for _, impl := range implementingTypes(ont, srcTarget.Name) {
			if iot := ont.ObjectTypes[impl]; iot != nil {
				if err := s.checkObjectTypePurpose(ont, c, iot); err != nil {
					return nil, objstore.SetTarget{}, err
				}
				dualFields = append(dualFields, objstore.QueryField{Type: impl, Field: srcField})
			}
		}
	}
	if _, err := s.checkFieldsWithScope(ctx, c, ont, dualFields); err != nil {
		return nil, objstore.SetTarget{}, err
	}

	// Enforce target type markings early.
	if !authz.ObjectTypePermittedByMarkings(tgtOT, c.Markings) {
		return nil, objstore.SetTarget{Kind: objstore.SetTargetObject, Name: tgtOT.APIName}, nil
	}

	// 1. Evaluate caller-visible source objects (capped at MaxSpatialJoinSourceObjects = 5,000).
	srcObjs, _, err := s.evalCrossStorageObjectSet(ctx, c, ont, sa.EffectiveSource(), version, depth+1)
	if err != nil {
		return nil, objstore.SetTarget{}, err
	}
	if len(srcObjs) > objstore.MaxSpatialJoinSourceObjects {
		return nil, objstore.SetTarget{}, apperr.New(http.StatusUnprocessableEntity, "SPATIAL_JOIN_SOURCE_TOO_LARGE",
			"spatialSearchAround source has %d visible objects (max %d)", len(srcObjs), objstore.MaxSpatialJoinSourceObjects)
	}

	srcShapes := make([]*objstore.GeoShape, 0, len(srcObjs))
	for _, so := range srcObjs {
		sot := ont.ObjectTypes[so.Ref.Type]
		if sot == nil {
			continue
		}
		sp := sot.Properties[srcField]
		if sp == nil {
			continue
		}
		raw := so.Props[srcField]
		if raw == nil {
			continue
		}
		if sh, serr := objstore.ShapeFromPropertyValue(sp.Type.Base, raw); serr == nil && sh != nil {
			srcShapes = append(srcShapes, sh)
		}
	}
	if len(srcShapes) == 0 {
		return nil, objstore.SetTarget{Kind: objstore.SetTargetObject, Name: tgtOT.APIName}, nil
	}

	// 2. Push down WGS84 union Bounding Box pre-filter onto target datasource when applicable.
	var bboxWhere *objstore.Where
	expandDist := 0.0
	if pred == "withinDistance" {
		expandDist = dist
	}
	if tl, br, ok := computeUnionBBox(srcShapes, expandDist); ok {
		if tgtOT.HasMaterializedTable() {
			if tgtProp.Type.Base == spec.TGeoPoint {
				bboxWhere = &objstore.Where{
					WithinBoundingBox: &objstore.WithinBoundingBoxCmp{
						Field:       tgtField,
						TopLeft:     tl,
						BottomRight: br,
					},
				}
			} else if tgtProp.Type.Base == spec.TGeoShape {
				bboxWhere = &objstore.Where{
					Intersects: &objstore.GeoShapeCmp{
						Field: tgtField,
						Shape: bboxGeoJSONPolygon(tl, br),
					},
				}
			}
		} else if tgtProp.Type.Base == spec.TGeoPoint {
			bboxWhere = &objstore.Where{
				WithinBoundingBox: &objstore.WithinBoundingBoxCmp{
					Field:       tgtField,
					TopLeft:     tl,
					BottomRight: br,
				},
			}
		}
	}

	tgtCandidates, err := s.collectVisibleObjectsBySearch(ctx, c, version, tgtOT.APIName, bboxWhere, 0)
	if err != nil && bboxWhere != nil && !tgtOT.HasMaterializedTable() {
		// Virtual connector may not support SQL bbox pushdown (e.g., REST/custom JSONB column): fall back cleanly.
		tgtCandidates, err = s.collectVisibleObjectsBySearch(ctx, c, version, tgtOT.APIName, nil, 0)
	}
	if err != nil {
		return nil, objstore.SetTarget{}, err
	}

	// 3. Evaluate exact spherical WGS84 spatial predicate in pure Go (zero CGO).
	matched := make([]*objstore.Object, 0, len(tgtCandidates))
	seenPK := map[string]bool{}
	for _, to := range tgtCandidates {
		if seenPK[to.Ref.PK] {
			continue
		}
		raw := to.Props[tgtField]
		if raw == nil {
			continue
		}
		tShape, serr := objstore.ShapeFromPropertyValue(tgtProp.Type.Base, raw)
		if serr != nil || tShape == nil {
			continue
		}
		for _, sShape := range srcShapes {
			if hit, herr := objstore.EvalSpatialJoinPredicate(pred, dist, sShape, tShape); herr == nil && hit {
				seenPK[to.Ref.PK] = true
				matched = append(matched, to)
				break
			}
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].Ref.PK < matched[j].Ref.PK })
	return matched, objstore.SetTarget{Kind: objstore.SetTargetObject, Name: tgtOT.APIName}, nil
}

func (s *Service) crossStorageObjectSetSearch(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	expanded *objstore.ObjectSetDef,
	req ObjectSetSearchRequest,
) (*Page, error) {
	objsAll, target, err := s.evalCrossStorageObjectSet(ctx, c, ont, expanded, req.OntologyVersion, 0)
	if err != nil {
		return nil, err
	}
	if len(req.OrderBy) > 0 && target.Kind == objstore.SetTargetObject {
		sortFields := make([]string, len(req.OrderBy))
		for i, ob := range req.OrderBy {
			sortFields[i] = ob.Field
		}
		qf, qerr := objstore.QueryFields(ont, target.Name, nil, sortFields)
		if qerr != nil {
			return nil, queryErr(qerr)
		}
		if _, ferr := s.checkFieldsWithScope(ctx, c, ont, qf); ferr != nil {
			return nil, ferr
		}
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}
	hash := objectSetHash(expanded, req.OrderBy)
	after, err := s.pageTokens().decode(req.PageToken, ont.Version, hash)
	if err != nil {
		return nil, err
	}
	paged, more, err := pageObjects(objsAll, objstore.SearchQuery{
		OrderBy: req.OrderBy,
		After:   after,
		Limit:   size,
	}, compareNullsLast)
	if err != nil {
		return nil, queryErr(err)
	}
	// Objects returned by collectVisibleObjectsBySearch already came from s.Search -> s.views;
	// pass through ObjectView construction cleanly preserving redaction/markings.
	vs, err := s.views(ctx, c, ont, paged)
	if err != nil {
		return nil, err
	}
	page := &Page{
		Data:            vs,
		OntologyVersion: ont.Version,
		Visibility:      VisibilityPerObject,
	}
	if more && len(paged) > 0 {
		page.NextPageToken = s.pageTokens().encode(paged[len(paged)-1].Position, ont.Version, hash)
	}
	return page, nil
}

func (s *Service) crossStorageObjectSetAggregate(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	expanded *objstore.ObjectSetDef,
	req ObjectSetAggregateRequest,
) (*AggregateResult, error) {
	objsAll, target, err := s.evalCrossStorageObjectSet(ctx, c, ont, expanded, req.OntologyVersion, 0)
	if err != nil {
		return nil, err
	}
	extraFields := objstore.GroupFields(req.GroupBy, req.GroupByBuckets)
	for _, m := range req.Metrics {
		if m.Field != "" {
			extraFields = append(extraFields, m.Field)
		}
	}
	if len(extraFields) > 0 && target.Kind == objstore.SetTargetObject {
		qf, qerr := objstore.QueryFields(ont, target.Name, nil, extraFields)
		if qerr != nil {
			return nil, queryErr(qerr)
		}
		if _, ferr := s.checkFieldsWithScope(ctx, c, ont, qf); ferr != nil {
			return nil, ferr
		}
	}
	// Reuse temporalEvaluator.aggregateSlice's pure-Go aggregation/geohash/dateHistogram/percentile engine.
	te := &temporalEvaluator{
		svc:    s,
		caller: c,
		ont:    ont,
	}
	rows, more, err := te.aggregateSlice(ctx, target.Name, objsAll, objstore.AggQuery{
		GroupBy:        req.GroupBy,
		GroupByBuckets: req.GroupByBuckets,
		Metrics:        req.Metrics,
		Limit:          req.Limit,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	if rows == nil {
		rows = []objstore.AggRow{}
	}
	return &AggregateResult{
		Groups:          rows,
		Truncated:       more,
		OntologyVersion: ont.Version,
		Visibility:      VisibilityPerObject,
	}, nil
}

// formatCrossStorageSpatialErr ensures helpful messages for unexpected errors.
var _ = fmt.Sprintf
