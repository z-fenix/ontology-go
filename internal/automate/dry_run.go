package automate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

const (
	// maxDryRunMatches is how many of the matching objects a dry run lists.
	maxDryRunMatches = 25
	// A dry run that evaluates objects one by one takes maxDryRunScan of them, divided among the object types, but at
	// least minDryRunScan of each.
	maxDryRunScan = 100
	minDryRunScan = 10
	// To list the matches of a type that the database counted, a dry run looks at pages of them until it has enough that
	// the caller may view, or has seen maxDryRunViews.
	dryRunViewPage = 100
	maxDryRunViews = 1000
)

// ObjectViewer tells what the person who tries an automation out may see of the objects.
type ObjectViewer interface {
	// ViewObjects returns, by primary key, those of the objects that the person may view.
	ViewObjects(ctx context.Context, objectType string, pks []string) (map[string]ObjectView, error)
}

// HistoryViewer tells in addition what the person may see of the state that an object had before a change.
type HistoryViewer interface {
	ObjectViewer
	// RedactedInState names the properties of an earlier state that the person may not read because of what the object
	// was like then: a Restricted View or a masking policy decides by the values of the object. ViewObjects knows what
	// they may not read whatever the values are.
	RedactedInState(objectType string, state map[string]any) ([]string, error)
}

// ObjectView is an object as a person may see it. The properties in Redacted have no value.
type ObjectView struct {
	Properties map[string]any
	Redacted   []string
}

// DryRunMatch describes one object or schedule tick that would run the automation.
type DryRunMatch struct {
	ObjectType string `json:"objectType,omitempty"`
	PK         string `json:"pk,omitempty"`
	// MetricValue is missing when the caller may not read the time series.
	MetricValue    *float64       `json:"metricValue,omitempty"`
	RenderedParams map[string]any `json:"renderedParams,omitempty"`
	// RedactedParams names the parameters that are null because they use a property that the caller may not read.
	RedactedParams []string `json:"redactedParams,omitempty"`
	Note           string   `json:"note,omitempty"`
}

// DryRunObjectType counts the objects of one type. The counts do not depend on what the caller may view.
type DryRunObjectType struct {
	ObjectType     string `json:"objectType"`
	EvaluatedCount int    `json:"evaluatedCount"`
	MatchedCount   int    `json:"matchedCount"`
	// HiddenCount is how many of the matches were found to be objects that the caller may not view.
	HiddenCount int `json:"hiddenCount"`
	// Partial: there are more objects than were evaluated.
	Partial bool `json:"partial"`
}

// DryRunResult summarizes simulating an AutomationType without executing any side effects.
type DryRunResult struct {
	Ontology       string `json:"ontology"`
	AutomationName string `json:"automationName"`
	TriggerKind    string `json:"triggerKind"`
	InterfaceType  string `json:"interfaceType,omitempty"`
	ActionType     string `json:"actionType"`
	EvaluationMode string `json:"evaluationMode,omitempty"` // SQL_AGGREGATE | CEL_SCAN
	EvaluatedCount int    `json:"evaluatedCount"`
	MatchedCount   int    `json:"matchedCount"`
	HiddenCount    int    `json:"hiddenCount"`
	// UnlistedCount is how many matches are neither in Matches nor in HiddenCount, because Matches is limited.
	UnlistedCount int  `json:"unlistedCount"`
	Partial       bool `json:"partial"`
	WouldTrigger  bool `json:"wouldTrigger"`
	// ObjectTypes are the object types that can trigger the automation; ExcludedObjectTypes are the others it covers.
	ObjectTypes         []*DryRunObjectType  `json:"objectTypes"`
	ExcludedObjectTypes []ExcludedObjectType `json:"excludedObjectTypes"`
	// Matches lists matching objects that the caller may view, with at least one of every type that has any.
	Matches       []DryRunMatch `json:"matches"`
	Summary       string        `json:"summary"`
	NextFireTimes []time.Time   `json:"nextFireTimes,omitempty"`
}

// dryRun collects what a simulation finds.
type dryRun struct {
	ont       *spec.CompiledOntology
	at        *spec.AutomationType
	objects   *objstore.Store
	viewer    ObjectViewer
	res       *DryRunResult
	zoneViews map[string]ObjectView
	// visible holds, for each of res.ObjectTypes, the matches that the caller may view.
	visible [][]DryRunMatch
}

