package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// watermark is the column by which a source is read incrementally, and the highest value of it that was read before.
type watermark struct {
	column, value string
	hidden        bool // the source has the column, but does not list it
	lookback      lookback
}

// limits returns the start of the look-back and the watermark as SQL values to compare a column of type typ with.
func (w watermark) limits(ctx context.Context, db *sql.DB, typ string) (from, to string, err error) {
	if typ == nullType { // nothing to compare
		w.lookback = lookback{}
	}
	if w.lookback.on() && (orderedAsText(typ) || isTime(typ) != w.lookback.duration) {
		return "", "", NewAPIError(http.StatusBadRequest, "INVALID_WATERMARK_LOOKBACK",
			"watermarkLookback needs a duration such as 24h for a timestamp or date column, and a number for a numeric one: column %q has type %s", w.column, typ)
	}
	if w.value == "" {
		return "", "", nil
	}
	mismatch := NewAPIError(http.StatusBadRequest, "WATERMARK_TYPE_MISMATCH",
		"the watermark %q does not fit column %q, which has type %s: correct the watermark column or its value", w.value, w.column, typ)
	if scale, exact := decimalPlaces(typ); exact {
		number, ok := parseNumber(w.value)
		if !ok {
			return "", "", mismatch
		}
		// A cast would round 9.5 up to 10, and the row with 10 would be missed.
		to = roundDown(number, scale)
		if !w.lookback.on() {
			return to, to, nil
		}
		return roundDown(number.Sub(number, w.lookback.amount), scale), to, nil
	}
	literal := `'` + escLit(w.value) + `'`
	if orderedAsText(typ) {
		return literal, literal, nil
	}
	var fits bool
	if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT TRY_CAST(%s AS %s) IS NOT NULL`, literal, typ)).Scan(&fits); err != nil {
		return "", "", err
	}
	if !fits {
		return "", "", mismatch
	}
	to = fmt.Sprintf(`CAST(%s AS %s)`, literal, typ)
	switch {
	case !w.lookback.on():
		return to, to, nil
	case w.lookback.duration:
		return fmt.Sprintf(`(%s - INTERVAL '%s seconds')`, to, w.lookback), to, nil
	}
	return fmt.Sprintf(`(%s - CAST('%s' AS DOUBLE))`, to, w.lookback), to, nil
}

// lookback is how far below its watermark a run looks for rows that were written late: a duration for dates and
// timestamps, an amount for numbers. The format is that of internal/pipeline, which runs the other pipelines.
type lookback struct {
	amount   *big.Rat // seconds for a duration; nil without a look-back
	duration bool
}

var (
	reLookback      = regexp.MustCompile(`^(\d{1,15}(?:\.\d{1,9})?)([smhd]?)$`)
	lookbackSeconds = map[string]int64{"": 1, "s": 1, "m": 60, "h": 3600, "d": 86400}
)

func parseLookback(s string) (lookback, error) {
	if s = strings.TrimSpace(s); s == "" {
		return lookback{}, nil
	}
	m := reLookback.FindStringSubmatch(s)
	if m == nil {
		return lookback{}, NewAPIError(http.StatusBadRequest, "INVALID_WATERMARK_LOOKBACK",
			"watermarkLookback %q is neither a duration such as 90m, 24h or 7d nor a number", s)
	}
	amount, _ := new(big.Rat).SetString(m[1])
	if amount.Sign() == 0 {
		return lookback{}, nil
	}
	return lookback{amount: amount.Mul(amount, new(big.Rat).SetInt64(lookbackSeconds[m[2]])), duration: m[2] != ""}, nil
}

func (l lookback) on() bool { return l.amount != nil }

// covers reports whether what was recorded with l is complete for o.
func (l lookback) covers(o lookback) bool {
	return !o.on() || l.on() && l.duration == o.duration && l.amount.Cmp(o.amount) >= 0
}

func (l lookback) String() string { return l.amount.FloatString(9) }

// nullType is the type of a column of JSON rows that has no values.
const nullType = `"NULL"`

// isTime reports whether typ is one of the types for dates and timestamps.
func isTime(typ string) bool { return typ == "DATE" || strings.HasPrefix(typ, "TIMESTAMP") }

// orderedAsText reports whether the values of a type are compared as text: all but numbers, dates and timestamps.
func orderedAsText(typ string) bool {
	_, exact := decimalPlaces(typ)
	return !exact && !isTime(typ) && typ != "DOUBLE" && typ != "FLOAT"
}

// sortKey returns the expression that the values of a column of type typ are compared by.
func sortKey(name, typ string) string {
	if orderedAsText(typ) {
		return fmt.Sprintf(`CAST(%s AS VARCHAR)`, qIdent(name))
	}
	return qIdent(name)
}

var reDecimal = regexp.MustCompile(`^DECIMAL\(\d+,(\d+)\)$`)

// decimalPlaces returns how many digits after the point a type for exact numbers has.
func decimalPlaces(typ string) (scale int, exact bool) {
	switch typ {
	case "TINYINT", "SMALLINT", "INTEGER", "BIGINT", "HUGEINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT", "UHUGEINT", "BIGNUM":
		return 0, true
	}
	m := reDecimal.FindStringSubmatch(typ)
	if m == nil {
		return 0, false
	}
	scale, err := strconv.Atoi(m[1])
	return scale, err == nil
}

var reNumber = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d{1,3})?$`)

func parseNumber(s string) (*big.Rat, bool) {
	if s = strings.TrimSpace(s); !reNumber.MatchString(s) {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

// roundDown returns the highest number with at most scale digits after the point that is not higher than number.
func roundDown(number *big.Rat, scale int) string {
	unit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	units := new(big.Rat).Mul(number, new(big.Rat).SetInt(unit))
	down := new(big.Int).Div(units.Num(), units.Denom()) // rounds down, as the denominator is positive
	return new(big.Rat).SetFrac(down, unit).FloatString(scale)
}

type tableColumn struct{ name, typ string }

func columnsOf(ctx context.Context, db *sql.DB, relation string) ([]tableColumn, error) {
	rows, err := db.QueryContext(ctx, `SELECT column_name, column_type FROM (DESCRIBE SELECT * FROM `+relation+`)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tableColumn
	for rows.Next() {
		var c tableColumn
		if err := rows.Scan(&c.name, &c.typ); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// columnType returns the type of a column of relation, or "" if there is no such column.
func columnType(ctx context.Context, db *sql.DB, relation, name string) (string, error) {
	columns, err := columnsOf(ctx, db, relation)
	for _, c := range columns {
		if strings.EqualFold(c.name, name) {
			return c.typ, err
		}
	}
	return "", err
}

// isRefusal reports whether err says that a watermark does not fit, not that a query failed.
func isRefusal(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr)
}
