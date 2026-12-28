package decimal

import (
	"encoding/json"
	"math"
	"math/big"
	"strings"
	"testing"
)

func TestNumberKeepsTheValue(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want string // empty: refused
	}{
		{"1234567890123456.78", "1234567890123456.78"}, {json.Number("100.00"), "100.00"}, {"-0.10", "-0.10"},
		{"+5", "5"}, {".5", "0.5"}, {"5.", "5"}, {"007.50", "7.5"}, {"1.5e3", "1500"}, {"25e-4", "0.0025"},
		{0.1, "0.1"}, {float32(0.1), "0.1"}, {int64(math.MaxInt64), "9223372036854775807"}, {7, "7"}, {1e21, "1000000000000000000000"},
		{strings.Repeat("9", MaxDigits), strings.Repeat("9", MaxDigits)},
		{"", ""}, {".", ""}, {"-", ""}, {"1/3", ""}, {"0x10", ""}, {"1_000", ""}, {" 1", ""}, {"1\n", ""}, {"NaN", ""}, {"Inf", ""},
		{"1e999999999", ""}, {"1e-99999999999999999999", ""}, {strings.Repeat("9", MaxDigits+1), ""},
		{math.NaN(), ""}, {math.Inf(1), ""}, {true, ""}, {nil, ""},
	} {
		got, err := Number(tc.in)
		if string(got) != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("Number(%.30v) = %.30q, %v; want %.30q", tc.in, got, err, tc.want)
		}
	}
}

func TestFormatRoundsOnlyEndlessQuotients(t *testing.T) {
	for _, tc := range []struct {
		r    *big.Rat
		want string
	}{
		{big.NewRat(1, 8), "0.125"}, {big.NewRat(-300, 1), "-300"}, {big.NewRat(0, 1), "0"},
		{big.NewRat(2, 3), "0." + strings.Repeat("6", 39) + "7"},
	} {
		if got := Format(tc.r); got != tc.want {
			t.Errorf("Format(%v) = %s, want %s", tc.r, got, tc.want)
		}
	}
}
