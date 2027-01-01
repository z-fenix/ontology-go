package expr

import (
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/functions"
	"github.com/google/cel-go/common/operators"
	"github.com/google/cel-go/common/stdlib"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/common/types/traits"
	"github.com/google/cel-go/interpreter"

	"github.com/acme/ontology/internal/platform/decimal"
)

// CEL has no decimal type. Expressions are checked as if decimals were doubles, and evaluated with the values below, so
// that comparisons and arithmetic with an amount are exact. The numbers they meet, such as the literal 0.06, count as
// the decimal number they are written as.

// decimalNumber is a decimal parameter, or the result of a calculation with decimals.
type decimalNumber struct{ rat *big.Rat }

// decimalText is a stored decimal property. The API and templates show it as text, with all its decimal places, and so
// does an expression that uses it as text.
type decimalText struct {
	types.String
	rat *big.Rat
}

// DecimalNumber returns the variable for a decimal parameter with value v, which may be text or a number.
func DecimalNumber(v any) (any, error) {
	r, err := decimal.Of(v)
	if err != nil {
		return nil, err
	}
	return decimalNumber{r}, nil
}

// StoredDecimal returns the variable for a decimal property with value v. What is not a decimal, such as null or the
// ciphertext of an encrypted property, is returned as it is.
func StoredDecimal(v any) any {
	n, err := decimal.Number(v)
	if err != nil {
		return v
	}
	r, _ := decimal.Of(n)
	return decimalText{types.String(n), r}
}

func (d decimalNumber) double() types.Double {
	f, _ := d.rat.Float64()
	return types.Double(f)
}

func (d decimalNumber) ConvertToNative(t reflect.Type) (any, error) {
	return d.double().ConvertToNative(t)
}

func (d decimalNumber) ConvertToType(t ref.Type) ref.Val {
	switch t {
	case types.DoubleType:
		return d
	case types.StringType:
		return types.String(decimal.Format(d.rat))
	case types.IntType:
		if i := new(big.Int).Quo(d.rat.Num(), d.rat.Denom()); i.IsInt64() { // truncates, like a double
			return types.Int(i.Int64())
		}
		return types.NewErr("integer overflow")
	}
	return d.double().ConvertToType(t)
}

func (d decimalNumber) Equal(other ref.Val) ref.Val  { return types.Bool(equalValues(d, other)) }
func (d decimalNumber) Type() ref.Type               { return types.DoubleType }
func (d decimalNumber) Value() any                   { return json.Number(decimal.Format(d.rat)) }
func (d decimalNumber) MarshalJSON() ([]byte, error) { return json.Marshal(d.Value()) }

func (d decimalText) ConvertToType(t ref.Type) ref.Val {
	if t == types.DoubleType || t == types.IntType {
		return decimalNumber{d.rat}.ConvertToType(t)
	}
	return d.String.ConvertToType(t)
}

func (d decimalText) Equal(other ref.Val) ref.Val  { return types.Bool(equalValues(d, other)) }
func (d decimalText) MarshalJSON() ([]byte, error) { return json.Marshal(d.Value()) }

func isDecimal(v ref.Val) bool {
	switch v.(type) {
	case decimalNumber, decimalText:
		return true
	}
	return false
}

// rational returns the value of a number.
func rational(v ref.Val) (*big.Rat, bool) {
	switch x := v.(type) {
	case decimalNumber:
		return x.rat, true
	case decimalText:
		return x.rat, true
	case types.Int:
		return new(big.Rat).SetInt64(int64(x)), true
	case types.Uint:
		return new(big.Rat).SetUint64(uint64(x)), true
	case types.Double:
		return decimal.FromFloat(float64(x))
	}
	return nil, false
}

// decimalOperands returns the values of two numbers of which at least one is a decimal.
func decimalOperands(l, r ref.Val) (x, y *big.Rat, ok bool) {
	if !isDecimal(l) && !isDecimal(r) {
		return nil, nil, false
	}
	x, okX := rational(l)
	y, okY := rational(r)
	return x, y, okX && okY
}

// standard returns the CEL value that a decimal stands for next to something that is not a number.
func standard(v ref.Val) ref.Val {
	switch x := v.(type) {
	case decimalNumber:
		return x.double()
	case decimalText:
		return x.String
	}
	return v
}

func equalValues(l, r ref.Val) bool {
	if x, y, ok := decimalOperands(l, r); ok {
		return x.Cmp(y) == 0
	}
	a, isList := l.(traits.Lister)
	b, both := r.(traits.Lister)
	if !isList || !both {
		return types.Equal(standard(l), standard(r)) == types.True
	}
	if a.Size() != b.Size() {
		return false
	}
	for i := types.Int(0); i < a.Size().(types.Int); i++ {
		if !equalValues(a.Get(i), b.Get(i)) {
			return false
		}
	}
	return true
}