// dryRunBatch is what a dry run evaluates of one object type.
type dryRunBatch struct {
	objectType string
	objects    []*objstore.Object
	partial    bool
}

// dryRunMember is an object that meets the condition of the trigger.
type dryRunMember struct {
	object     *objstore.Object
	metric     float64 // of a time series trigger
	zoneKey    string
	zoneObj    *objstore.Object
	transition string
}

// DryRun simulates at without side effects. It evaluates the objects as the automation does, whoever asks, and lists
// what viewer allows. The size of an object set is counted in the database if its condition can be translated.
func DryRun(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, objects *objstore.Store, series SeriesReader, viewer ObjectViewer) (*DryRunResult, error) {
	d := newDryRun(ont, at, viewer)
	d.objects = objects
	if at.Trigger.Schedule != nil {
		return d.schedule(ctx)
	}
	if at.Trigger.PlatformEvent != nil {
		pe := at.Trigger.PlatformEvent
		d.res.EvaluatedCount = 0
		d.res.MatchedCount = 0
		d.res.WouldTrigger = at.Enabled
		d.res.Summary = fmt.Sprintf("Platform event trigger active for kinds %v (minSeverity=%s)", pe.Kinds, pe.MinSeverity)
		return d.res, nil
	}
	types := TriggerObjectTypesOf(ont, at)
	d.res.ExcludedObjectTypes = types.Excluded
	if len(types.Participating) == 0 {
		d.res.Summary = fmt.Sprintf("Objects of %s are not stored here, so they cannot trigger the automation", SubjectLabel(at))
		return d.res, nil
	}
	if tr := at.Trigger.ObjectSet; tr != nil && tr.Mode == "THRESHOLD" {
		if wheres, ok := conditionWheres(ont, types.Participating, tr.Condition); ok {
			return d.count(ctx, objects, types.Participating, wheres)
		}
	}
	limit := max(maxDryRunScan/len(types.Participating), minDryRunScan)
	batches := make([]dryRunBatch, 0, len(types.Participating))
	for _, typ := range types.Participating {
		objs, more, err := objects.Search(ctx, ont, typ, objstore.SearchQuery{Limit: limit})
		if err != nil {
			return nil, err
		}
		batches = append(batches, dryRunBatch{objectType: typ, objects: objs, partial: more})
	}
	return d.scan(ctx, batches, series)
}

func newDryRun(ont *spec.CompiledOntology, at *spec.AutomationType, viewer ObjectViewer) *dryRun {
	action := at.Action.Type
	if action == "" && len(at.Effects) > 0 {
		action = fmt.Sprintf("effects[%d]", len(at.Effects))
	} else if action == "" && at.Effect != nil && at.Effect.AgentTask != nil {
		action = "agentTask:" + at.Effect.AgentTask.GuardrailMode
	}
	_, interfaceType := triggerSubject(at)
	return &dryRun{ont: ont, at: at, viewer: viewer, res: &DryRunResult{
		Ontology:            ont.APIName,
		AutomationName:      at.APIName,
		TriggerKind:         TriggerKindOf(at),
		InterfaceType:       interfaceType,
		ActionType:          action,
		ObjectTypes:         []*DryRunObjectType{},
		ExcludedObjectTypes: []ExcludedObjectType{},
		Matches:             []DryRunMatch{},
	}}
}

func dryRunFailed(err error) error { return apperr.BadRequest("DRY_RUN_FAILED", "%v", err) }

