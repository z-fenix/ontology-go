// Package decimal reads and writes decimal numbers exactly. They travel as text or json.Number and are calculated with
// as big.Rat, so that an amount never passes through binary floating point.
package decimal

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

// MaxDigits bounds the digits of a number, written without an exponent. It is the highest precision that a PostgreSQL
// column can declare, and keeps 1e999999999 from taking up all memory.
const MaxDigits = 1000

// inexactDigits is how many decimal places are written of a quotient that has no end, such as 1/3.
const inexactDigits = 40

var (
	reDecimal    = regexp.MustCompile(`^[+-]?(?:([0-9]+)(?:\.([0-9]*))?|\.([0-9]+))(?:[eE]([+-]?[0-9]+))?$`)
	reJSONNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?$`)
)

// Parse reads a decimal number, with or without an exponent.
func Parse(s string) (*big.Rat, error) {
	m := reDecimal.FindStringSubmatch(s)
	if m == nil {
		return nil, fmt.Errorf("expected decimal, got %.40q", s)
	}
	exp := 0
	if m[4] != "" {
		var err error
		if exp, err = strconv.Atoi(m[4]); err != nil || exp < -MaxDigits || exp > MaxDigits {
			return nil, fmt.Errorf("decimal %.40q has more than %d digits", s, MaxDigits)
		}
	}
	if len(m[1])+len(m[2])+len(m[3])+max(exp, -exp) > MaxDigits {
		return nil, fmt.Errorf("decimal %.40q has more than %d digits", s, MaxDigits)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("expected decimal, got %.40q", s)
	}
	return r, nil
}

// Format writes r without an exponent and without trailing zeros. Only a quotient without an end is rounded, half away
// from zero.
func Format(r *big.Rat) string {
	digits, exact := r.FloatPrec()
	if exact {
		return r.FloatString(digits)
	}
	return strings.TrimRight(r.FloatString(inexactDigits), "0")
}

// FromFloat returns the shortest decimal number that reads back as f, which is the one a person wrote: 0.1 is 1/10.
// ok is false when f is infinite or not a number.
func FromFloat(f float64) (r *big.Rat, ok bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, false
	}
	return new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
}

// FromNumber returns the value of a Go or JSON number. Text is not a number; use Parse.
func FromNumber(v any) (r *big.Rat, ok bool) {
	switch x := v.(type) {
	case json.Number:
		r, err := Parse(x.String())
		return r, err == nil
	case int:
		return new(big.Rat).SetInt64(int64(x)), true
	case int32:
		return new(big.Rat).SetInt64(int64(x)), true
	case int64:
		return new(big.Rat).SetInt64(x), true
	case float32:
		return new(big.Rat).SetString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	case float64:
		return FromFloat(x)
	}
	return nil, false
}

// Of returns the value of a number or of the text of one.
func Of(v any) (*big.Rat, error) {
	switch x := v.(type) {
	case string:
		return Parse(x)
	case json.Number:
		return Parse(x.String())
	}
	r, ok := FromNumber(v)
	if !ok {
		return nil, fmt.Errorf("expected decimal, got %v", v)
	}
	return r, nil
}

// Number converts a number, or the text of one, to a JSON number with the same value. Trailing zeros of a text are kept.
func Number(v any) (json.Number, error) {
	r, err := Of(v)
	if err != nil {
		return "", err
	}
	if text := fmt.Sprint(v); reJSONNumber.MatchString(text) {
		return json.Number(text), nil
	}
	return json.Number(Format(r)), nil
}
