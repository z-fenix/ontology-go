package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/cel-go/cel"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// A call of a read-only FunctionType checks its parameters, evaluates the expression or calls the runtime
// (RemoteRuntime.CallQuery), and checks the output. query-service does this for callers and OMS for the contract tests
// of functions, with the objects of the platform or with those of the test, so a test sees what a caller would.

// FunctionObjects gives a call the objects that the parameters and the output of the function name.
type FunctionObjects interface {
	// Get returns an object that the caller may view. An error with the HTTP status 404 says that they know of none.
	Get(ctx context.Context, ref objstore.ObjectRef) (*objstore.Object, error)
	// ExpandObjectSet replaces the references to saved object sets by their definitions.
	ExpandObjectSet(ctx context.Context, def *objstore.ObjectSetDef) (*objstore.ObjectSetDef, error)
}

// FunctionInputs are the checked parameters of a call, and the objects that they name.
type FunctionInputs struct {
	Params     map[string]any
	Objects    map[string]*objstore.Object
	Lists      map[string][]*objstore.Object
	ObjectSets map[string]any
}

// ResolveFunctionInputs checks the given parameters of ft, fills in defaults, and loads the objects they name.
func ResolveFunctionInputs(ctx context.Context, ont *spec.CompiledOntology, ft *spec.FunctionType, given map[string]any, objects FunctionObjects) (*FunctionInputs, error) {
	for k := range given {
		if _, ok := ft.Parameters[k]; !ok {
			return nil, apperr.BadRequest("UNKNOWN_PARAMETER", "unknown parameter %q for function %s", k, ft.APIName)
		}
	}

	in := &FunctionInputs{Params: map[string]any{}, Objects: map[string]*objstore.Object{}, Lists: map[string][]*objstore.Object{}, ObjectSets: map[string]any{}}

	for _, pname := range ft.ParamOrder {
		fp := ft.Parameters[pname]
		raw, present := given[pname]
		if !present || raw == nil {
			if fp.Default != nil {
				raw = fp.Default
				present = true
			}
		}
		if !present || raw == nil {
			if fp.Required {
				return nil, apperr.BadRequest("MISSING_PARAMETER", "missing required parameter %q", pname)
			}
			in.Params[pname] = nil
			continue
		}

		switch fp.Type.Kind {
		case spec.FKindValue:
			val, verr := validateFunctionValue(ont, pname, fp.Type.Value, fp.Constraints, fp.Fields, raw)
			if verr != nil {
				return nil, verr
			}
			in.Params[pname] = val

		case spec.FKindObjectRef:
			obj, wireVal, rerr := resolveFunctionObjectRef(ctx, ont, objects, pname, fp.Type, raw)
			if rerr != nil {
				return nil, rerr
			}
			in.Objects[pname] = obj
			in.Params[pname] = wireVal

		case spec.FKindObjectRefList:
			arr, ok := raw.([]any)
			if !ok {
				return nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q expects an array of object references", pname)
			}
			objs := make([]*objstore.Object, 0, len(arr))
			wires := make([]any, 0, len(arr))
			for i, item := range arr {
				obj, wireVal, rerr := resolveFunctionObjectRef(ctx, ont, objects, fmt.Sprintf("%s[%d]", pname, i), fp.Type, item)
				if rerr != nil {
					return nil, rerr
				}
				objs = append(objs, obj)
				wires = append(wires, wireVal)
			}
			in.Lists[pname] = objs
			in.Params[pname] = wires

		case spec.FKindObjectSet:
			def, expanded, serr := resolveFunctionObjectSet(ctx, ont, objects, pname, fp.Type, raw)
			if serr != nil {
				return nil, serr
			}
			rawExpanded, _ := toGenericMap(expanded)
			in.ObjectSets[pname] = rawExpanded
			rawOrig, _ := toGenericMap(def)
			in.Params[pname] = rawOrig
		}
	}
	return in, nil
}

