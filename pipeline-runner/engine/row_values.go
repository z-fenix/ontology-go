package engine

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/duckdb/duckdb-go/v2"
)

// rowReader returns a function that reads the values of the current row.
func rowReader(rows *sql.Rows) (func() ([]any, error), error) {
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	normalize := make([]func(any) any, len(types))
	for i, t := range types {
		normalize[i] = normalizerOf(t.DatabaseTypeName())
	}
	return func() ([]any, error) {
		values, into := make([]any, len(types)), make([]any, len(types))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		for i, v := range values {
			values[i] = normalize[i](v)
		}
		return values, nil
	}, nil
}

// normalizerOf returns normalizeScanValue for the values of a type, given by its name in the driver. Some values do not
// tell what they are without it: the driver returns UUIDs as bytes, like a BLOB, and times of day as a time in year 1.
func normalizerOf(typ string) func(any) any {
	inner := strings.TrimSuffix(typ[strings.IndexByte(typ, '(')+1:], ")")
	switch {
	case typ == "UUID":
		return func(v any) any {
			var id duckdb.UUID
			if b, ok := v.([]byte); !ok || id.Scan(b) != nil {
				return v
			}
			return id.String()
		}
	case typ == "TIME", typ == "TIMETZ":
		return func(v any) any {
			t, ok := v.(time.Time)
			switch {
			case !ok:
				return v
			case typ == "TIMETZ":
				return t.Format("15:04:05.999999Z07:00")
			case t.Day() == 2:
				return "24:00:00"
			}
			return t.Format("15:04:05.999999")
		}
	case strings.HasSuffix(typ, "]"):
		element := nestedNormalizerOf(typ[:strings.LastIndexByte(typ, '[')])
		return func(v any) any {
			list, _ := v.([]any)
			for i := range list {
				list[i] = element(list[i])
			}
			return v
		}
	case strings.HasPrefix(typ, "STRUCT("):
		members := memberNormalizers(inner)
		return func(v any) any {
			fields, _ := v.(map[string]any)
			for name, value := range fields {
				fields[name] = members[name](value)
			}
			return v
		}
	case strings.HasPrefix(typ, "UNION("):
		members := memberNormalizers(inner)
		return func(v any) any {
			u, ok := v.(duckdb.Union)
			if !ok {
				return v
			}
			u.Value = members[u.Tag](u.Value)
			return u
		}
	case strings.HasPrefix(typ, "MAP("):
		// The driver refuses keys that it returns as bytes.
		key, value := cutType(inner, ',')
		keys, values := nestedNormalizerOf(key), nestedNormalizerOf(strings.TrimSpace(value))
		return func(v any) any {
			m, ok := v.(duckdb.OrderedMap)
			if !ok {
				return v
			}
			var normalized duckdb.OrderedMap
			for _, key := range m.Keys() {
				value, _ := m.Get(key)
				normalized.Set(keys(key), values(value))
			}
			return normalized
		}
	}
	return normalizeScanValue
}

// nestedNormalizerOf is normalizerOf for values in others. A BLOB there stays bytes, which JSON has as base64.
func nestedNormalizerOf(typ string) func(any) any {
	normalize := normalizerOf(typ)
	return func(v any) any {
		if _, ok := v.([]byte); ok && typ != "UUID" {
			return v
		}
		return normalize(v)
	}
}

// memberNormalizers returns those of the members of a STRUCT or UNION, which are listed as "name" TYPE, "name" TYPE.
func memberNormalizers(list string) map[string]func(any) any {
	members := map[string]func(any) any{}
	for list != "" {
		var member string
		member, list = cutType(list, ',')
		name, typ := cutType(strings.TrimSpace(member), ' ')
		name = strings.TrimSuffix(strings.TrimPrefix(name, `"`), `"`)
		members[strings.ReplaceAll(name, `""`, `"`)] = nestedNormalizerOf(typ)
	}
	return members
}

// cutType cuts s around the first sep that is neither in parentheses nor in a quoted name.
func cutType(s string, sep byte) (before, after string) {
	depth, quoted := 0, false
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == sep && depth == 0:
			return s[:i], s[i+1:]
		}
	}
	return s, ""
}

// JSONText returns the text for a value that consists of others, in a column of text.
func JSONText(v any) string {
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(text.String(), "\n")
}