func (d *dryRun) schedule(ctx context.Context) (*DryRunResult, error) {
	tr := d.at.Trigger.Schedule
	sched, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(tr.Cron)
	if err != nil {
		return nil, dryRunFailed(err)
	}
	loc := time.UTC
	if tr.Timezone != "" {
		if l, lerr := time.LoadLocation(tr.Timezone); lerr == nil {
			loc = l
		}
	}
	cur := time.Now().In(loc)
	for range 3 {
		cur = sched.Next(cur)
		d.res.NextFireTimes = append(d.res.NextFireTimes, cur.UTC())
	}
	next := d.res.NextFireTimes[0].Format(time.RFC3339)
	if tr.ObjectSet != nil && d.objects != nil {
		objs, rerr := resolveScheduledObjects(ctx, d.objects.Pool(), d.objects, d.ont, d.at)
		if rerr != nil {
			return nil, dryRunFailed(rerr)
		}
		d.res.EvaluatedCount = len(objs)
		d.res.MatchedCount = len(objs)
		d.res.WouldTrigger = d.at.Enabled && len(objs) > 0
		for _, o := range objs {
			if len(d.res.Matches) >= maxDryRunMatches {
				break
			}
			vars := scheduleVars(time.Now())
			for k, v := range eventVars(Event{ObjectType: o.Ref.Type, PK: o.Ref.PK, Op: "SCHEDULE", Object: o.Props}) {
				vars[k] = v
			}
			params, _ := renderParams(d.at.Action.Parameters, vars)
			d.res.Matches = append(d.res.Matches, DryRunMatch{
				ObjectType:     o.Ref.Type,
				PK:             o.Ref.PK,
				RenderedParams: params,
				Note:           fmt.Sprintf("Scheduled %s sweep next fire at %s", tr.ExecutionMode, next),
			})
		}
		d.res.Summary = fmt.Sprintf("Scheduled %s ObjectSet sweep (%q) matched %d objects; next trigger at %s",
			tr.ExecutionMode, tr.Cron, len(objs), next)
		return d.res, nil
	}
	params, _ := renderParams(d.at.Action.Parameters, scheduleVars(time.Now()))
	d.res.EvaluatedCount, d.res.MatchedCount = 1, 1
	d.res.WouldTrigger = d.at.Enabled
	d.res.Matches = append(d.res.Matches, DryRunMatch{RenderedParams: params, Note: fmt.Sprintf("Cron %q next fire at %s", tr.Cron, next)})
	d.res.Summary = fmt.Sprintf("Schedule %q active; next trigger at %s", tr.Cron, next)
	return d.res, nil
}

// count has the database evaluate a THRESHOLD trigger, and reads matching objects only to list them.
func (d *dryRun) count(ctx context.Context, objects *objstore.Store, types []string, wheres map[string]*objstore.Where) (*DryRunResult, error) {
	d.res.EvaluationMode = EvalModeSQLAggregate
	size := func(typ string, where *objstore.Where) (int, error) {
		rows, _, err := objects.Aggregate(ctx, d.ont, typ, objstore.AggQuery{Where: where, Metrics: []objstore.Metric{{Op: "count", Name: "n"}}})
		return extractAggCount(rows), err
	}
	for _, typ := range types {
		matched, err := size(typ, wheres[typ])
		if err != nil {
			return nil, err
		}
		evaluated, err := size(typ, nil)
		if err != nil {
			return nil, err
		}
		i := d.addType(typ, max(evaluated, matched), matched, false)
		var after *objstore.Position
		for viewed := 0; matched > 0 && viewed < maxDryRunViews && len(d.visible[i]) < maxDryRunMatches; {
			page, more, err := objects.Search(ctx, d.ont, typ, objstore.SearchQuery{Where: wheres[typ], After: after, Limit: dryRunViewPage})
			if err != nil {
				return nil, err
			}
			members := make([]dryRunMember, len(page))
			for j, obj := range page {
				members[j].object = obj
			}
			if err := d.view(ctx, i, members); err != nil {
				return nil, err
			}
			if !more {
				break
			}
			viewed += len(page)
			after = page[len(page)-1].Position
		}
	}
	d.list()
	tr := d.at.Trigger.ObjectSet
	if tr.ThresholdValue != nil {
		d.res.WouldTrigger = CompareThreshold(float64(d.res.MatchedCount), tr.ThresholdOp, float64(*tr.ThresholdValue))
		d.res.Summary = fmt.Sprintf("SQL COUNT(*) ObjectSet size %d (threshold %s %d) -> trigger=%v",
			d.res.MatchedCount, tr.ThresholdOp, *tr.ThresholdValue, d.res.WouldTrigger)
	}
	return d.res, nil
}

