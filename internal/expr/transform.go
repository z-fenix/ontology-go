package expr

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"

	"github.com/acme/ontology/internal/spec"
)

// TransformProgram is a compiled sandboxed CEL program for a transformProperty schema migration (MG004).
type TransformProgram struct {
	prg cel.Program
}

// NewTransformEnv builds the restricted CEL environment exposing only same-row `object` map access.
func NewTransformEnv() (*cel.Env, error) {
	return cel.NewEnv(
		cel.Variable("object", cel.MapType(cel.StringType, cel.DynType)),
		cel.Function("now",
			cel.Overload("now_timestamp", nil, cel.TimestampType,
				cel.FunctionBinding(func(...ref.Val) ref.Val { return types.Timestamp{Time: time.Now().UTC()} }))),
		ConvertUnitCELOption(),
	)
}

// ValidateTransformExpr compiles a transformProperty CEL expression and validates that every
// `object.<prop>` reference targets a declared non-derived, non-Cipher persisted property on ot.
func ValidateTransformExpr(ot *spec.ObjectType, src string) error {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return fmt.Errorf("transformProperty expr is required")
	}
	env, err := NewTransformEnv()
	if err != nil {
		return err
	}
	ast, iss := env.Compile(trimmed)
	if iss != nil && iss.Err() != nil {
		return fmt.Errorf("invalid CEL expression: %s", iss.Err().Error())
	}
	if _, err := env.Program(ast, cel.CostLimit(MaxCostLimit)); err != nil {
		return fmt.Errorf("cannot instantiate CEL program: %w", err)
	}
	if ot != nil {
		for _, chain := range spec.SelectorChains(trimmed) {
			if len(chain) < 2 || chain[0] != "object" {
				continue
			}
			propName := chain[1]
			prop := ot.Properties[propName]
			switch {
			case prop == nil:
				return fmt.Errorf("object.%s does not exist on %s", propName, ot.APIName)
			case prop.IsDerived():
				return fmt.Errorf("object.%s is a derived property and cannot be read in transformProperty", propName)
			case prop.Cipher != nil:
				return fmt.Errorf("object.%s is a Cipher-encrypted property and cannot be read in transformProperty", propName)
			case prop.Type.Base == spec.TVector:
				return fmt.Errorf("object.%s is a vector property and cannot be read in transformProperty", propName)
			}
		}
	}
	return nil
}

// CompileTransformExpr compiles a transformProperty CEL expression for row-by-row migration execution.
func CompileTransformExpr(ot *spec.ObjectType, src string) (*TransformProgram, error) {
	if err := ValidateTransformExpr(ot, src); err != nil {
		return nil, err
	}
	env, err := NewTransformEnv()
	if err != nil {
		return nil, err
	}
	ast, iss := env.Compile(strings.TrimSpace(src))
	if iss != nil && iss.Err() != nil {
		return nil, fmt.Errorf("invalid CEL expression: %s", iss.Err().Error())
	}
	prg, err := env.Program(ast, cel.CostLimit(MaxCostLimit))
	if err != nil {
		return nil, err
	}
	return &TransformProgram{prg: prg}, nil
}

// Eval evaluates the compiled transformProperty expression against one object's persisted property map.
func (p *TransformProgram) Eval(props map[string]any) (any, error) {
	if props == nil {
		props = map[string]any{}
	}
	out, _, err := p.prg.Eval(map[string]any{"object": props})
	if err != nil {
		return nil, err
	}
	if out == nil || types.IsUnknownOrError(out) {
		return nil, nil
	}
	return out.Value(), nil
}
