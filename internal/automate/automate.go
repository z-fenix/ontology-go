// Package automate runs AutomationType rules (Spec 7.2's Automate): event-triggered ones poll
// edits.outbox for matching object edits, schedule-triggered ones fire on a cron schedule. Both
// kinds render the target action's parameters and invoke it through Applier as a SERVICE actor.
package automate

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/cel-go/cel"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/spec"
)

// Applier runs one action invocation (implemented by *action.Engine; a fake in tests).
type Applier interface {
	Apply(ctx context.Context, req action.ApplyRequest) (*action.ApplyResult, error)
}

// OntologySource resolves the active compiled ontology (same shape action.Engine already needs).
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
}

// Event is one edits.outbox row translated into automation-matching shape.
type Event struct {
	ObjectType string
	PK         string
	Op         string // CREATE | MODIFY | DELETE (object_edit.op, upper-cased)
	Object     map[string]any
}

// conditionCache compiles each automation's CEL condition once and reuses the program.
type conditionCache struct {
	env  *cel.Env
	cols map[string]cel.Program // automation apiName -> compiled condition
}

func newConditionCache() (*conditionCache, error) {
	env, err := cel.NewEnv(cel.Variable("object", cel.MapType(cel.StringType, cel.DynType)))
	if err != nil {
		return nil, fmt.Errorf("build automation CEL env: %w", err)
	}
	return &conditionCache{env: env, cols: map[string]cel.Program{}}, nil
}

func (cc *conditionCache) eval(automationName, expr string, object map[string]any) (bool, error) {
	if expr == "" {
		return true, nil
	}
	prg, ok := cc.cols[automationName]
	if !ok {
		ast, iss := cc.env.Compile(expr)
		if iss != nil && iss.Err() != nil {
			return false, fmt.Errorf("automation %s: condition %q does not compile: %w", automationName, expr, iss.Err())
		}
		p, err := cc.env.Program(ast)
		if err != nil {
			return false, fmt.Errorf("automation %s: condition %q: %w", automationName, expr, err)
		}
		prg = p
		cc.cols[automationName] = prg
	}
	out, _, err := prg.Eval(map[string]any{"object": object})
	if err != nil {
		return false, fmt.Errorf("automation %s: evaluating condition: %w", automationName, err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("automation %s: condition did not evaluate to bool", automationName)
	}
	return b, nil
}

// matchesEvent reports whether at's event trigger fires for ev (object type and op match; the
// condition, if any, is left to the caller since it needs a conditionCache).
// outcomeOf turns an action result into an automate.run row: a write-back still in flight when
// the dispatch wait ended is PENDING (its final status is in edits.action_run), anything other
// than COMMITTED or PENDING is recorded as FAILED so the row always satisfies run_status_check.
func outcomeOf(at *spec.AutomationType, trigger string, res *action.ApplyResult, err error) RunOutcome {
	out := RunOutcome{Automation: at.APIName, Trigger: trigger}
	switch {
	case err != nil:
		out.Status, out.Error = "FAILED", err.Error()
	case res == nil:
		out.Status, out.Error = "FAILED", "action returned no result"
	default:
		out.ActionRID = res.ActionRID
		switch res.Status {
		case action.StatusCommitted:
			out.Status = "COMMITTED"
		case action.StatusWritebackPending:
			out.Status = "PENDING"
		default:
			out.Status, out.Error = "FAILED", "unexpected action status "+res.Status
		}
	}
	return out
}

func matchesEvent(at *spec.AutomationType, ev Event) bool {
	tr := at.Trigger.Event
	return tr != nil && tr.ObjectType == ev.ObjectType && strings.EqualFold(tr.On, ev.Op)
}

// templateRe matches {{path.to.value}}; path segments are letters, digits, underscore and dot.
var templateRe = regexp.MustCompile(`\{\{\s*([\w.]+)\s*\}\}`)

// renderParams fills at.Action.Parameters's templates. vars supplies the dotted paths the
// templates may reference (e.g. "object.status", "now", "pk", "objectType", "on"); vars["object"]
// is itself a map, so "object.status" means vars["object"].(map[string]any)["status"].
func renderParams(params map[string]string, vars map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(params))
	for name, tmpl := range params {
		v, err := renderOne(tmpl, vars)
		if err != nil {
			return nil, fmt.Errorf("parameter %s: %w", name, err)
		}
		out[name] = v
	}
	return out, nil
}

// renderOne renders tmpl. A template that is exactly one {{path}} (no surrounding text) keeps the
// referenced value's own type (so a numeric or object property survives as a number, not a
// string); anything else is rendered as a string with each {{path}} substituted.
func renderOne(tmpl string, vars map[string]any) (any, error) {
	if m := templateRe.FindStringSubmatch(tmpl); m != nil && m[0] == strings.TrimSpace(tmpl) {
		return lookupPath(vars, m[1])
	}
	var errOut error
	rendered := templateRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		path := templateRe.FindStringSubmatch(match)[1]
		v, err := lookupPath(vars, path)
		if err != nil {
			errOut = err
			return match
		}
		return fmt.Sprint(v)
	})
	return rendered, errOut
}

func lookupPath(vars map[string]any, path string) (any, error) {
	cur := any(vars)
	for i, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%q: %s is not an object", path, strings.Join(strings.Split(path, ".")[:i], "."))
		}
		v, ok := m[seg]
		if !ok {
			return nil, fmt.Errorf("%q: no such value", path)
		}
		cur = v
	}
	return cur, nil
}

// eventVars builds the template variables an event-triggered automation may use.
func eventVars(ev Event) map[string]any {
	return map[string]any{"object": ev.Object, "objectType": ev.ObjectType, "pk": ev.PK, "on": ev.Op}
}

// scheduleVars builds the template variables a schedule-triggered automation may use.
func scheduleVars(now time.Time) map[string]any {
	return map[string]any{"now": now.UTC().Format(time.RFC3339)}
}

// Run invokes at's action with params, as a SERVICE actor, and returns the ApplyResult or error
// (both are also what the caller should record for audit, alongside at.APIName and a trigger
// description).
func Run(ctx context.Context, applier Applier, at *spec.AutomationType, params map[string]any) (*action.ApplyResult, error) {
	return applier.Apply(ctx, action.ApplyRequest{
		ActionType: at.Action.Type, Parameters: params, Mode: action.ModeApply,
		Actor: action.Actor{ID: "automate:" + at.APIName, Kind: action.ActorService},
	})
}