func calculate(function string, x, y *big.Rat) ref.Val {
	switch function {
	case operators.Add:
		return decimalNumber{new(big.Rat).Add(x, y)}
	case operators.Subtract:
		return decimalNumber{new(big.Rat).Sub(x, y)}
	case operators.Multiply:
		return decimalNumber{new(big.Rat).Mul(x, y)}
	case operators.Divide:
		if y.Sign() == 0 {
			return types.NewErr("division by zero")
		}
		return decimalNumber{new(big.Rat).Quo(x, y)}
	case operators.Less:
		return types.Bool(x.Cmp(y) < 0)
	case operators.LessEquals:
		return types.Bool(x.Cmp(y) <= 0)
	case operators.Greater:
		return types.Bool(x.Cmp(y) > 0)
	case operators.GreaterEquals:
		return types.Bool(x.Cmp(y) >= 0)
	}
	return types.NewErr("no such overload: %s", function)
}

// standardOperators holds what CEL does with operands that are not decimals.
var standardOperators = func() map[string]*functions.Overload {
	out := map[string]*functions.Overload{}
	for _, name := range []string{operators.Add, operators.Subtract, operators.Multiply, operators.Divide, operators.Negate,
		operators.Less, operators.LessEquals, operators.Greater, operators.GreaterEquals, operators.In} {
		for _, fn := range stdlib.Functions() {
			if fn.Name() != name {
				continue
			}
			bindings, err := fn.Bindings()
			if err != nil {
				panic(fmt.Sprintf("CEL operator %s: %v", name, err))
			}
			for _, b := range bindings {
				if b.Operator == name {
					out[name] = b
				}
			}
		}
		if out[name] == nil {
			panic("CEL has no operator " + name)
		}
	}
	return out
}()

func callStandard(function string, args ...ref.Val) ref.Val {
	op := standardOperators[function]
	if op.OperandTrait == 0 || args[0].Type().HasTrait(op.OperandTrait) {
		if len(args) == 1 && op.Unary != nil {
			return op.Unary(args[0])
		}
		if len(args) == 2 && op.Binary != nil {
			return op.Binary(args[0], args[1])
		}
	}
	return types.NewErr("no such overload: %s", function)
}

// decimalCall evaluates an operator whose operands may turn out to be decimals.
type decimalCall struct{ interpreter.InterpretableCall }

func (c decimalCall) Eval(vars interpreter.Activation) ref.Val {
	args := make([]ref.Val, len(c.Args()))
	for i, arg := range c.Args() {
		args[i] = arg.Eval(vars)
	}
	for _, v := range args {
		if types.IsUnknownOrError(v) {
			return v
		}
	}
	return types.LabelErrNode(c.ID(), c.apply(args))
}

func (c decimalCall) apply(args []ref.Val) ref.Val {
	function := c.Function()
	if len(args) == 1 {
		if x, ok := rational(args[0]); ok && isDecimal(args[0]) {
			return decimalNumber{new(big.Rat).Neg(x)}
		}
		return callStandard(function, args[0])
	}
	l, r := args[0], args[1]
	switch function {
	case operators.Equals:
		if isDecimal(l) || isDecimal(r) || l.Type() == types.ListType {
			return types.Bool(equalValues(l, r))
		}
		return types.Equal(l, r)
	case operators.NotEquals:
		return types.Bool(!equalValues(l, r))
	case operators.In:
		if list, ok := r.(traits.Lister); ok {
			for i := types.Int(0); i < list.Size().(types.Int); i++ {
				if equalValues(l, list.Get(i)) {
					return types.True
				}
			}
			return types.False
		}
	default:
		if x, y, ok := decimalOperands(l, r); ok {
			return calculate(function, x, y)
		}
	}
	return callStandard(function, standard(l), standard(r))
}

// exactDecimals makes the operators of a program calculate exactly with decimals.
func exactDecimals() cel.ProgramOption {
	return cel.CustomDecorator(func(i interpreter.Interpretable) (interpreter.Interpretable, error) {
		call, ok := i.(interpreter.InterpretableCall)
		if !ok {
			return i, nil
		}
		if _, known := standardOperators[call.Function()]; known || call.Function() == operators.Equals || call.Function() == operators.NotEquals {
			return decimalCall{call}, nil
		}
		return i, nil
	})
}

// plainValue replaces CEL ref.Val wrappers and internal decimal wrappers with plain Go/JSON values.
func plainValue(v any) any {
	if rv, ok := v.(ref.Val); ok {
		if rv == nil || rv == types.NullValue {
			return nil
		}
		return plainValue(rv.Value())
	}
	switch x := v.(type) {
	case decimalNumber:
		return x.Value()
	case decimalText:
		return x.Value()
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = plainValue(item)
		}
		return out
	case map[ref.Val]ref.Val:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[fmt.Sprint(plainValue(k))] = plainValue(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = plainValue(item)
		}
		return out
	case []ref.Val:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = plainValue(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = plainValue(item)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = item
		}
		return out
	}
	return v
}
