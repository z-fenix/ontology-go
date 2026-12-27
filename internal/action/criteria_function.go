package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var (
	reCriterionMustache  = regexp.MustCompile(`\{\{([^}]*)\}\}`)
	reCriterionParamPath = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*))?$`)
)

// evalSubmissionCriteria evaluates all CEL and hosted FunctionType submissionCriteria in order.
// Hosted validation functions run fail-closed: infrastructure errors, timeouts, missing runtimes,
// or malformed payloads abort with 503 VALIDATION_FUNCTION_UNAVAILABLE.
func (e *Engine) evalSubmissionCriteria(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	criteria []*expr.Program,
	vars map[string]any,
	rp *resolvedParams,
	objs map[objstore.ObjectRef]*objstore.Object,
	actor Actor,
) (Validation, error) {
	condVars := conditionVars(vars)
	val := Validation{
		Result:   StatusValid,
		Criteria: make([]CriterionResult, 0, len(at.SubmissionCriteria)),
	}
	mergedParamErrs := map[string]string{}

	for i, specCr := range at.SubmissionCriteria {
		if specCr.Function == nil {
			var passed bool
			var err error
			if i < len(criteria) && criteria[i] != nil {
				passed, err = criteria[i].EvalBool(condVars)
			}
			cr := CriterionResult{Index: i, Passed: passed && err == nil}
			if !cr.Passed {
				cr.Message = specCr.Message
				val.Result = "INVALID"
			}
			val.Criteria = append(val.Criteria, cr)
			continue
		}

		cr, err := e.evalFunctionCriterion(ctx, ont, at, i, specCr, rp, objs, actor)
		if err != nil {
			return Validation{}, err
		}
		if !cr.Passed {
			val.Result = "INVALID"
			for k, msg := range cr.ParameterErrors {
				if _, exists := mergedParamErrs[k]; !exists && strings.TrimSpace(msg) != "" {
					mergedParamErrs[k] = msg
				}
			}
		}
		val.Criteria = append(val.Criteria, cr)
	}

	if len(mergedParamErrs) > 0 {
		val.ParameterErrors = mergedParamErrs
	}
	return val, nil
}

func (e *Engine) resolveRuntime(ctx context.Context, ont *spec.CompiledOntology, runtimeName string, actor Actor) *RemoteRuntime {
	var rt *RemoteRuntime
	if e.RuntimeSelector != nil {
		rt = e.RuntimeSelector(ctx, RuntimeRouteContext{
			Ontology:         ont.APIName,
			RuntimeName:      runtimeName,
			Branch:           tenant.BranchFrom(ctx),
			ActorID:          actor.ID,
			Groups:           actor.Groups,
			RequestedVersion: tenant.FunctionVersionFrom(ctx),
		})
	}
	if rt == nil && e.RuntimeResolver != nil {
		rt = e.RuntimeResolver(ont.APIName, runtimeName)
	}
	if rt == nil && e.Runtimes != nil {
		rt = e.Runtimes[runtimeName]
	}
	return rt
}

func (e *Engine) evalFunctionCriterion(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	index int,
	specCr spec.Criterion,
	rp *resolvedParams,
	objs map[objstore.ObjectRef]*objstore.Object,
	actor Actor,
) (CriterionResult, error) {
	fnSpec := specCr.Function
	ft := ont.FunctionTypes[fnSpec.Ref]
	if ft == nil || ft.IsLLM() || ft.Function.Runtime == "" || ft.Function.Ref == "" {
		return CriterionResult{}, apperr.New(http.StatusServiceUnavailable, "VALIDATION_FUNCTION_UNAVAILABLE",
			"validation function %q is not available as a hosted runtime function", fnSpec.Ref)
	}
	rt := e.resolveRuntime(ctx, ont, ft.Function.Runtime, actor)
	if rt == nil {
		return CriterionResult{}, apperr.New(http.StatusServiceUnavailable, "VALIDATION_FUNCTION_UNAVAILABLE",
			"validation function runtime %q is not configured for ontology %q", ft.Function.Runtime, ont.APIName)
	}

	paramsOut := map[string]any{}
	objectsOut := map[string]*objstore.Object{}
	listsOut := map[string][]*objstore.Object{}

	for _, pname := range ft.ParamOrder {
		fp := ft.Parameters[pname]
		tmpl, bound := fnSpec.Params[pname]
		if !bound {
			if fp.Default != nil {
				paramsOut[pname] = fp.Default
			}
			continue
		}
		val, objVal, listVal := e.bindCriterionParam(ctx, ont, at, fp, tmpl, rp, objs, actor)
		if objVal != nil {
			objectsOut[pname] = objVal
		}
		if len(listVal) > 0 {
			listsOut[pname] = listVal
		}
		paramsOut[pname] = val
	}

	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}

	fnCtx, cancel := context.WithTimeout(ctx, time.Duration(fnSpec.EffectiveTimeoutMs())*time.Millisecond)
	defer cancel()

	rawOut, err := rt.CallQuery(fnCtx, ont, ft.Function.Ref, QueryInvokeInput{
		Ontology:   ont.APIName,
		ScenarioID: scenarioID,
		Actor: QueryActor{
			ID:            actor.ID,
			OrgID:         actor.OrgID,
			Kind:          string(actor.Kind),
			OnBehalfOf:    actor.OnBehalfOf,
			Groups:        actor.Groups,
			Roles:         actor.Roles,
			Clearance:     actor.Clearance,
			Markings:      actor.Markings,
			RawAuthHeader: actor.RawAuthHeader,
		},
		Params:          paramsOut,
		Objects:         objectsOut,
		Lists:           listsOut,
		Reader:          &scopedReader{ont: ont, loader: e.loader(ctx), e: e, actor: actor},
		AllowedWebhooks: ft.AllowedWebhooks(),
	})
	if err != nil {
		return CriterionResult{}, apperr.New(http.StatusServiceUnavailable, "VALIDATION_FUNCTION_UNAVAILABLE",
			"validation function %q unavailable: %v", fnSpec.Ref, err).Wrap(err)
	}

	parsed, ok := parseValidationFunctionOutput(rawOut)
	if !ok {
		return CriterionResult{}, apperr.New(http.StatusServiceUnavailable, "VALIDATION_FUNCTION_UNAVAILABLE",
			"validation function %q returned invalid response payload (expected object with boolean valid)", fnSpec.Ref)
	}

	cr := CriterionResult{
		Index:  index,
		Passed: parsed.Valid,
	}
	if !parsed.Valid {
		msg := strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = specCr.Message
		}
		if msg == "" {
			msg = fmt.Sprintf("validation function %s rejected submission", fnSpec.Ref)
		}
		cr.Message = msg
		if len(parsed.ParameterErrors) > 0 {
			cr.ParameterErrors = parsed.ParameterErrors
		}
	}
	return cr, nil
}

type validationFunctionOutput struct {
	Valid           bool
	Message         string
	ParameterErrors map[string]string
}

func parseValidationFunctionOutput(raw any) (validationFunctionOutput, bool) {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return validationFunctionOutput{}, false
	}
	rawValid, exists := m["valid"]
	if !exists {
		return validationFunctionOutput{}, false
	}
	valid, isBool := rawValid.(bool)
	if !isBool {
		return validationFunctionOutput{}, false
	}
	out := validationFunctionOutput{Valid: valid}
	if msg, ok := m["message"].(string); ok {
		out.Message = msg
	}
	if rawErrs, ok := m["parameterErrors"].(map[string]any); ok && len(rawErrs) > 0 {
		out.ParameterErrors = make(map[string]string, len(rawErrs))
		for k, v := range rawErrs {
			k = strings.TrimSpace(k)
			if k == "" || v == nil {
				continue
			}
			switch s := v.(type) {
			case string:
				if strings.TrimSpace(s) != "" {
					out.ParameterErrors[k] = s
				}
			default:
				out.ParameterErrors[k] = fmt.Sprint(v)
			}
		}
		if len(out.ParameterErrors) == 0 {
			out.ParameterErrors = nil
		}
	}
	return out, true
}

func (e *Engine) stripCipherFromObject(ont *spec.CompiledOntology, o *objstore.Object) *objstore.Object {
	if o == nil {
		return nil
	}
	cp := *o
	props := make(map[string]any, len(o.Props))
	ot := ont.ObjectTypes[o.Ref.Type]
	for k, v := range o.Props {
		if ot != nil && ot.Properties[k] != nil && ot.Properties[k].Cipher != nil {
			continue
		}
		if s, ok := v.(string); ok && strings.HasPrefix(s, secrets.CipherEnvelopePrefix) {
			continue
		}
		props[k] = v
	}
	cp.Props = props
	return &cp
}

func (e *Engine) bindCriterionParam(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	fp *spec.FunctionParam,
	tmpl string,
	rp *resolvedParams,
	objs map[objstore.ObjectRef]*objstore.Object,
	actor Actor,
) (any, *objstore.Object, []*objstore.Object) {
	trimmed := strings.TrimSpace(tmpl)
	matches := reCriterionMustache.FindAllStringSubmatch(trimmed, -1)

	// Bare single mustache token: preserve native type / objectRef / objectRefList.
	if len(matches) == 1 && matches[0][0] == trimmed {
		inner := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(matches[0][1]), "params."))
		parsed := reCriterionParamPath.FindStringSubmatch(inner)
		if parsed != nil {
			paramName, propName := parsed[1], parsed[2]
			if propName == "" {
				if ref, isRef := rp.refs[paramName]; isRef {
					safeObj := e.stripCipherFromObject(ont, e.redactObjectForActor(ctx, ont, actor, objs[ref]))
					if fp != nil && fp.Type.Kind == spec.FKindObjectRef {
						if fp.Type.Interface != "" {
							return map[string]any{"type": ref.Type, "pk": ref.PK}, safeObj, nil
						}
						return ref.PK, safeObj, nil
					}
					return ref.PK, safeObj, nil
				}
				if refList, isList := rp.refLists[paramName]; isList {
					wires := make([]any, 0, len(refList))
					safeObjs := make([]*objstore.Object, 0, len(refList))
					for _, ref := range refList {
						safeObj := e.stripCipherFromObject(ont, e.redactObjectForActor(ctx, ont, actor, objs[ref]))
						safeObjs = append(safeObjs, safeObj)
						if fp != nil && fp.Type.Interface != "" {
							wires = append(wires, map[string]any{"type": ref.Type, "pk": ref.PK})
						} else {
							wires = append(wires, ref.PK)
						}
					}
					return wires, nil, safeObjs
				}
				return rp.values[paramName], nil, nil
			}
			// Property access on an objectRef parameter: {{params.obj.prop}}
			if ref, isRef := rp.refs[paramName]; isRef {
				if propName == "pk" {
					return ref.PK, nil, nil
				}
				if safeObj := e.stripCipherFromObject(ont, e.redactObjectForActor(ctx, ont, actor, objs[ref])); safeObj != nil {
					return safeObj.Props[propName], nil, nil
				}
			}
			return nil, nil, nil
		}
	}

	// Interpolated string template or literal value.
	if len(matches) == 0 {
		return tmpl, nil, nil
	}
	rendered := reCriterionMustache.ReplaceAllStringFunc(tmpl, func(tok string) string {
		inner := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tok[2:len(tok)-2]), "params."))
		parsed := reCriterionParamPath.FindStringSubmatch(inner)
		if parsed == nil {
			return ""
		}
		paramName, propName := parsed[1], parsed[2]
		if propName == "" {
			if ref, ok := rp.refs[paramName]; ok {
				return ref.PK
			}
			if v, ok := rp.values[paramName]; ok && v != nil {
				switch x := v.(type) {
				case string:
					return x
				case json.Number:
					return x.String()
				default:
					return fmt.Sprint(x)
				}
			}
			return ""
		}
		if ref, ok := rp.refs[paramName]; ok {
			if propName == "pk" {
				return ref.PK
			}
			if safeObj := e.stripCipherFromObject(ont, e.redactObjectForActor(ctx, ont, actor, objs[ref])); safeObj != nil {
				if v, exists := safeObj.Props[propName]; exists && v != nil {
					return fmt.Sprint(v)
				}
			}
		}
		return ""
	})
	return rendered, nil, nil
}
