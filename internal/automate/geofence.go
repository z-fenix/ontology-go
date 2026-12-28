package automate

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// MaxGeofenceZones caps active zone polygons evaluated per geofence automation.
const MaxGeofenceZones = 5000

// LoadGeofenceMemberships returns persisted zone_key -> inside states for one tracked object
// under strict tenant RLS.
func (s *Store) LoadGeofenceMemberships(ctx context.Context, ontology, automationName, objectType, pk string) (map[string]bool, error) {
	out := map[string]bool{}
	if s == nil || s.Pool == nil {
		return out, nil
	}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT zone_key, inside
FROM automate.geofence_membership
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3 AND object_type = $4 AND pk = $5`,
			tenant.OrgFrom(ctx), ontology, automationName, objectType, pk)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var zk string
			var inside bool
			if err := rows.Scan(&zk, &inside); err != nil {
				return err
			}
			out[zk] = inside
		}
		return rows.Err()
	})
	return out, err
}

// SaveGeofenceMemberships persists updated zone_key -> inside membership states for one tracked object
// (removing rows for deleted objects or inactive zones whose membership became false).
func (s *Store) SaveGeofenceMemberships(ctx context.Context, ontology, automationName, objectType, pk string, states map[string]bool, deleteAll bool) error {
	if s == nil || s.Pool == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if deleteAll {
			_, err := tx.Exec(ctx, `
DELETE FROM automate.geofence_membership
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3 AND object_type = $4 AND pk = $5`,
				orgID, ontology, automationName, objectType, pk)
			return err
		}
		zoneKeys := slices.Sorted(maps.Keys(states))
		for _, zk := range zoneKeys {
			inside := states[zk]
			if _, err := tx.Exec(ctx, `
INSERT INTO automate.geofence_membership
  (org_id, ontology, automation_name, object_type, pk, zone_key, inside, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, now())
ON CONFLICT (org_id, ontology, automation_name, object_type, pk, zone_key)
DO UPDATE SET inside = EXCLUDED.inside, updated_at = now()`,
				orgID, ontology, automationName, objectType, pk, zk, inside); err != nil {
				return err
			}
		}
		return nil
	})
}

// EvalGeofenceHysteresis evaluates whether objShape is inside zoneShape under a Schmitt-trigger
// anti-jitter dead-band of bufferMeters around the polygon boundary (zero CGO):
//   - bufferMeters <= 0: exact containment / intersection.
//   - bufferMeters > 0 and !wasInside: enters only when inside AND at least bufferMeters deep from the boundary.
//   - bufferMeters > 0 and wasInside: exits only when outside AND more than bufferMeters beyond the boundary.
func EvalGeofenceHysteresis(zoneShape, objShape *objstore.GeoShape, wasInside bool, bufferMeters float64) bool {
	if zoneShape == nil || objShape == nil {
		return false
	}
	rawInside := false
	if objShape.Type == "Point" {
		rawInside = objstore.GeoShapeContains(zoneShape, objShape)
	} else {
		rawInside = objstore.GeoShapeIntersects(objShape, zoneShape)
	}
	if bufferMeters <= 0 {
		return rawInside
	}
	if rawInside {
		if wasInside {
			return true
		}
		pt, err := objstore.GeoShapeCentroid(objShape)
		if err != nil {
			return false
		}
		depth := objstore.GeoShapeBoundaryDistanceMeters(zoneShape, pt)
		return depth >= bufferMeters
	}
	if !wasInside {
		return false
	}
	outsideDist := objstore.GeoShapeDistanceMeters(zoneShape, objShape)
	return outsideDist <= bufferMeters
}

func compileGeofenceZoneWhere(raw map[string]any) (*objstore.Where, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode zoneWhere: %w", err)
	}
	var w objstore.Where
	if err := json.Unmarshal(b, &w); err != nil {
		return nil, fmt.Errorf("decode zoneWhere: %w", err)
	}
	return &w, nil
}

type geofenceZone struct {
	obj   *objstore.Object
	shape *objstore.GeoShape
}

func loadActiveGeofenceZones(ctx context.Context, objects *objstore.Store, ont *spec.CompiledOntology, tr *spec.AutomationGeofenceTrigger) ([]geofenceZone, error) {
	if objects == nil || tr == nil {
		return nil, nil
	}
	zot := ont.ObjectTypes[tr.ZoneObjectType]
	if zot == nil {
		return nil, fmt.Errorf("unknown geofence zoneObjectType %q", tr.ZoneObjectType)
	}
	zoneWhere, err := compileGeofenceZoneWhere(tr.ZoneWhere)
	if err != nil {
		return nil, err
	}
	objs, _, err := objects.Search(ctx, ont, tr.ZoneObjectType, objstore.SearchQuery{
		Where: zoneWhere,
		Limit: MaxGeofenceZones,
	})
	if err != nil {
		return nil, err
	}
	out := make([]geofenceZone, 0, len(objs))
	for _, o := range objs {
		raw := o.Props[tr.ZoneGeometryProperty]
		if raw == nil {
			continue
		}
		sh, serr := objstore.ParseGeoShapeValue(raw)
		if serr != nil || sh == nil {
			continue
		}
		out = append(out, geofenceZone{obj: o, shape: sh})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].obj.Ref.PK < out[j].obj.Ref.PK })
	return out, nil
}

func parseTrackedGeoShape(ont *spec.CompiledOntology, objectType, propName string, props map[string]any) *objstore.GeoShape {
	if ont == nil || props == nil {
		return nil
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil
	}
	pr := ot.Properties[propName]
	if pr == nil {
		return nil
	}
	raw := props[propName]
	if raw == nil {
		return nil
	}
	sh, err := objstore.ShapeFromPropertyValue(pr.Type.Base, raw)
	if err != nil {
		return nil
	}
	return sh
}

func (p *Poller) handleGeofenceAutomation(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	row outboxRow,
	ev Event,
	run launcher,
	maxDepth int,
) error {
	tr := at.Trigger.Geofence
	if tr == nil || tr.ObjectType != ev.ObjectType {
		return nil
	}
	zones, err := loadActiveGeofenceZones(ctx, p.Objects, ont, tr)
	if err != nil {
		return err
	}
	prevMap, err := p.Store.LoadGeofenceMemberships(ctx, ont.APIName, at.APIName, ev.ObjectType, ev.PK)
	if err != nil {
		return err
	}

	var curShape *objstore.GeoShape
	if ev.Op != "DELETE" {
		curShape = parseTrackedGeoShape(ont, ev.ObjectType, tr.GeometryProperty, ev.Object)
	}
	var prevShape *objstore.GeoShape
	if ev.Op != "CREATE" && len(ev.Previous) > 0 {
		prevShape = parseTrackedGeoShape(ont, ev.ObjectType, tr.GeometryProperty, ev.Previous)
	}

	zoneByKey := make(map[string]geofenceZone, len(zones))
	allKeys := map[string]bool{}
	for _, z := range zones {
		zoneByKey[z.obj.Ref.PK] = z
		allKeys[z.obj.Ref.PK] = true
	}
	for zk := range prevMap {
		allKeys[zk] = true
	}

	nextMap := make(map[string]bool, len(allKeys))
	type firedEdge struct {
		zoneKey    string
		transition string
		zoneObj    *objstore.Object
	}
	var fired []firedEdge
	for _, zk := range slices.Sorted(maps.Keys(allKeys)) {
		z, active := zoneByKey[zk]
		wasInside, known := prevMap[zk]
		if !known && prevShape != nil && active {
			wasInside = EvalGeofenceHysteresis(z.shape, prevShape, false, tr.BufferMeters)
		}
		nextInside := false
		if active && curShape != nil {
			nextInside = EvalGeofenceHysteresis(z.shape, curShape, wasInside, tr.BufferMeters)
		}
		nextMap[zk] = nextInside
		if !wasInside && nextInside {
			if tr.Transition == "ENTER" || tr.Transition == "BOTH" {
				fired = append(fired, firedEdge{zoneKey: zk, transition: "ENTER", zoneObj: z.obj})
			}
		} else if wasInside && !nextInside {
			if tr.Transition == "EXIT" || tr.Transition == "BOTH" {
				fired = append(fired, firedEdge{zoneKey: zk, transition: "EXIT", zoneObj: z.obj})
			}
		}
	}

	// Initial datasource sync seeds baseline membership without firing unless includeInitialSync is true.
	if ev.InitialSync && !tr.IncludeInitialSync {
		return p.Store.SaveGeofenceMemberships(ctx, ont.APIName, at.APIName, ev.ObjectType, ev.PK, nextMap, ev.Op == "DELETE")
	}

	if len(fired) > 0 && strings.TrimSpace(tr.Condition) != "" {
		ok, cerr := p.cond.evalEvent(at.APIName, tr.Condition, ev)
		if cerr != nil {
			o := occasion{
				cause:       fmt.Sprintf("geofence:%d", row.ID),
				trigger:     "geofence:" + ev.ObjectType + ":" + ev.PK + ":" + ev.Op,
				triggerKind: "GEOFENCE",
				objectType:  ev.ObjectType,
				pk:          ev.PK,
				vars:        eventVars(ev),
				causalDepth: ev.CausalDepth,
			}
			if serr := run.skip(ctx, ont, at, o, cerr.Error()); serr != nil {
				return serr
			}
			return p.Store.SaveGeofenceMemberships(ctx, ont.APIName, at.APIName, ev.ObjectType, ev.PK, nextMap, ev.Op == "DELETE")
		}
		if !ok {
			fired = nil
		}
	}

	for _, edge := range fired {
		vars := eventVars(ev)
		vars["transition"] = edge.transition
		vars["zoneKey"] = edge.zoneKey
		vars["zonePk"] = edge.zoneKey
		vars["zoneObjectType"] = tr.ZoneObjectType
		if edge.zoneObj != nil {
			vars["zone"] = edge.zoneObj.Props
		} else {
			vars["zone"] = map[string]any{}
		}
		o := occasion{
			cause:       fmt.Sprintf("geofence:%d:%s:%s", row.ID, edge.zoneKey, edge.transition),
			trigger:     fmt.Sprintf("geofence:%s:%s:%s:%s", ev.ObjectType, ev.PK, edge.transition, edge.zoneKey),
			triggerKind: "GEOFENCE",
			objectType:  ev.ObjectType,
			pk:          ev.PK,
			scopeSuffix: edge.zoneKey,
			vars:        vars,
			causalDepth: ev.CausalDepth,
		}
		if ev.CausalDepth >= maxDepth {
			metrics.CountAutomateCycleBreak(at.APIName)
			errMsg := fmt.Sprintf("CYCLE_LIMIT_EXCEEDED: causal depth %d reached maxDepth %d", ev.CausalDepth, maxDepth)
			if err := p.Store.recordOutcome(ctx,
				RunOutcome{Ontology: ont.APIName, Automation: at.APIName, Trigger: o.trigger, Cause: o.cause, Status: "FAILED", Error: errMsg},
				&RunHistoryEntry{
					Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind,
					Status: "FAILED", ObjectType: ev.ObjectType, PK: ev.PK, ActionType: at.Action.Type,
					ErrorMessage: errMsg, CausalDepth: ev.CausalDepth,
				}, nil); err != nil {
				return err
			}
			continue
		}
		if err := run.launch(ctx, ont, at, o); err != nil {
			return err
		}
	}

	return p.Store.SaveGeofenceMemberships(ctx, ont.APIName, at.APIName, ev.ObjectType, ev.PK, nextMap, ev.Op == "DELETE")
}
