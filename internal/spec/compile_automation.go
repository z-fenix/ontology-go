// Package spec: compile_automation.go compiles automationType/automationTypes blocks (Spec 7.2's
// Automate): event- or schedule-triggered rules that invoke an action without a human or agent.
package spec

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	"gopkg.in/yaml.v3"
)

var (
	automationStepCELOnce sync.Once
	automationStepCELEnv  *cel.Env
	automationStepCELErr  error
)

// maxDossierRecipients is the most recipients that query-service accepts for one delivery.
const maxDossierRecipients = 100

func compileAutomationStepWhenCEL(expr string) error {
	automationStepCELOnce.Do(func() {
		changedMacro := cel.GlobalMacro("changed", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *cel.Error) {
			return eh.NewCall(operators.In, args[0], eh.NewIdent("changedFields")), nil
		})
		automationStepCELEnv, automationStepCELErr = cel.NewEnv(
			cel.Variable("object", cel.MapType(cel.StringType, cel.DynType)),
			cel.Variable("previous", cel.MapType(cel.StringType, cel.DynType)),
			cel.Variable("changedFields", cel.ListType(cel.StringType)),
			cel.Variable("source", cel.StringType),
			cel.Variable("steps", cel.MapType(cel.StringType, cel.DynType)),
			cel.Macros(changedMacro),
		)
	})
	if automationStepCELErr != nil {
		return automationStepCELErr
	}
	parsed, iss := automationStepCELEnv.Compile(expr)
	if iss != nil && iss.Err() != nil {
		return iss.Err()
	}
	if parsed.OutputType() != cel.BoolType && parsed.OutputType() != cel.DynType {
		return fmt.Errorf("expression must evaluate to bool, got %s", parsed.OutputType())
	}
	return nil
}

// rawAutomationType is the YAML shape of an `automationType`/`automationTypes` block.
type rawAutomationType struct {
	APIName             string                 `yaml:"apiName"`
	DisplayName         string                 `yaml:"displayName"`
	Description         string                 `yaml:"description"`
	I18n                I18nMap                `yaml:"i18n"`
	Enabled             *bool                  `yaml:"enabled"` // nil means true: an automation is on unless turned off
	Purpose             string                 `yaml:"purpose"`
	PrincipalID         string                 `yaml:"principalId"`
	Trigger             rawAutomationTrig      `yaml:"trigger"`
	Action              *AutomationAction      `yaml:"action"`
	Effect              *AutomationEffect      `yaml:"effect"`
	Effects             []AutomationEffectStep `yaml:"effects"`
	MuteWindow          string                 `yaml:"muteWindow"`
	MuteWindowSeconds   int                    `yaml:"muteWindowSeconds"`
	MuteScope           string                 `yaml:"muteScope"`
	DigestWindowSeconds int                    `yaml:"digestWindowSeconds"`
	DigestNotify        *AutomationNotifyStep  `yaml:"digestNotify"`
	RetryPolicy         *AutomationRetryPolicy `yaml:"retryPolicy"`
}

// rawAutomationTrig mirrors AutomationTrigger but as pointers, so YAML decoding leaves whichever
// of event/schedule/objectSet/timeseries/geofence was not written as a true nil (not a zero-valued struct),
// for the AU001 exactly-one check.
type rawAutomationTrig struct {
	Event         *AutomationEvent                `yaml:"event"`
	Schedule      *AutomationSchedule             `yaml:"schedule"`
	ObjectSet     *AutomationObjectSetTrigger     `yaml:"objectSet"`
	TimeSeries    *AutomationTimeSeriesTrigger    `yaml:"timeseries"`
	Geofence      *AutomationGeofenceTrigger      `yaml:"geofence"`
	PlatformEvent *AutomationPlatformEventTrigger `yaml:"platformEvent"`
}

var validGeofenceTransitions = map[string]bool{"ENTER": true, "EXIT": true, "BOTH": true}
var validScheduleExecutionModes = map[string]bool{"ONCE": true, "FOR_EACH_OBJECT": true, "ATOMIC_BATCH": true}
var validPlatformEventKinds = map[string]bool{
	"DATA_HEALTH_VIOLATION":   true,
	"SCHEMA_DRIFT_DETECTED":   true,
	"PIPELINE_FAILED":         true,
	"QUARANTINE_SPIKE":        true,
	"FINOPS_BUDGET_THRESHOLD": true,
}
var validPlatformEventSeverities = map[string]bool{
	"INFO":     true,
	"WARNING":  true,
	"WARN":     true,
	"CRITICAL": true,
	"BREACH":   true,
}
var savedObjectSetIDRe = regexp.MustCompile(`^sos_[a-zA-Z0-9_-]{4,64}$`)

var validObjectSetModes = map[string]bool{"ADDED": true, "REMOVED": true, "THRESHOLD": true}
var validThresholdOps = map[string]bool{"gt": true, "gte": true, "lt": true, "lte": true, "eq": true}
var validTimeSeriesAggs = map[string]bool{"": true, "avg": true, "max": true, "min": true, "last": true}
var validTimeSeriesOps = map[string]bool{"gt": true, "gte": true, "lt": true, "lte": true}

var validEventOn = map[string]bool{"CREATE": true, "MODIFY": true, "DELETE": true}

var validEventSources = map[string]bool{"ACTION": true, "DATASOURCE": true}

// cronFieldRe is a structural check only (WH001's level of rigor, not full cron semantics): each
// of the 5 fields may use digits, *, /, -, and , in any combination. internal/automate's
// scheduler, which actually parses the expression to compute run times, is the real validator.
var cronFieldRe = regexp.MustCompile(`^[\d*/,-]+$`)

func validCron(s string) bool {
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return false
	}
	for _, f := range fields {
		if !cronFieldRe.MatchString(f) {
			return false
		}
	}
	return true
}