// scan evaluates the objects of batches one by one.
func (d *dryRun) scan(ctx context.Context, batches []dryRunBatch, series SeriesReader) (*DryRunResult, error) {
	cc, err := newConditionCache()
	if err != nil {
		return nil, err
	}
	var zones []geofenceZone
	if gf := d.at.Trigger.Geofence; gf != nil {
		zones, err = loadActiveGeofenceZones(ctx, d.objects, d.ont, gf)
		if err != nil {
			return nil, dryRunFailed(err)
		}
		if len(zones) > 0 && d.viewer != nil {
			zpks := make([]string, len(zones))
			for i, z := range zones {
				zpks[i] = z.obj.Ref.PK
			}
			zv, zerr := d.viewer.ViewObjects(ctx, gf.ZoneObjectType, zpks)
			if zerr != nil {
				return nil, zerr
			}
			d.zoneViews = zv
		}
	}
	var set setEvaluation
	unread, unreadErr := 0, error(nil)
	matches := func(typ string, obj *objstore.Object) (m dryRunMember, ok bool, err error) {
		m.object = obj
		switch tr := d.at.Trigger; {
		case tr.Event != nil:
			ok, err = cc.evalEvent(d.at.APIName, tr.Event.Condition,
				Event{ObjectType: typ, PK: obj.Ref.PK, Op: tr.Event.On, Source: objstore.OutboxSourceAction, Object: obj.Props})
			if err != nil {
				err = dryRunFailed(err)
			}
		case tr.ObjectSet != nil:
			ok = set.add(cc, d.at, obj.Props)
		case tr.TimeSeries != nil:
			value, has, readErr := series.metric(ctx, d.ont, obj, tr.TimeSeries)
			if readErr != nil {
				unread++
				unreadErr = readErr
			}
			ok = readErr == nil && has && CompareThreshold(value, tr.TimeSeries.Op, tr.TimeSeries.Threshold)
			m.metric = value
		case tr.Geofence != nil:
			gf := tr.Geofence
			if strings.TrimSpace(gf.Condition) != "" {
				condOK, cerr := cc.evalEvent(d.at.APIName, gf.Condition,
					Event{ObjectType: typ, PK: obj.Ref.PK, Op: "MODIFY", Source: objstore.OutboxSourceAction, Object: obj.Props})
				if cerr != nil {
					return m, false, dryRunFailed(cerr)
				}
				if !condOK {
					return m, false, nil
				}
			}
			sh := parseTrackedGeoShape(d.ont, typ, gf.GeometryProperty, obj.Props)
			if sh == nil {
				return m, false, nil
			}
			var insideZone *geofenceZone
			for i := range zones {
				if EvalGeofenceHysteresis(zones[i].shape, sh, false, gf.BufferMeters) {
					insideZone = &zones[i]
					break
				}
			}
			if gf.Transition == "EXIT" {
				if insideZone == nil && len(zones) > 0 {
					ok = true
					m.transition = "EXIT"
					m.zoneKey = zones[0].obj.Ref.PK
					m.zoneObj = zones[0].obj
				}
			} else if insideZone != nil {
				ok = true
				m.transition = "ENTER"
				m.zoneKey = insideZone.obj.Ref.PK
				m.zoneObj = insideZone.obj
			}
		default:
			err = errors.New("unsupported trigger kind")
		}
		return m, ok, err
	}
	members := make([][]dryRunMember, len(batches))
	for i, b := range batches {
		for _, obj := range b.objects {
			m, ok, err := matches(b.objectType, obj)
			if err != nil {
				return nil, err
			}
			if ok {
				members[i] = append(members[i], m)
			}
		}
	}
	if err := set.check(); err != nil {
		return nil, dryRunFailed(err)
	}
	for i, b := range batches {
		if err := d.view(ctx, d.addType(b.objectType, len(b.objects), len(members[i]), b.partial), members[i]); err != nil {
			return nil, err
		}
	}
	d.list()

	res := d.res
	res.WouldTrigger = res.MatchedCount > 0
	switch tr := d.at.Trigger; {
	case tr.Event != nil:
		res.Summary = fmt.Sprintf("Matched %d / %d %s objects against event condition", res.MatchedCount, res.EvaluatedCount, SubjectLabel(d.at))
	case tr.ObjectSet != nil:
		res.EvaluationMode = EvalModeCELScan
		if tr.ObjectSet.Mode == "THRESHOLD" && tr.ObjectSet.ThresholdValue != nil {
			res.WouldTrigger = set.reached(tr.ObjectSet)
			res.Summary = fmt.Sprintf("ObjectSet size %d (threshold %s %d) -> trigger=%v",
				res.MatchedCount, tr.ObjectSet.ThresholdOp, *tr.ObjectSet.ThresholdValue, res.WouldTrigger)
		} else {
			res.Summary = fmt.Sprintf("ObjectSet (%s) contains %d / %d matching %s objects",
				tr.ObjectSet.Mode, res.MatchedCount, res.EvaluatedCount, SubjectLabel(d.at))
		}
	case tr.TimeSeries != nil:
		res.Summary = fmt.Sprintf("Evaluated %d %s series; %d breached %s(%s) %s %.2f", res.EvaluatedCount, tr.TimeSeries.ObjectType,
			res.MatchedCount, tr.TimeSeries.Agg, tr.TimeSeries.Property, tr.TimeSeries.Op, tr.TimeSeries.Threshold)
		if unread > 0 {
			var failed *url.Error
			if errors.As(unreadErr, &failed) {
				unreadErr = failed.Err // its URL names the series, and the caller may not be allowed to view the object
			}
			res.Summary += fmt.Sprintf("; %d could not be read: %v", unread, unreadErr)
		}
	case tr.Geofence != nil:
		res.EvaluationMode = "SPATIAL_GEOFENCE"
		res.Summary = fmt.Sprintf("Evaluated %d %s objects against %d %s geofence zones (%s, buffer=%.0fm); %d matched",
			res.EvaluatedCount, tr.Geofence.ObjectType, len(zones), tr.Geofence.ZoneObjectType,
			tr.Geofence.Transition, tr.Geofence.BufferMeters, res.MatchedCount)
	}
	return res, nil
}