// EvalFunctionExpression evaluates a read-only FunctionType declared with `expression: <CEL>`, without any function
// runtime. The expression can use the parameters, caller, and convertUnit.
func EvalFunctionExpression(ft *spec.FunctionType, in *FunctionInputs, caller QueryActor) (any, error) {
	out, err := evalFunctionExpression(ft, in, caller)
	if err != nil {
		return nil, apperr.New(http.StatusUnprocessableEntity, "FUNCTION_EXPRESSION_FAILED", "expression for %s failed: %v", ft.APIName, err)
	}
	return out, nil
}

func evalFunctionExpression(ft *spec.FunctionType, in *FunctionInputs, c QueryActor) (any, error) {
	opts := []cel.EnvOption{
		cel.Variable("caller", cel.MapType(cel.StringType, cel.DynType)),
		expr.ConvertUnitCELOption(),
	}
	attrs := c.Attributes
	if attrs == nil {
		attrs = map[string]any{}
	}
	vars := map[string]any{
		"caller": map[string]any{
			"id":         c.ID,
			"orgId":      c.OrgID,
			"kind":       c.Kind,
			"groups":     c.Groups,
			"roles":      c.Roles,
			"markings":   c.Markings,
			"clearance":  c.Clearance,
			"purpose":    c.Purpose,
			"email":      c.Email,
			"department": c.Department,
			"attributes": attrs,
		},
	}
	for _, pname := range ft.ParamOrder {
		opts = append(opts, cel.Variable(pname, cel.DynType))
		if obj, ok := in.Objects[pname]; ok && obj != nil {
			vars[pname] = obj.Props
		} else if list, ok := in.Lists[pname]; ok {
			arr := make([]any, 0, len(list))
			for _, o := range list {
				if o != nil {
					arr = append(arr, o.Props)
				}
			}
			vars[pname] = arr
		} else {
			vars[pname] = in.Params[pname]
		}
	}
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, err
	}
	ast, iss := env.Compile(ft.Expression)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	prg, err := env.Program(ast)
	if err != nil {
		return nil, err
	}
	val, _, err := prg.Eval(vars)
	if err != nil {
		return nil, err
	}
	return val.Value(), nil
}

func resolveFunctionObjectRef(ctx context.Context, ont *spec.CompiledOntology, objects FunctionObjects,
	label string, dt spec.FunctionDataType, raw any) (*objstore.Object, any, error) {

	var typ, pk string
	switch x := raw.(type) {
	case string:
		if dt.Interface != "" {
			return nil, nil, apperr.BadRequest("INVALID_PARAMETER",
				"parameter %q targets interface @%s and requires {\"type\": ..., \"pk\": ...}", label, dt.Interface)
		}
		typ, pk = dt.ObjectType, x
	case map[string]any:
		t, _ := x["type"].(string)
		p := pkFromAny(x["pk"])
		if t == "" && dt.ObjectType != "" {
			t = dt.ObjectType
		}
		typ, pk = t, p
	default:
		if dt.ObjectType != "" {
			typ, pk = dt.ObjectType, pkFromAny(raw)
		}
	}
	if typ == "" || pk == "" {
		return nil, nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q requires a non-empty object reference", label)
	}
	if dt.ObjectType != "" && typ != dt.ObjectType {
		return nil, nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q expects object type %s, got %s", label, dt.ObjectType, typ)
	}
	if dt.Interface != "" {
		ot := ont.ObjectTypes[typ]
		if ot == nil || !ot.ImplementsInterface(dt.Interface) {
			return nil, nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q: %s does not implement interface @%s", label, typ, dt.Interface)
		}
	}

	obj, err := objects.Get(ctx, objstore.ObjectRef{Type: typ, PK: pk})
	if err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) && ae.HTTPStatus == http.StatusNotFound {
			return nil, nil, apperr.BadRequest("OBJECT_NOT_FOUND", "object %s/%s not found", typ, pk)
		}
		return nil, nil, err
	}
	if dt.Interface != "" {
		return obj, map[string]any{"type": obj.Ref.Type, "pk": obj.Ref.PK}, nil
	}
	return obj, obj.Ref.PK, nil
}

func pkFromAny(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case int, int64, int32, float64:
		return fmt.Sprint(x)
	}
	return ""
}

