// Package spec: compile_automation.go compiles automationType/automationTypes blocks (Spec 7.2's
// Automate): event- or schedule-triggered rules that invoke an action without a human or agent.
package spec

import (
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// rawAutomationType is the YAML shape of an `automationType`/`automationTypes` block.
type rawAutomationType struct {
	APIName     string                 `yaml:"apiName"`
	DisplayName string                 `yaml:"displayName"`
	Description string                 `yaml:"description"`
	I18n        I18nMap                `yaml:"i18n"`
	Enabled     *bool                  `yaml:"enabled"` // nil means true: an automation is on unless turned off
	Trigger     rawAutomationTrig      `yaml:"trigger"`
	Action      *AutomationAction      `yaml:"action"`
	Effect      *AutomationEffect      `yaml:"effect"`
	RetryPolicy *AutomationRetryPolicy `yaml:"retryPolicy"`
}

// rawAutomationTrig mirrors AutomationTrigger but as pointers, so YAML decoding leaves whichever
// of event/schedule was not written as a true nil (not a zero-valued struct), for the AU001
// exactly-one check.
type rawAutomationTrig struct {
	Event      *AutomationEvent             `yaml:"event"`
	Schedule   *AutomationSchedule          `yaml:"schedule"`
	ObjectSet  *AutomationObjectSetTrigger  `yaml:"objectSet"`
	TimeSeries *AutomationTimeSeriesTrigger `yaml:"timeseries"`
}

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
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "enabled", "trigger", "action", "effect", "retryPolicy")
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
	at := &AutomationType{APIName: r.APIName, DisplayName: r.DisplayName, Description: r.Description, I18n: r.I18n,
		Enabled: enabled, Action: act, Effect: r.Effect, RetryPolicy: r.RetryPolicy, Pos: posOf(f, n)}
	if at.DisplayName == "" {
		at.DisplayName = r.APIName
	}
	c.out.Automations[r.APIName] = at

	c.compileAutomationTrigger(f, n, p, at, r.Trigger)
	if r.RetryPolicy != nil {
		c.compileAutomationRetryPolicy(f, n, p, at)
	}
	hasAction := r.Action != nil && strings.TrimSpace(r.Action.Type) != ""
	hasAgentTask := r.Effect != nil && r.Effect.AgentTask != nil
	if hasAction == hasAgentTask {
		c.errf("AU008", posOf(f, n), p, "automation must specify exactly one of action or effect.agentTask")
		return
	}
	if hasAction {
		c.compileAutomationAction(f, n, p, at)
	} else {
		c.compileAutomationAgentTask(f, n, p, at)
	}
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
	if setCount != 1 {
		c.errf("AU001", posOf(f, tn), p+".trigger", "trigger must have exactly one of event, schedule, objectSet, or timeseries")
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
		c.checkKeys(f, fieldNode(tn, "schedule"), p+".trigger.schedule", "cron", "timezone")
		sc := *raw.Schedule
		at.Trigger.Schedule = &sc
		if !validCron(sc.Cron) {
			c.errf("AU003", fieldPos(f, tn, "schedule"), p+".trigger.schedule.cron", "invalid 5-field cron expression %q", sc.Cron)
		}
		if sc.Timezone != "" && !validTimezone(sc.Timezone) {
			c.errf("AU003", fieldPos(f, tn, "schedule"), p+".trigger.schedule.timezone", "unknown IANA time zone %q", sc.Timezone)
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
	}
}

func (c *compiler) compileAutomationAction(f string, n *yaml.Node, p string, at *AutomationType) {
	an := fieldNode(n, "action")
	c.checkKeys(f, an, p+".action", "type", "parameters")
	if _, ok := c.out.ActionTypes[at.Action.Type]; !ok {
		c.errf("AU004", fieldPos(f, an, "type"), p+".action.type", "unknown action type %q%s", at.Action.Type, didYouMean(at.Action.Type, keys(c.out.ActionTypes)))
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