// addType adds the counts of one object type and returns its place in res.ObjectTypes.
func (d *dryRun) addType(typ string, evaluated, matched int, partial bool) int {
	d.res.ObjectTypes = append(d.res.ObjectTypes, &DryRunObjectType{ObjectType: typ, EvaluatedCount: evaluated, MatchedCount: matched, Partial: partial})
	d.visible = append(d.visible, nil)
	d.res.EvaluatedCount += evaluated
	d.res.MatchedCount += matched
	d.res.Partial = d.res.Partial || partial
	return len(d.visible) - 1
}

// view sorts members, matching objects of the type at i, into those that the caller may view and those to count only.
func (d *dryRun) view(ctx context.Context, i int, members []dryRunMember) error {
	if len(members) == 0 {
		return nil
	}
	typ := d.res.ObjectTypes[i]
	pks := make([]string, len(members))
	for j, m := range members {
		pks[j] = m.object.Ref.PK
	}
	views, err := d.viewer.ViewObjects(ctx, typ.ObjectType, pks)
	if err != nil {
		return err
	}
	for _, m := range members {
		if v, ok := views[m.object.Ref.PK]; ok {
			d.visible[i] = append(d.visible[i], d.describe(typ.ObjectType, m, v))
		} else {
			typ.HiddenCount++
			d.res.HiddenCount++
		}
	}
	return nil
}

// list fills res.Matches from the types in turn, so that one with many matches leaves room for the others.
func (d *dryRun) list() {
	take := make([]int, len(d.visible))
	for left, more := maxDryRunMatches, true; more; {
		more = false
		for i, matches := range d.visible {
			if left > 0 && take[i] < len(matches) {
				take[i]++
				left--
				more = true
			}
		}
	}
	for i, matches := range d.visible {
		d.res.Matches = append(d.res.Matches, matches[:take[i]]...)
	}
	d.res.UnlistedCount = max(d.res.MatchedCount-d.res.HiddenCount-len(d.res.Matches), 0)
}

