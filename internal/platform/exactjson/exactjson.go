// Package exactjson decodes JSON without changing its numbers. encoding/json turns every number of an untyped value into
// a float64, which has no room for a large amount or a long integer.
package exactjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/platform/decimal"
)

// Unmarshal is json.Unmarshal, except that a number in an untyped value that a float64 would change is a json.Number.
// All other numbers are float64 as usual.
func Unmarshal(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after the JSON value")
	}
	restoreFloats(reflect.ValueOf(v))
	return nil
}

func number(n json.Number) any {
	f, err := n.Float64()
	if err != nil {
		return n
	}
	if len(n) <= 15 && !strings.ContainsAny(n.String(), "eE") { // a float64 keeps 15 significant digits
		return f
	}
	exact, err := decimal.Parse(n.String())
	if err != nil {
		return n
	}
	if back, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64)); ok && back.Cmp(exact) == 0 {
		return f
	}
	return n
}

// restoreFloats replaces the json.Numbers in the untyped values that v holds.
func restoreFloats(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			restoreFloats(v.Elem())
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				restoreFloats(v.Field(i))
			}
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := range v.Len() {
			restoreFloats(v.Index(i))
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			item := reflect.New(v.Type().Elem()).Elem()
			item.Set(v.MapIndex(key))
			restoreFloats(item)
			v.SetMapIndex(key, item)
		}
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		if n, ok := v.Interface().(json.Number); ok {
			if v.CanSet() {
				v.Set(reflect.ValueOf(number(n)))
			}
			return
		}
		restoreFloats(v.Elem())
	}
}
