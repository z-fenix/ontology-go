// Package automate runs AutomationType rules (Spec 7.2's Automate): event-triggered ones poll
// edits.outbox for matching object edits, schedule-triggered ones fire on a cron schedule. Both
// kinds render the target action's parameters and invoke it through Applier as a SERVICE actor.
package automate

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// DefaultMaxCausalDepth bounds recursive automation -> action -> outbox -> automation chains.
const DefaultMaxCausalDepth = 5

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
	ObjectType    string
	PK            string
	Op            string // CREATE | MODIFY | DELETE (upper-cased)
	Source        string // ACTION | DATASOURCE
	InitialSync   bool
	CausalDepth   int
	Object        map[string]any
	Previous      map[string]any
	ChangedFields []string
}

// conditionCache compiles each automation's CEL condition once and reuses the program.
type conditionCache struct {
	env  *cel.Env
	mu   sync.RWMutex
	cols map[string]cel.Program // "automation\x00expr" -> compiled condition
}

func newConditionCache() (*conditionCache, error) {
	changedMacro := cel.GlobalMacro("changed", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *cel.Error) {
		return eh.NewCall(operators.In, args[0], eh.NewIdent("changedFields")), nil
	})
	env, err := cel.NewEnv(
		cel.Variable("object", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("previous", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("changedFields", cel.ListType(cel.StringType)),
		cel.Variable("source", cel.StringType),
		cel.Macros(changedMacro),
	)
	if err != nil {
		return nil, fmt.Errorf("build automation CEL env: %w", err)
	}
	return &conditionCache{env: env, cols: map[string]cel.Program{}}, nil
}

func (cc *conditionCache) eval(automationName, expr string, object map[string]any) (bool, error) {
	return cc.evalEvent(automationName, expr, Event{Object: object})
}

func (cc *conditionCache) evalEvent(automationName, expr string, ev Event) (bool, error) {
	if expr == "" {
		return true, nil
	}
	cacheKey := automationName + "\x00" + expr
	cc.mu.RLock()
	prg, ok := cc.cols[cacheKey]
	cc.mu.RUnlock()
	if !ok {
		astNode, iss := cc.env.Compile(expr)
		if iss != nil && iss.Err() != nil {
			return false, fmt.Errorf("automation %s: condition %q does not compile: %w", automationName, expr, iss.Err())
		}
		p, err := cc.env.Program(astNode)
		if err != nil {
			return false, fmt.Errorf("automation %s: condition %q: %w", automationName, expr, err)
		}
		prg = p
		cc.mu.Lock()
		cc.cols[cacheKey] = prg
		cc.mu.Unlock()
	}
	obj := ev.Object
	if obj == nil {
		obj = map[string]any{}
	}
	prev := ev.Previous
	if prev == nil {
		prev = map[string]any{}
	}
	cf := ev.ChangedFields
	if cf == nil {
		cf = []string{}
	}
	src := ev.Source
	if src == "" {
		src = objstore.OutboxSourceAction
	}
	out, _, err := prg.Eval(map[string]any{
		"object":        obj,
		"previous":      prev,
		"changedFields": cf,
		"source":        src,
	})
	if err != nil {
		return false, fmt.Errorf("automation %s: evaluating condition: %w", automationName, err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("automation %s: condition did not evaluate to bool", automationName)
	}
	return b, nil
}

// outcomeOf turns an action result into an automate.run row: a write-back still in flight when
// the dispatch wait ended is PENDING (its final status is in edits.action_run), an action that asked
// for approval is PENDING_APPROVAL (see edits.approval_request), and anything unknown is recorded as
// FAILED so the row always satisfies run_status_check.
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
		case action.StatusPendingApproval:
			out.Status, out.ApprovalID = "PENDING_APPROVAL", res.ApprovalID
		default:
			out.Status, out.Error = "FAILED", "unexpected action status "+res.Status
		}
	}
	return out
}

func triggerMatchesObjectType(ont *spec.CompiledOntology, wantObj, wantIface, actualObj string) bool {
	if wantObj != "" {
		return wantObj == actualObj
	}
	if wantIface != "" && ont != nil {
		if ot := ont.ObjectTypes[actualObj]; ot != nil {
			return ot.ImplementsInterface(wantIface)
		}
	}
	return false
}