func resolveFunctionObjectSet(ctx context.Context, ont *spec.CompiledOntology, objects FunctionObjects,
	label string, dt spec.FunctionDataType, raw any) (objstore.ObjectSetDef, objstore.ObjectSetDef, error) {

	b, err := json.Marshal(raw)
	if err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER", "parameter %q: %v", label, err)
	}
	var def objstore.ObjectSetDef
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&def); err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER", "parameter %q is not a valid ObjectSet: %v", label, err)
	}
	expanded, err := objects.ExpandObjectSet(ctx, &def)
	if err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, err
	}
	plan, err := objstore.InspectObjectSet(ont, expanded, nil)
	if err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER", "parameter %q: %v", label, err)
	}
	if dt.ObjectType != "" && (plan.Target.Kind != objstore.SetTargetObject || plan.Target.Name != dt.ObjectType) {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER",
			"parameter %q expects objectSet<%s>, got %s(%s)", label, dt.ObjectType, plan.Target.Kind, plan.Target.Name)
	}
	if dt.Interface != "" && (plan.Target.Kind != objstore.SetTargetInterface || plan.Target.Name != dt.Interface) {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER",
			"parameter %q expects objectSet<@%s>, got %s(%s)", label, dt.Interface, plan.Target.Kind, plan.Target.Name)
	}
	return def, *expanded, nil
}

func validateFunctionValue(ont *spec.CompiledOntology, label string, tr spec.TypeRef, c spec.Constraints, fields map[string]*spec.StructField, raw any) (any, error) {
	bad := func(format string, args ...any) error {
		return apperr.BadRequest("INVALID_PARAMETER", "parameter %q: "+format, append([]any{label}, args...)...)
	}
	val, err := FunctionValue(ont, tr, fields, raw)
	if err != nil {
		return nil, bad("%v", err)
	}
	if err := checkFunctionConstraints(tr.Base, c, val); err != nil {
		return nil, bad("%v", err)
	}
	return val, nil
}

// CheckFunctionOutput checks that raw is what ft declares as its output, and returns it in the form that callers get.
func CheckFunctionOutput(ctx context.Context, ont *spec.CompiledOntology, ft *spec.FunctionType, raw any, objects FunctionObjects) (any, error) {
	outSpec := ft.Output

	fail := func(format string, args ...any) error {
		return apperr.New(http.StatusBadGateway, "FUNCTION_INVALID_OUTPUT",
			"function %s returned invalid output: "+format, append([]any{ft.APIName}, args...)...)
	}
	if raw == nil {
		return nil, fail("output is null")
	}
	switch outSpec.Type.Kind {
	case spec.FKindValue:
		v, err := FunctionValue(ont, outSpec.Type.Value, outSpec.Fields, raw)
		if err != nil {
			return nil, fail("%v", err)
		}
		return v, nil

	case spec.FKindObjectRef:
		_, wireVal, err := resolveFunctionObjectRef(ctx, ont, objects, "output", outSpec.Type, raw)
		if err != nil {
			return nil, fail("%v", err)
		}
		return wireVal, nil

	case spec.FKindObjectRefList:
		arr, ok := raw.([]any)
		if !ok {
			return nil, fail("expected array of object references, got %T", raw)
		}
		wires := make([]any, 0, len(arr))
		for i, item := range arr {
			_, wireVal, err := resolveFunctionObjectRef(ctx, ont, objects, fmt.Sprintf("output[%d]", i), outSpec.Type, item)
			if err != nil {
				return nil, fail("%v", err)
			}
			wires = append(wires, wireVal)
		}
		return wires, nil
	}
	return raw, nil
}

