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
	APIName     string            `yaml:"apiName"`
	DisplayName string            `yaml:"displayName"`
	Description string            `yaml:"description"`
	I18n        I18nMap           `yaml:"i18n"`
	Enabled     *bool             `yaml:"enabled"` // nil means true: an automation is on unless turned off
	Trigger     rawAutomationTrig `yaml:"trigger"`
	Action      AutomationAction  `yaml:"action"`
}

// rawAutomationTrig mirrors AutomationTrigger but as pointers, so YAML decoding leaves whichever
// of event/schedule was not written as a true nil (not a zero-valued struct), for the AU001
// exactly-one check.
type rawAutomationTrig struct {
	Event    *AutomationEvent    `yaml:"event"`
	Schedule *AutomationSchedule `yaml:"schedule"`
}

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
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "enabled", "trigger", "action")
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
	at := &AutomationType{APIName: r.APIName, DisplayName: r.DisplayName, Description: r.Description, I18n: r.I18n,
		Enabled: enabled, Action: r.Action, Pos: posOf(f, n)}
	if at.DisplayName == "" {
		at.DisplayName = r.APIName
	}
	c.out.Automations[r.APIName] = at

	c.compileAutomationTrigger(f, n, p, at, r.Trigger)
	c.compileAutomationAction(f, n, p, at)
}

func (c *compiler) compileAutomationTrigger(f string, n *yaml.Node, p string, at *AutomationType, raw rawAutomationTrig) {
	tn := fieldNode(n, "trigger")
	switch {
	case raw.Event != nil && raw.Schedule != nil:
		c.errf("AU001", fieldPos(f, tn, "event"), p+".trigger", "trigger must have exactly one of event or schedule, not both")
	case raw.Event == nil && raw.Schedule == nil:
		c.errf("AU001", posOf(f, tn), p+".trigger", "trigger must have exactly one of event or schedule")
	case raw.Event != nil:
		c.checkKeys(f, fieldNode(tn, "event"), p+".trigger.event", "objectType", "on", "condition", "sources", "includeInitialSync")
		ev := *raw.Event
		at.Trigger.Event = &ev
		if _, ok := c.out.ObjectTypes[ev.ObjectType]; !ok {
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