func validTimezone(name string) bool {
	_, err := time.LoadLocation(name)
	return err == nil
}

func (c *compiler) compileAutomationType(l located[rawAutomationType]) {
	r, f, n := l.v, l.file, l.node
	p := "automationTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "enabled", "purpose", "principalId", "trigger", "action", "effect", "effects",
		"muteWindow", "muteWindowSeconds", "muteScope", "digestWindowSeconds", "digestNotify", "retryPolicy")
	if !reMemberName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "automation apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.Automations == nil {
		c.out.Automations = map[string]*AutomationType{}
	}
	if prev, ok := c.out.Automations[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate automation %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	enabled := true
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	var act AutomationAction
	if r.Action != nil {
		act = *r.Action
	}
	at := &AutomationType{
		APIName:             r.APIName,
		DisplayName:         r.DisplayName,
		Description:         r.Description,
		I18n:                r.I18n,
		Enabled:             enabled,
		Purpose:             strings.TrimSpace(r.Purpose),
		PrincipalID:         strings.TrimSpace(r.PrincipalID),
		Action:              act,
		Effect:              r.Effect,
		Effects:             r.Effects,
		MuteWindowSeconds:   r.MuteWindowSeconds,
		MuteScope:           strings.ToUpper(strings.TrimSpace(r.MuteScope)),
		DigestWindowSeconds: r.DigestWindowSeconds,
		DigestNotify:        r.DigestNotify,
		RetryPolicy:         r.RetryPolicy,
		Pos:                 posOf(f, n),
	}
	if at.DisplayName == "" {
		at.DisplayName = r.APIName
	}
	c.out.Automations[r.APIName] = at

	if r.MuteWindow != "" {
		if r.MuteWindowSeconds > 0 {
			c.errf("AU010", fieldPos(f, n, "muteWindow"), p+".muteWindow", "automation cannot set both muteWindow and muteWindowSeconds")
		} else if dur, err := time.ParseDuration(strings.TrimSpace(r.MuteWindow)); err != nil || dur < 0 || dur > 7*24*time.Hour {
			c.errf("AU010", fieldPos(f, n, "muteWindow"), p+".muteWindow", "muteWindow %q must be a valid Go duration between 0s and 168h", r.MuteWindow)
		} else {
			at.MuteWindowSeconds = int(dur.Seconds())
		}
	}

	c.compileAutomationTrigger(f, n, p, at, r.Trigger)
	if r.RetryPolicy != nil {
		c.compileAutomationRetryPolicy(f, n, p, at)
	}
	c.compileAutomationWindows(f, n, p, at)

	hasAction := r.Action != nil && strings.TrimSpace(r.Action.Type) != ""
	hasAgentTask := r.Effect != nil && r.Effect.AgentTask != nil
	hasEffectsField := fieldNode(n, "effects") != nil
	hasEffects := len(r.Effects) > 0

	if hasEffectsField {
		if hasAction || hasAgentTask {
			c.errf("AU010", posOf(f, n), p+".effects", "automation cannot combine effects[] with top-level action or effect.agentTask")
			return
		}
		if !hasEffects {
			c.errf("AU010", fieldPos(f, n, "effects"), p+".effects", "automation effects[] must contain at least one step")
			return
		}
		c.compileAutomationEffects(f, n, p, at)
		c.checkAutomationPurposeBinding(f, n, p, at)
		return
	}
	if hasAction == hasAgentTask {
		c.errf("AU008", posOf(f, n), p, "automation must specify exactly one of action, effect.agentTask, or effects[]")
		return
	}
	if hasAction {
		c.compileAutomationAction(f, n, p, at)
	} else {
		c.compileAutomationAgentTask(f, n, p, at)
	}
	c.checkAutomationPurposeBinding(f, n, p, at)
}