func targetObjectTypesFor(ont *spec.CompiledOntology, objectType, interfaceType string) []string {
	if objectType != "" {
		return []string{objectType}
	}
	if interfaceType == "" || ont == nil {
		return nil
	}
	var out []string
	for name, ot := range ont.ObjectTypes {
		if ot != nil && ot.ImplementsInterface(interfaceType) {
			out = append(out, name)
		}
	}
	return out
}

func matchesEvent(at *spec.AutomationType, ev Event) bool {
	return matchesEventInOntology(nil, at, ev)
}

func matchesEventInOntology(ont *spec.CompiledOntology, at *spec.AutomationType, ev Event) bool {
	tr := at.Trigger.Event
	if tr == nil || !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, ev.ObjectType) || !strings.EqualFold(tr.On, ev.Op) {
		return false
	}
	if ev.InitialSync && !tr.IncludeInitialSync {
		return false
	}
	if len(tr.Sources) > 0 {
		src := ev.Source
		if src == "" {
			src = objstore.OutboxSourceAction
		}
		matched := false
		for _, want := range tr.Sources {
			if strings.EqualFold(want, src) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// templateRe matches {{path.to.value}}; path segments are letters, digits, underscore and dot.
var templateRe = regexp.MustCompile(`\{\{\s*([\w.]+)\s*\}\}`)

// renderParams fills at.Action.Parameters's templates. vars supplies the dotted paths the
// templates may reference (e.g. "object.status", "previous.status", "source", "now", "pk",
// "objectType", "on").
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
	src := ev.Source
	if src == "" {
		src = objstore.OutboxSourceAction
	}
	prev := ev.Previous
	if prev == nil {
		prev = map[string]any{}
	}
	obj := ev.Object
	if obj == nil {
		obj = map[string]any{}
	}
	return map[string]any{
		"object":     obj,
		"previous":   prev,
		"source":     src,
		"objectType": ev.ObjectType,
		"pk":         ev.PK,
		"primaryKey": ev.PK,
		"ref": map[string]any{
			"type":       ev.ObjectType,
			"pk":         ev.PK,
			"objectType": ev.ObjectType,
			"primaryKey": ev.PK,
		},
		"on": ev.Op,
	}
}

// bindPolymorphicActionParams automatically fills or upgrades objectRef<@Interface> action
// parameters with {objectType, primaryKey, type, pk} when an event or ObjectSet trigger fires on
// an implementing object.
func bindPolymorphicActionParams(ont *spec.CompiledOntology, at *spec.AutomationType, objectType, pk string, params map[string]any) {
	if ont == nil || at == nil || objectType == "" || pk == "" || params == nil {
		return
	}
	actSpec := ont.ActionTypes[at.Action.Type]
	if actSpec == nil {
		return
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return
	}
	polyRef := map[string]any{
		"type":       objectType,
		"pk":         pk,
		"objectType": objectType,
		"primaryKey": pk,
	}
	for pName, pSpec := range actSpec.Parameters {
		if pSpec == nil || pSpec.Type.Kind != spec.KindObjectRef || pSpec.Type.Interface == "" {
			continue
		}
		if !ot.ImplementsInterface(pSpec.Type.Interface) {
			continue
		}
		cur, exists := params[pName]
		if !exists || cur == nil {
			params[pName] = polyRef
			continue
		}
		if s, ok := cur.(string); ok && s == pk {
			params[pName] = polyRef
		}
	}
}

// scheduleVars builds the template variables a schedule-triggered automation may use.
func scheduleVars(now time.Time) map[string]any {
	return map[string]any{"now": now.UTC().Format(time.RFC3339)}
}

// invoke runs at's action with params as a SERVICE actor. causalDepth counts the automations in the chain so far;
// a non-empty key makes a repeated call return the result of the first one.
func invoke(ctx context.Context, applier Applier, at *spec.AutomationType, params map[string]any, causalDepth int, key string) (*action.ApplyResult, error) {
	return applier.Apply(ctx, action.ApplyRequest{
		ActionType:     at.Action.Type,
		Parameters:     params,
		Mode:           action.ModeApply,
		Actor:          action.AutomationActor(at.APIName),
		CausalDepth:    causalDepth,
		IdempotencyKey: key,
	})
}