// describe shows what the automation would do for m, as far as the caller may know: v is what they may see of the object.
func (d *dryRun) describe(typ string, m dryRunMember, v ObjectView) DryRunMatch {
	out := DryRunMatch{ObjectType: typ, PK: m.object.Ref.PK}
	ot := d.ont.ObjectTypes[typ]
	redacted := map[string]bool{}
	for _, name := range v.Redacted {
		redacted[name] = true
	}
	// The automation gets the stored values, so they are shown the way that it renders them. A derived property may sum
	// up objects that are hidden from the caller, who gets the value made for them instead.
	props := maps.Clone(m.object.Props)
	for name := range props {
		seen, has := v.Properties[name]
		if !has {
			redacted[name] = true
		}
		if redacted[name] {
			props[name] = nil
		} else if ot != nil && ot.Properties[name].IsDerived() {
			props[name] = seen
		}
	}

	on := "MODIFY"
	switch tr := d.at.Trigger; {
	case tr.Event != nil:
		on = tr.Event.On
	case tr.ObjectSet != nil:
		out.Note = "ObjectSet member (" + tr.ObjectSet.Mode + ")"
		if d.res.EvaluationMode == EvalModeSQLAggregate {
			out.Note = "ObjectSet member (THRESHOLD/SQL_AGGREGATE)"
		}
	}
	vars := eventVars(Event{ObjectType: typ, PK: out.PK, Op: on, Object: props})
	metricRedacted := false
	zoneRedacted := false
	zoneRedactedProps := map[string]bool{}
	if tr := d.at.Trigger.TimeSeries; tr != nil {
		if metricRedacted = redacted[tr.Property]; metricRedacted {
			out.Note = fmt.Sprintf("%s(%s) %s %.2f", tr.Agg, tr.Property, tr.Op, tr.Threshold)
		} else {
			vars["metricValue"] = m.metric
			shown := math.Round(m.metric*100) / 100
			out.MetricValue = &shown
			out.Note = fmt.Sprintf("%s(%s)=%.2f %s %.2f", tr.Agg, tr.Property, shown, tr.Op, tr.Threshold)
		}
	}
	if gf := d.at.Trigger.Geofence; gf != nil {
		vars["transition"] = m.transition
		vars["zoneObjectType"] = gf.ZoneObjectType
		geoRedacted := redacted[gf.GeometryProperty]
		zv, zoneVisible := d.zoneViews[m.zoneKey]
		if geoRedacted || !zoneVisible {
			zoneRedacted = true
			out.Note = fmt.Sprintf("Geofence %s (%s)", m.transition, gf.ZoneObjectType)
		} else {
			vars["zoneKey"] = m.zoneKey
			vars["zonePk"] = m.zoneKey
			zProps := map[string]any{}
			for _, rp := range zv.Redacted {
				zoneRedactedProps[rp] = true
			}
			if m.zoneObj != nil {
				for k := range m.zoneObj.Props {
					if seen, has := zv.Properties[k]; has && !zoneRedactedProps[k] {
						zProps[k] = seen
					} else {
						zoneRedactedProps[k] = true
						zProps[k] = nil
					}
				}
			}
			vars["zone"] = zProps
			out.Note = fmt.Sprintf("Geofence %s %s/%s", m.transition, gf.ZoneObjectType, m.zoneKey)
		}
	}

	templates := map[string]string{}
	kept := unreadable{object: redacted, metric: metricRedacted, zone: zoneRedacted, zoneProps: zoneRedactedProps}
	for name, tmpl := range d.at.Action.Parameters {
		if kept.usedBy(tmpl) {
			out.RedactedParams = append(out.RedactedParams, name)
		} else {
			templates[name] = tmpl
		}
	}
	slices.Sort(out.RedactedParams)
	out.RenderedParams, _ = renderParams(templates, vars)
	bindPolymorphicActionParams(d.ont, d.at, typ, out.PK, out.RenderedParams)
	if out.RenderedParams == nil && len(out.RedactedParams) > 0 {
		out.RenderedParams = map[string]any{}
	}
	for _, name := range out.RedactedParams {
		out.RenderedParams[name] = nil
	}
	return out
}

// unreadable names what the caller may not read of the values that a template can use.
type unreadable struct {
	object, previous map[string]bool // properties of the object, and of its state before the event
	metric           bool
	zone             bool // which zone it is
	zoneProps        map[string]bool
}

// usedBy reports whether tmpl reads a value that the caller may not read, by itself or as part of a whole object.
func (u unreadable) usedBy(tmpl string) bool {
	uses := func(props map[string]bool, path []string) bool {
		if len(path) == 1 {
			return len(props) > 0
		}
		return props[path[1]]
	}
	for _, m := range templateRe.FindAllStringSubmatch(tmpl, -1) {
		hidden := false
		switch path := strings.Split(m[1], "."); path[0] {
		case "object":
			hidden = uses(u.object, path)
		case "previous":
			hidden = uses(u.previous, path)
		case "metricValue":
			hidden = u.metric
		case "zoneKey", "zonePk":
			hidden = u.zone
		case "zone":
			hidden = u.zone || uses(u.zoneProps, path)
		}
		if hidden {
			return true
		}
	}
	return false
}