func (c *compiler) compileAutomationTrigger(f string, n *yaml.Node, p string, at *AutomationType, raw rawAutomationTrig) {
	tn := fieldNode(n, "trigger")
	setCount := 0
	if raw.Event != nil {
		setCount++
	}
	if raw.Schedule != nil {
		setCount++
	}
	if raw.ObjectSet != nil {
		setCount++
	}
	if raw.TimeSeries != nil {
		setCount++
	}
	if raw.Geofence != nil {
		setCount++
	}
	if raw.PlatformEvent != nil {
		setCount++
	}
	if setCount != 1 {
		c.errf("AU001", posOf(f, tn), p+".trigger", "trigger must have exactly one of event, schedule, objectSet, timeseries, geofence, or platformEvent")
		return
	}
	switch {
	case raw.Event != nil:
		c.checkKeys(f, fieldNode(tn, "event"), p+".trigger.event", "objectType", "interfaceType", "on", "condition", "sources", "includeInitialSync")
		ev := *raw.Event
		at.Trigger.Event = &ev
		hasObj := strings.TrimSpace(ev.ObjectType) != ""
		hasIf := strings.TrimSpace(ev.InterfaceType) != ""
		if hasObj && hasIf {
			c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.interfaceType", "trigger.event cannot declare both objectType and interfaceType")
		} else if hasIf {
			if _, ok := c.out.InterfaceTypes[ev.InterfaceType]; !ok {
				c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.interfaceType", "unknown interface type %q%s", ev.InterfaceType, didYouMean(ev.InterfaceType, keys(c.out.InterfaceTypes)))
			}
		} else if !hasObj {
			c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.objectType", "trigger.event must declare either objectType or interfaceType")
		} else if _, ok := c.out.ObjectTypes[ev.ObjectType]; !ok {
			c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.objectType", "unknown object type %q%s", ev.ObjectType, didYouMean(ev.ObjectType, keys(c.out.ObjectTypes)))
		}
		if !validEventOn[ev.On] {
			c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.on", "on must be CREATE, MODIFY or DELETE; got %q", ev.On)
		}
		if ev.Sources != nil && len(ev.Sources) == 0 {
			c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.sources", "sources must not be empty; omit it to listen to both ACTION and DATASOURCE")
		}
		for _, src := range ev.Sources {
			if !validEventSources[src] {
				c.errf("AU002", fieldPos(f, tn, "event"), p+".trigger.event.sources", "source must be ACTION or DATASOURCE; got %q", src)
			}
		}
		if openN, closeN := countTemplates(ev.Condition); openN != closeN {
			c.errf("AU005", fieldPos(f, tn, "event"), p+".trigger.event.condition", "unbalanced template braces in condition %q", ev.Condition)
		}
	case raw.Schedule != nil:
		sn := fieldNode(tn, "schedule")
		sp := p + ".trigger.schedule"
		c.checkKeys(f, sn, sp, "cron", "timezone", "objectSet", "executionMode", "maxObjectsPerRun")
		sc := *raw.Schedule
		sc.ExecutionMode = strings.ToUpper(strings.TrimSpace(sc.ExecutionMode))
		at.Trigger.Schedule = &sc
		if !validCron(sc.Cron) {
			c.errf("AU003", fieldPos(f, tn, "schedule"), sp+".cron", "invalid 5-field cron expression %q", sc.Cron)
		}
		if sc.Timezone != "" && !validTimezone(sc.Timezone) {
			c.errf("AU003", fieldPos(f, tn, "schedule"), sp+".timezone", "unknown IANA time zone %q", sc.Timezone)
		}
		if sc.ObjectSet != nil {
			osn := fieldNode(sn, "objectSet")
			osp := sp + ".objectSet"
			c.checkKeys(f, osn, osp, "objectType", "interfaceType", "savedObjectSetId", "where", "condition")
			osRef := *sc.ObjectSet
			osRef.ObjectType = strings.TrimSpace(osRef.ObjectType)
			osRef.InterfaceType = strings.TrimSpace(osRef.InterfaceType)
			osRef.SavedObjectSetID = strings.TrimSpace(osRef.SavedObjectSetID)
			sc.ObjectSet = &osRef
			srcCount := 0
			if osRef.ObjectType != "" {
				srcCount++
			}
			if osRef.InterfaceType != "" {
				srcCount++
			}
			if osRef.SavedObjectSetID != "" {
				srcCount++
			}
			if srcCount != 1 {
				c.errf("AU013", posOf(f, osn), osp, "schedule.objectSet must declare exactly one of objectType, interfaceType, or savedObjectSetId")
			} else if osRef.ObjectType != "" {
				ot := c.out.ObjectTypes[osRef.ObjectType]
				if ot == nil {
					c.errf("AU013", fieldPos(f, osn, "objectType"), osp+".objectType",
						"unknown object type %q%s", osRef.ObjectType, didYouMean(osRef.ObjectType, keys(c.out.ObjectTypes)))
				} else if len(osRef.Where) > 0 {
					if err := validateEventSubFilterMap(ot, osRef.Where); err != nil {
						c.errf("AU013", fieldPos(f, osn, "where"), osp+".where", "invalid schedule.objectSet.where on %s: %v", ot.APIName, err)
					}
				}
			} else if osRef.InterfaceType != "" {
				if _, ok := c.out.InterfaceTypes[osRef.InterfaceType]; !ok {
					c.errf("AU013", fieldPos(f, osn, "interfaceType"), osp+".interfaceType",
						"unknown interface type %q%s", osRef.InterfaceType, didYouMean(osRef.InterfaceType, keys(c.out.InterfaceTypes)))
				}
			} else if !savedObjectSetIDRe.MatchString(osRef.SavedObjectSetID) {
				c.errf("AU013", fieldPos(f, osn, "savedObjectSetId"), osp+".savedObjectSetId",
					"savedObjectSetId %q must match %s", osRef.SavedObjectSetID, savedObjectSetIDRe)
			}
			if openN, closeN := countTemplates(osRef.Condition); openN != closeN {
				c.errf("AU005", fieldPos(f, osn, "condition"), osp+".condition", "unbalanced template braces in condition %q", osRef.Condition)
			}
			if sc.ExecutionMode == "" {
				sc.ExecutionMode = "FOR_EACH_OBJECT"
			} else if !validScheduleExecutionModes[sc.ExecutionMode] {
				c.errf("AU013", fieldPos(f, sn, "executionMode"), sp+".executionMode",
					"schedule executionMode must be ONCE, FOR_EACH_OBJECT, or ATOMIC_BATCH; got %q", raw.Schedule.ExecutionMode)
			}
			if sc.MaxObjectsPerRun < 0 || sc.MaxObjectsPerRun > 1000 {
				c.errf("AU013", fieldPos(f, sn, "maxObjectsPerRun"), sp+".maxObjectsPerRun",
					"schedule maxObjectsPerRun must be between 1 and 1000; got %d", sc.MaxObjectsPerRun)
			}
			if sc.MaxObjectsPerRun == 0 {
				sc.MaxObjectsPerRun = 200
			}
			if sc.ExecutionMode == "ATOMIC_BATCH" && strings.TrimSpace(at.Action.Type) == "" {
				c.errf("AU013", fieldPos(f, sn, "executionMode"), sp+".executionMode",
					"schedule executionMode ATOMIC_BATCH requires a top-level action block")
			}
		} else {
			if sc.ExecutionMode != "" && sc.ExecutionMode != "ONCE" {
				c.errf("AU013", fieldPos(f, sn, "executionMode"), sp+".executionMode",
					"schedule executionMode %q requires schedule.objectSet to be declared", sc.ExecutionMode)
			}
			if sc.MaxObjectsPerRun != 0 {
				c.errf("AU013", fieldPos(f, sn, "maxObjectsPerRun"), sp+".maxObjectsPerRun",
					"schedule maxObjectsPerRun requires schedule.objectSet to be declared")
			}
		}
	case raw.ObjectSet != nil:
		c.checkKeys(f, fieldNode(tn, "objectSet"), p+".trigger.objectSet", "objectType", "interfaceType", "mode", "condition", "thresholdOp", "thresholdValue", "pollIntervalSeconds")
		osTrig := *raw.ObjectSet
		at.Trigger.ObjectSet = &osTrig
		hasObj := strings.TrimSpace(osTrig.ObjectType) != ""
		hasIf := strings.TrimSpace(osTrig.InterfaceType) != ""
		if hasObj && hasIf {
			c.errf("AU006", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.interfaceType", "trigger.objectSet cannot declare both objectType and interfaceType")
		} else if hasIf {
			if _, ok := c.out.InterfaceTypes[osTrig.InterfaceType]; !ok {
				c.errf("AU006", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.interfaceType", "unknown interface type %q%s", osTrig.InterfaceType, didYouMean(osTrig.InterfaceType, keys(c.out.InterfaceTypes)))
			}
		} else if !hasObj {
			c.errf("AU006", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.objectType", "trigger.objectSet must declare either objectType or interfaceType")
		} else if _, ok := c.out.ObjectTypes[osTrig.ObjectType]; !ok {
			c.errf("AU006", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.objectType", "unknown object type %q%s", osTrig.ObjectType, didYouMean(osTrig.ObjectType, keys(c.out.ObjectTypes)))
		}
		if !validObjectSetModes[osTrig.Mode] {
			c.errf("AU006", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.mode", "objectSet.mode must be ADDED, REMOVED, or THRESHOLD; got %q", osTrig.Mode)
		}
		if osTrig.Mode == "THRESHOLD" {
			if !validThresholdOps[osTrig.ThresholdOp] || osTrig.ThresholdValue == nil {
				c.errf("AU006", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.thresholdOp", "THRESHOLD mode requires valid thresholdOp (gt|gte|lt|lte|eq) and thresholdValue")
			}
		}
		if openN, closeN := countTemplates(osTrig.Condition); openN != closeN {
			c.errf("AU005", fieldPos(f, tn, "objectSet"), p+".trigger.objectSet.condition", "unbalanced template braces in condition %q", osTrig.Condition)
		}
	case raw.TimeSeries != nil:
		c.checkKeys(f, fieldNode(tn, "timeseries"), p+".trigger.timeseries", "objectType", "property", "agg", "interval", "windowMinutes", "op", "threshold", "cooldownMinutes")
		tsTrig := *raw.TimeSeries
		if tsTrig.Agg == "" {
			tsTrig.Agg = "avg"
		}
		at.Trigger.TimeSeries = &tsTrig
		ot := c.out.ObjectTypes[tsTrig.ObjectType]
		if ot == nil {
			c.errf("AU007", fieldPos(f, tn, "timeseries"), p+".trigger.timeseries.objectType", "unknown object type %q%s", tsTrig.ObjectType, didYouMean(tsTrig.ObjectType, keys(c.out.ObjectTypes)))
		} else {
			pr := ot.Properties[tsTrig.Property]
			if pr == nil || pr.Type.Base != TTimeSeries {
				c.errf("AU007", fieldPos(f, tn, "timeseries"), p+".trigger.timeseries.property", "property %q on %s must be a declared timeseries property", tsTrig.Property, ot.APIName)
			}
		}
		if !validTimeSeriesAggs[tsTrig.Agg] {
			c.errf("AU007", fieldPos(f, tn, "timeseries"), p+".trigger.timeseries.agg", "invalid timeseries agg %q (must be avg, max, min, or last)", tsTrig.Agg)
		}
		if !validTimeSeriesOps[tsTrig.Op] {
			c.errf("AU007", fieldPos(f, tn, "timeseries"), p+".trigger.timeseries.op", "invalid timeseries op %q (must be gt, gte, lt, or lte)", tsTrig.Op)
		}
	case raw.Geofence != nil:
		gfn := fieldNode(tn, "geofence")
		gp := p + ".trigger.geofence"
		c.checkKeys(f, gfn, gp, "objectType", "geometryProperty", "transition", "zoneObjectType", "zoneGeometryProperty", "zoneWhere", "condition", "bufferMeters", "includeInitialSync")
		gf := *raw.Geofence
		gf.Transition = strings.ToUpper(strings.TrimSpace(gf.Transition))
		at.Trigger.Geofence = &gf

		ot := c.out.ObjectTypes[gf.ObjectType]
		if ot == nil {
			c.errf("AU011", fieldPos(f, gfn, "objectType"), gp+".objectType",
				"unknown object type %q%s", gf.ObjectType, didYouMean(gf.ObjectType, keys(c.out.ObjectTypes)))
		} else if !ot.HasMaterializedTable() {
			c.errf("AU011", fieldPos(f, gfn, "objectType"), gp+".objectType",
				"geofence objectType %q must be a materialized object type", ot.APIName)
		} else {
			pr := ot.Properties[gf.GeometryProperty]
			if pr == nil || (pr.Type.Base != TGeoPoint && pr.Type.Base != TGeoShape) {
				c.errf("AU011", fieldPos(f, gfn, "geometryProperty"), gp+".geometryProperty",
					"property %q on %s must be a declared geopoint or geoshape property", gf.GeometryProperty, ot.APIName)
			}
		}

		if !validGeofenceTransitions[gf.Transition] {
			c.errf("AU011", fieldPos(f, gfn, "transition"), gp+".transition",
				"geofence transition must be ENTER, EXIT, or BOTH; got %q", raw.Geofence.Transition)
		}

		zot := c.out.ObjectTypes[gf.ZoneObjectType]
		if zot == nil {
			c.errf("AU011", fieldPos(f, gfn, "zoneObjectType"), gp+".zoneObjectType",
				"unknown zoneObjectType %q%s", gf.ZoneObjectType, didYouMean(gf.ZoneObjectType, keys(c.out.ObjectTypes)))
		} else if !zot.HasMaterializedTable() {
			c.errf("AU011", fieldPos(f, gfn, "zoneObjectType"), gp+".zoneObjectType",
				"geofence zoneObjectType %q must be a materialized object type", zot.APIName)
		} else {
			zpr := zot.Properties[gf.ZoneGeometryProperty]
			if zpr == nil || zpr.Type.Base != TGeoShape {
				c.errf("AU011", fieldPos(f, gfn, "zoneGeometryProperty"), gp+".zoneGeometryProperty",
					"property %q on %s must be a declared geoshape property", gf.ZoneGeometryProperty, zot.APIName)
			}
			if len(gf.ZoneWhere) > 0 {
				if err := validateEventSubFilterMap(zot, gf.ZoneWhere); err != nil {
					c.errf("AU011", fieldPos(f, gfn, "zoneWhere"), gp+".zoneWhere", "invalid zoneWhere on %s: %v", zot.APIName, err)
				}
			}
		}

		if math.IsNaN(gf.BufferMeters) || math.IsInf(gf.BufferMeters, 0) || gf.BufferMeters < 0 || gf.BufferMeters > 100000 {
			c.errf("AU011", fieldPos(f, gfn, "bufferMeters"), gp+".bufferMeters",
				"geofence bufferMeters must be between 0 and 100000; got %v", gf.BufferMeters)
		}
		if openN, closeN := countTemplates(gf.Condition); openN != closeN {
			c.errf("AU005", fieldPos(f, gfn, "condition"), gp+".condition", "unbalanced template braces in condition %q", gf.Condition)
		}
	case raw.PlatformEvent != nil:
		pen := fieldNode(tn, "platformEvent")
		pep := p + ".trigger.platformEvent"
		c.checkKeys(f, pen, pep, "kinds", "minSeverity", "objectType", "pipeline", "quarantineThreshold", "condition")
		pe := *raw.PlatformEvent
		pe.MinSeverity = strings.ToUpper(strings.TrimSpace(pe.MinSeverity))
		pe.ObjectType = strings.TrimSpace(pe.ObjectType)
		pe.Pipeline = strings.TrimSpace(pe.Pipeline)
		if len(pe.Kinds) == 0 {
			c.errf("AU014", fieldPos(f, pen, "kinds"), pep+".kinds",
				"platformEvent.kinds must declare at least one event kind")
		} else {
			seenKinds := map[string]bool{}
			normKinds := make([]string, 0, len(pe.Kinds))
			for _, rawKind := range pe.Kinds {
				k := strings.ToUpper(strings.TrimSpace(rawKind))
				if !validPlatformEventKinds[k] {
					c.errf("AU014", fieldPos(f, pen, "kinds"), pep+".kinds",
						"invalid platformEvent kind %q (allowed: DATA_HEALTH_VIOLATION, SCHEMA_DRIFT_DETECTED, PIPELINE_FAILED, QUARANTINE_SPIKE, FINOPS_BUDGET_THRESHOLD)", rawKind)
					continue
				}
				if seenKinds[k] {
					c.errf("AU014", fieldPos(f, pen, "kinds"), pep+".kinds",
						"duplicate platformEvent kind %q", k)
					continue
				}
				seenKinds[k] = true
				normKinds = append(normKinds, k)
			}
			pe.Kinds = normKinds
		}
		if pe.MinSeverity != "" && !validPlatformEventSeverities[pe.MinSeverity] {
			c.errf("AU014", fieldPos(f, pen, "minSeverity"), pep+".minSeverity",
				"platformEvent.minSeverity must be INFO, WARNING, WARN, CRITICAL, or BREACH; got %q", raw.PlatformEvent.MinSeverity)
		}
		if pe.ObjectType != "" {
			if _, ok := c.out.ObjectTypes[pe.ObjectType]; !ok {
				c.errf("AU014", fieldPos(f, pen, "objectType"), pep+".objectType",
					"unknown object type %q%s", pe.ObjectType, didYouMean(pe.ObjectType, keys(c.out.ObjectTypes)))
			}
		}
		if pe.QuarantineThreshold < 0 || pe.QuarantineThreshold > 1000000 {
			c.errf("AU014", fieldPos(f, pen, "quarantineThreshold"), pep+".quarantineThreshold",
				"platformEvent.quarantineThreshold must be between 0 and 1000000; got %d", pe.QuarantineThreshold)
		}
		if openN, closeN := countTemplates(pe.Condition); openN != closeN {
			c.errf("AU005", fieldPos(f, pen, "condition"), pep+".condition", "unbalanced template braces in condition %q", pe.Condition)
		}
		at.Trigger.PlatformEvent = &pe
	}
}

func (c *compiler) compileAutomationAction(f string, n *yaml.Node, p string, at *AutomationType) {
	an := fieldNode(n, "action")
	c.checkKeys(f, an, p+".action", "type", "parameters")
	if _, ok := c.out.ActionTypes[at.Action.Type]; !ok {
		if !c.checkImportedKineticRef(fieldPos(f, an, "type"), p+".action.type", "actionType", at.Action.Type) {
			c.errf("AU004", fieldPos(f, an, "type"), p+".action.type", "unknown action type %q%s", at.Action.Type, didYouMean(at.Action.Type, keys(c.out.ActionTypes)))
		}
	}
	for _, name := range keys(at.Action.Parameters) {
		v := at.Action.Parameters[name]
		if openN, closeN := countTemplates(v); openN != closeN {
			c.errf("AU005", fieldPos(f, an, "parameters"), p+".action.parameters."+name, "unbalanced template braces in %q", v)
		}
	}
}

func (c *compiler) compileAutomationAgentTask(f string, n *yaml.Node, p string, at *AutomationType) {
	en := fieldNode(n, "effect")
	c.checkKeys(f, en, p+".effect", "agentTask")
	tn := fieldNode(en, "agentTask")
	c.checkKeys(f, tn, p+".effect.agentTask", "agentType", "prompt", "guardrailMode", "maxTurns", "provider", "model", "saveMemory")
	task := at.Effect.AgentTask
	if strings.TrimSpace(task.AgentType) != "" {
		if _, ok := c.out.AgentTypes[task.AgentType]; !ok {
			c.errf("AU008", fieldPos(f, tn, "agentType"), p+".effect.agentTask.agentType",
				"unknown agentType %q%s", task.AgentType, didYouMean(task.AgentType, keys(c.out.AgentTypes)))
		}
	}
	if strings.TrimSpace(task.Prompt) == "" {
		c.errf("AU008", fieldPos(f, tn, "prompt"), p+".effect.agentTask.prompt", "effect.agentTask.prompt must not be empty")
	}
	if openN, closeN := countTemplates(task.Prompt); openN != closeN {
		c.errf("AU005", fieldPos(f, tn, "prompt"), p+".effect.agentTask.prompt", "unbalanced template braces in prompt %q", task.Prompt)
	}
	gm := strings.ToUpper(strings.TrimSpace(task.GuardrailMode))
	if gm == "" {
		gm = "READ_ONLY"
	}
	if gm != "READ_ONLY" && gm != "APPROVAL_REQUIRED" {
		c.errf("AU008", fieldPos(f, tn, "guardrailMode"), p+".effect.agentTask.guardrailMode", "guardrailMode must be READ_ONLY or APPROVAL_REQUIRED; got %q", task.GuardrailMode)
	}
	task.GuardrailMode = gm
	if task.MaxTurns < 0 || task.MaxTurns > 12 {
		c.errf("AU008", fieldPos(f, tn, "maxTurns"), p+".effect.agentTask.maxTurns", "maxTurns must be between 1 and 12")
	}
	if task.MaxTurns == 0 {
		task.MaxTurns = 5
	}
}

func (c *compiler) compileAutomationRetryPolicy(f string, n *yaml.Node, p string, at *AutomationType) {
	rn := fieldNode(n, "retryPolicy")
	rp := p + ".retryPolicy"
	c.checkKeys(f, rn, rp, "maxAttempts", "initialBackoffSeconds", "maxBackoffSeconds", "backoffMultiplier")
	pol := at.RetryPolicy
	if pol == nil {
		return
	}
	if pol.MaxAttempts == 0 {
		pol.MaxAttempts = 3
	}
	if pol.MaxAttempts < 1 || pol.MaxAttempts > 10 {
		c.errf("AU009", fieldPos(f, rn, "maxAttempts"), rp+".maxAttempts", "retryPolicy.maxAttempts must be between 1 and 10; got %d", pol.MaxAttempts)
	}
	if pol.InitialBackoffSeconds == 0 {
		pol.InitialBackoffSeconds = 5
	}
	if pol.InitialBackoffSeconds < 1 || pol.InitialBackoffSeconds > 3600 {
		c.errf("AU009", fieldPos(f, rn, "initialBackoffSeconds"), rp+".initialBackoffSeconds", "retryPolicy.initialBackoffSeconds must be between 1 and 3600; got %d", pol.InitialBackoffSeconds)
	}
	if pol.MaxBackoffSeconds == 0 {
		pol.MaxBackoffSeconds = 300
		if pol.MaxBackoffSeconds < pol.InitialBackoffSeconds {
			pol.MaxBackoffSeconds = pol.InitialBackoffSeconds
		}
	}
	if pol.MaxBackoffSeconds < pol.InitialBackoffSeconds || pol.MaxBackoffSeconds > 86400 {
		c.errf("AU009", fieldPos(f, rn, "maxBackoffSeconds"), rp+".maxBackoffSeconds", "retryPolicy.maxBackoffSeconds must be between initialBackoffSeconds (%d) and 86400; got %d", pol.InitialBackoffSeconds, pol.MaxBackoffSeconds)
	}
	if pol.BackoffMultiplier == 0 {
		pol.BackoffMultiplier = 2.0
	}
	if pol.BackoffMultiplier < 1.0 || pol.BackoffMultiplier > 10.0 {
		c.errf("AU009", fieldPos(f, rn, "backoffMultiplier"), rp+".backoffMultiplier", "retryPolicy.backoffMultiplier must be between 1.0 and 10.0; got %g", pol.BackoffMultiplier)
	}
}

func (c *compiler) compileAutomationWindows(f string, n *yaml.Node, p string, at *AutomationType) {
	if at.MuteWindowSeconds < 0 || at.MuteWindowSeconds > 86400*7 {
		c.errf("AU010", fieldPos(f, n, "muteWindowSeconds"), p+".muteWindowSeconds", "muteWindowSeconds must be between 0 and 604800; got %d", at.MuteWindowSeconds)
	}
	if at.MuteScope != "" && at.MuteScope != "OBJECT" && at.MuteScope != "AUTOMATION" {
		c.errf("AU010", fieldPos(f, n, "muteScope"), p+".muteScope", "muteScope must be OBJECT or AUTOMATION; got %q", at.MuteScope)
	}
	if at.MuteWindowSeconds > 0 && at.MuteScope == "" {
		if at.Trigger.Schedule != nil {
			at.MuteScope = "AUTOMATION"
		} else {
			at.MuteScope = "OBJECT"
		}
	}
	if at.DigestWindowSeconds < 0 || at.DigestWindowSeconds > 86400*7 {
		c.errf("AU010", fieldPos(f, n, "digestWindowSeconds"), p+".digestWindowSeconds", "digestWindowSeconds must be between 0 and 604800; got %d", at.DigestWindowSeconds)
	}
	if at.DigestNotify != nil {
		dn := fieldNode(n, "digestNotify")
		c.checkKeys(f, dn, p+".digestNotify", "channel", "recipients", "subject", "body")
		c.validateNotifyStep(f, dn, p+".digestNotify", at.DigestNotify)
	}
}

var validEffectNotifyChannels = map[string]bool{
	"":         true,
	"IN_APP":   true,
	"EMAIL":    true,
	"WEBHOOK":  true,
	"FEISHU":   true,
	"DINGTALK": true,
}

func (c *compiler) validateNotifyStep(f string, n *yaml.Node, path string, ns *AutomationNotifyStep) {
	ns.Channel = strings.ToUpper(strings.TrimSpace(ns.Channel))
	if !validEffectNotifyChannels[ns.Channel] {
		c.errf("AU010", fieldPos(f, n, "channel"), path+".channel", "notify channel must be IN_APP, EMAIL, WEBHOOK, FEISHU, or DINGTALK; got %q", ns.Channel)
	}
	if ns.Channel == "" {
		ns.Channel = "IN_APP"
	}
	if strings.TrimSpace(ns.Subject) == "" && strings.TrimSpace(ns.Body) == "" {
		c.errf("AU010", posOf(f, n), path, "notify step must declare a non-empty subject or body")
	}
	if openN, closeN := countTemplates(ns.Subject); openN != closeN {
		c.errf("AU005", fieldPos(f, n, "subject"), path+".subject", "unbalanced template braces in %q", ns.Subject)
	}
	if openN, closeN := countTemplates(ns.Body); openN != closeN {
		c.errf("AU005", fieldPos(f, n, "body"), path+".body", "unbalanced template braces in %q", ns.Body)
	}
}

func (c *compiler) compileAutomationEffects(f string, n *yaml.Node, p string, at *AutomationType) {
	en := fieldNode(n, "effects")
	seenIDs := map[string]bool{}
	for i := range at.Effects {
		step := &at.Effects[i]
		sp := fmt.Sprintf("%s.effects[%d]", p, i)
		var sn *yaml.Node
		if en != nil && en.Kind == yaml.SequenceNode && i < len(en.Content) {
			sn = en.Content[i]
			c.checkKeys(f, sn, sp, "id", "kind", "when", "onError", "functionCall", "action", "notify", "agentTask", "generateDossier")
		}
		if !reMemberName.MatchString(step.ID) {
			c.errf("AU010", fieldPos(f, sn, "id"), sp+".id", "effect step id %q must match %s", step.ID, reMemberName)
		} else if seenIDs[step.ID] {
			c.errf("AU010", fieldPos(f, sn, "id"), sp+".id", "duplicate effect step id %q", step.ID)
		} else {
			seenIDs[step.ID] = true
		}

		onErr := strings.ToUpper(strings.TrimSpace(step.OnError))
		if onErr == "" {
			onErr = "ABORT"
		}
		if onErr != "ABORT" && onErr != "CONTINUE" {
			c.errf("AU010", fieldPos(f, sn, "onError"), sp+".onError", "onError must be ABORT or CONTINUE; got %q", step.OnError)
		}
		step.OnError = onErr

		if strings.TrimSpace(step.When) != "" {
			if openN, closeN := countTemplates(step.When); openN != closeN {
				c.errf("AU005", fieldPos(f, sn, "when"), sp+".when", "unbalanced template braces in when %q", step.When)
			}
			if err := compileAutomationStepWhenCEL(step.When); err != nil {
				c.errf("AU010", fieldPos(f, sn, "when"), sp+".when", "invalid CEL when expression %q: %v", step.When, err)
			}
		}

		switch step.Kind {
		case "functionCall":
			if step.FunctionCall == nil || step.Action != nil || step.Notify != nil || step.AgentTask != nil || step.GenerateDossier != nil {
				c.errf("AU010", posOf(f, sn), sp, "step kind functionCall must declare only functionCall")
				continue
			}
			fnNode := fieldNode(sn, "functionCall")
			c.checkKeys(f, fnNode, sp+".functionCall", "function", "parameters")
			if strings.TrimSpace(step.FunctionCall.Function) == "" {
				c.errf("AU010", fieldPos(f, fnNode, "function"), sp+".functionCall.function", "functionCall.function must not be empty")
			} else if _, ok := c.out.FunctionTypes[step.FunctionCall.Function]; !ok {
				if !c.checkImportedKineticRef(fieldPos(f, fnNode, "function"), sp+".functionCall.function", "functionType", step.FunctionCall.Function) {
					c.errf("AU010", fieldPos(f, fnNode, "function"), sp+".functionCall.function",
						"unknown functionType %q%s", step.FunctionCall.Function, didYouMean(step.FunctionCall.Function, keys(c.out.FunctionTypes)))
				}
			}
			for _, k := range keys(step.FunctionCall.Parameters) {
				v := step.FunctionCall.Parameters[k]
				if openN, closeN := countTemplates(v); openN != closeN {
					c.errf("AU005", fieldPos(f, fnNode, "parameters"), sp+".functionCall.parameters."+k, "unbalanced template braces in %q", v)
				}
			}
		case "action":
			if step.Action == nil || step.FunctionCall != nil || step.Notify != nil || step.AgentTask != nil || step.GenerateDossier != nil {
				c.errf("AU010", posOf(f, sn), sp, "step kind action must declare only action")
				continue
			}
			an := fieldNode(sn, "action")
			c.checkKeys(f, an, sp+".action", "type", "parameters")
			if _, ok := c.out.ActionTypes[step.Action.Type]; !ok {
				if !c.checkImportedKineticRef(fieldPos(f, an, "type"), sp+".action.type", "actionType", step.Action.Type) {
					c.errf("AU010", fieldPos(f, an, "type"), sp+".action.type",
						"unknown action type %q%s", step.Action.Type, didYouMean(step.Action.Type, keys(c.out.ActionTypes)))
				}
			}
			for _, k := range keys(step.Action.Parameters) {
				v := step.Action.Parameters[k]
				if openN, closeN := countTemplates(v); openN != closeN {
					c.errf("AU005", fieldPos(f, an, "parameters"), sp+".action.parameters."+k, "unbalanced template braces in %q", v)
				}
			}
		case "notify":
			if step.Notify == nil || step.FunctionCall != nil || step.Action != nil || step.AgentTask != nil || step.GenerateDossier != nil {
				c.errf("AU010", posOf(f, sn), sp, "step kind notify must declare only notify")
				continue
			}
			nn := fieldNode(sn, "notify")
			c.checkKeys(f, nn, sp+".notify", "channel", "recipients", "subject", "body")
			c.validateNotifyStep(f, nn, sp+".notify", step.Notify)
		case "agentTask":
			if step.AgentTask == nil || step.FunctionCall != nil || step.Action != nil || step.Notify != nil || step.GenerateDossier != nil {
				c.errf("AU010", posOf(f, sn), sp, "step kind agentTask must declare only agentTask")
				continue
			}
			tn := fieldNode(sn, "agentTask")
			c.checkKeys(f, tn, sp+".agentTask", "agentType", "prompt", "guardrailMode", "maxTurns", "provider", "model", "saveMemory")
			task := step.AgentTask
			if strings.TrimSpace(task.AgentType) != "" {
				if _, ok := c.out.AgentTypes[task.AgentType]; !ok {
					c.errf("AU010", fieldPos(f, tn, "agentType"), sp+".agentTask.agentType",
						"unknown agentType %q%s", task.AgentType, didYouMean(task.AgentType, keys(c.out.AgentTypes)))
				}
			}
			if strings.TrimSpace(task.Prompt) == "" {
				c.errf("AU010", fieldPos(f, tn, "prompt"), sp+".agentTask.prompt", "agentTask.prompt must not be empty")
			}
			if openN, closeN := countTemplates(task.Prompt); openN != closeN {
				c.errf("AU005", fieldPos(f, tn, "prompt"), sp+".agentTask.prompt", "unbalanced template braces in prompt %q", task.Prompt)
			}
			gm := strings.ToUpper(strings.TrimSpace(task.GuardrailMode))
			if gm == "" {
				gm = "READ_ONLY"
			}
			if gm != "READ_ONLY" && gm != "APPROVAL_REQUIRED" {
				c.errf("AU010", fieldPos(f, tn, "guardrailMode"), sp+".agentTask.guardrailMode", "guardrailMode must be READ_ONLY or APPROVAL_REQUIRED; got %q", task.GuardrailMode)
			}
			task.GuardrailMode = gm
			if task.MaxTurns < 0 || task.MaxTurns > 12 {
				c.errf("AU010", fieldPos(f, tn, "maxTurns"), sp+".agentTask.maxTurns", "maxTurns must be between 1 and 12")
			}
			if task.MaxTurns == 0 {
				task.MaxTurns = 5
			}
		case "generateDossier":
			if step.GenerateDossier == nil || step.FunctionCall != nil || step.Action != nil || step.Notify != nil || step.AgentTask != nil {
				c.errf("AU010", posOf(f, sn), sp, "step kind generateDossier must declare only generateDossier")
				continue
			}
			dn := fieldNode(sn, "generateDossier")
			c.checkKeys(f, dn, sp+".generateDossier", "reportId", "parameterName", "objectPk", "objectType", "parameters", "justification", "recipients")
			ds := step.GenerateDossier
			if strings.TrimSpace(ds.ReportID) == "" {
				c.errf("AU010", fieldPos(f, dn, "reportId"), sp+".generateDossier.reportId", "generateDossier.reportId must not be empty")
			}
			// Everybody gets a dossier of their own, so there is none without a recipient. The published ontology says who
			// they are; the data of an object may not.
			if n := len(ds.Recipients); n == 0 || n > maxDossierRecipients {
				c.errf("AU010", fieldPos(f, dn, "recipients"), sp+".generateDossier.recipients",
					"generateDossier.recipients must name 1 to %d users, got %d", maxDossierRecipients, n)
			}
			for i, r := range ds.Recipients {
				if strings.TrimSpace(r) == "" || strings.Contains(r, "{{") {
					c.errf("AU010", fieldPos(f, dn, "recipients"), fmt.Sprintf("%s.generateDossier.recipients[%d]", sp, i),
						"generateDossier.recipients takes user names without templates, got %q", r)
				}
			}
			if openN, closeN := countTemplates(ds.ObjectPK); openN != closeN {
				c.errf("AU005", fieldPos(f, dn, "objectPk"), sp+".generateDossier.objectPk", "unbalanced template braces in objectPk %q", ds.ObjectPK)
			}
			if openN, closeN := countTemplates(ds.Justification); openN != closeN {
				c.errf("AU005", fieldPos(f, dn, "justification"), sp+".generateDossier.justification", "unbalanced template braces in justification %q", ds.Justification)
			}
			for _, k := range keys(ds.Parameters) {
				v := ds.Parameters[k]
				if openN, closeN := countTemplates(v); openN != closeN {
					c.errf("AU005", fieldPos(f, dn, "parameters"), sp+".generateDossier.parameters."+k, "unbalanced template braces in %q", v)
				}
			}
		default:
			c.errf("AU010", fieldPos(f, sn, "kind"), sp+".kind", "effect step kind must be functionCall, action, notify, agentTask, or generateDossier; got %q", step.Kind)
		}
	}
}