// FunctionValue converts v to a value of type tr, as the parameters and the output of functions have it.
func FunctionValue(ont *spec.CompiledOntology, tr spec.TypeRef, fields map[string]*spec.StructField, v any) (any, error) {
	switch tr.Base {
	case spec.TString, spec.TAttachment:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects string, got %T", v)
		}
		return s, nil
	case spec.TUUID:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects UUID string, got %T", v)
		}
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("invalid UUID %q", s)
		}
		return u.String(), nil
	case spec.TBoolean:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("expects boolean, got %T", v)
		}
		return b, nil
	case spec.TInteger:
		n, ok := toInt64Val(v)
		if !ok || n < math.MinInt32 || n > math.MaxInt32 {
			return nil, fmt.Errorf("expects 32-bit integer, got %v", v)
		}
		return n, nil
	case spec.TLong:
		n, ok := toInt64Val(v)
		if !ok {
			return nil, fmt.Errorf("expects 64-bit integer, got %v", v)
		}
		return n, nil
	case spec.TDouble:
		f, ok := toFloat64Val(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("expects finite number, got %v", v)
		}
		return f, nil
	case spec.TDecimal:
		switch x := v.(type) {
		case string:
			if _, ok := new(big.Rat).SetString(x); !ok {
				return nil, fmt.Errorf("invalid decimal %q", x)
			}
			return x, nil
		case json.Number:
			if _, ok := new(big.Rat).SetString(x.String()); !ok {
				return nil, fmt.Errorf("invalid decimal %q", x.String())
			}
			return x.String(), nil
		case float64, int, int64:
			return fmt.Sprint(x), nil
		}
		return nil, fmt.Errorf("expects decimal, got %T", v)
	case spec.TDate:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects YYYY-MM-DD date string, got %T", v)
		}
		if _, err := time.Parse(time.DateOnly, s); err != nil {
			return nil, fmt.Errorf("invalid date %q", s)
		}
		return s, nil
	case spec.TTimestamp:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects RFC3339 timestamp string, got %T", v)
		}
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			return nil, fmt.Errorf("invalid timestamp %q", s)
		}
		return s, nil
	case spec.TGeoPoint:
		gp, err := objstore.ParseGeoPointValue(v)
		if err != nil {
			return nil, err
		}
		return map[string]any{"lat": gp.Lat, "lon": gp.Lon}, nil
	case spec.TGeoShape:
		gs, err := objstore.ParseGeoShapeValue(v)
		if err != nil {
			return nil, err
		}
		return gs.ToMap(), nil
	case spec.TStruct:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expects JSON object for struct, got %T", v)
		}
		if len(fields) > 0 {
			return objstore.ValidateStructValue(ont, fields, m)
		}
		return m, nil
	case spec.TArray:
		arr, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("expects array, got %T", v)
		}
		elem := spec.TypeRef{Base: spec.TString}
		if tr.Elem != nil {
			elem = *tr.Elem
		}
		out := make([]any, len(arr))
		for i, item := range arr {
			if item == nil {
				return nil, fmt.Errorf("array element [%d] must not be null", i)
			}
			cv, err := FunctionValue(ont, elem, nil, item)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = cv
		}
		return out, nil
	}
	return v, nil
}

func checkFunctionConstraints(base spec.BaseType, c spec.Constraints, v any) error {
	switch base {
	case spec.TString, spec.TAttachment:
		s, _ := v.(string)
		if c.MaxLen != nil && utf8.RuneCountInString(s) > *c.MaxLen {
			return fmt.Errorf("length exceeds maxLength %d", *c.MaxLen)
		}
		if c.Regex != nil {
			if ok, err := regexp.MatchString(*c.Regex, s); err != nil || !ok {
				return fmt.Errorf("does not match pattern %s", *c.Regex)
			}
		}
		if len(c.Enum) > 0 {
			found := false
			for _, e := range c.Enum {
				if s == e {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("value %q is not in enum %v", s, c.Enum)
			}
		}
	case spec.TInteger, spec.TLong, spec.TDouble:
		f, ok := toFloat64Val(v)
		if ok {
			if c.Min != nil && f < *c.Min {
				return fmt.Errorf("value %v is below min %v", f, *c.Min)
			}
			if c.Max != nil && f > *c.Max {
				return fmt.Errorf("value %v exceeds max %v", f, *c.Max)
			}
		}
	}
	return nil
}

func toInt64Val(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x), true
		}
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	}
	return 0, false
}

func toFloat64Val(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		return f, err == nil
	}
	if n, ok := toInt64Val(v); ok {
		return float64(n), true
	}
	return 0, false
}

func toGenericMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}
