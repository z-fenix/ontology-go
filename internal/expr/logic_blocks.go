package expr

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
)

// NewLogicBlockEnv builds the restricted CEL environment for block-based AIP Logic DAG expressions
// (cel_compute and conditional), exposing read-only `params` and upstream `blocks` maps plus `now()`.
func NewLogicBlockEnv() (*cel.Env, error) {
	return cel.NewEnv(
		cel.Variable("params", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("blocks", cel.MapType(cel.StringType, cel.DynType)),
		cel.Function("now",
			cel.Overload("now_timestamp", nil, cel.TimestampType,
				cel.FunctionBinding(func(...ref.Val) ref.Val { return types.Timestamp{Time: time.Now().UTC()} }))),
		ConvertUnitCELOption(),
	)
}

// ValidateLogicBlockExpr compiles a CEL expression for an AIP Logic cel_compute or conditional block.
func ValidateLogicBlockExpr(src string, requireBool bool) error {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return fmt.Errorf("CEL expression is required")
	}
	env, err := NewLogicBlockEnv()
	if err != nil {
		return err
	}
	ast, iss := env.Compile(trimmed)
	if iss != nil && iss.Err() != nil {
		return fmt.Errorf("invalid CEL expression: %s", iss.Err().Error())
	}
	if requireBool && ast.OutputType() != cel.BoolType && ast.OutputType() != cel.DynType {
		return fmt.Errorf("conditional expression must evaluate to bool, got %s", ast.OutputType())
	}
	if _, err := env.Program(ast, cel.CostLimit(MaxCostLimit)); err != nil {
		return fmt.Errorf("cannot instantiate CEL program: %w", err)
	}
	return nil
}

// EvalLogicBlockExpr evaluates a cel_compute expression against params and completed upstream blocks.
func EvalLogicBlockExpr(src string, params, blocks map[string]any) (any, error) {
	env, err := NewLogicBlockEnv()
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
	if params == nil {
		params = map[string]any{}
	}
	if blocks == nil {
		blocks = map[string]any{}
	}
	out, _, err := prg.Eval(map[string]any{"params": params, "blocks": blocks})
	if err != nil {
		return nil, err
	}
	return celValToGo(out), nil
}

// EvalLogicBlockBool evaluates a conditional block expression and asserts a boolean result.
func EvalLogicBlockBool(src string, params, blocks map[string]any) (bool, error) {
	v, err := EvalLogicBlockExpr(src, params, blocks)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("conditional expression evaluated to %T, want bool", v)
	}
	return b, nil
}

func celValToGo(v ref.Val) any {
	if v == nil || types.IsUnknownOrError(v) {
		return nil
	}
	switch x := v.Value().(type) {
	case map[ref.Val]ref.Val:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[fmt.Sprint(k.Value())] = celValToGo(val)
		}
		return m
	case []ref.Val:
		arr := make([]any, 0, len(x))
		for _, item := range x {
			arr = append(arr, celValToGo(item))
		}
		return arr
	default:
		return x
	}
}
