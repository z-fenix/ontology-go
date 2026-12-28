package expr

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func decimalEnv(t *testing.T) (*Env, map[string]any) {
	t.Helper()
	param := func(p spec.ParamType) *spec.ActionParam { return &spec.ActionParam{Type: p} }
	env, err := NewEnv(&spec.ActionType{
		Parameters: map[string]*spec.ActionParam{
			"account": param(spec.ParamType{Kind: spec.KindObjectRef, ObjectType: "Account"}),
			"amount":  param(spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDecimal}),
			"rate":    param(spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDouble}),
		},
		ParamOrder: []string{"account", "amount", "rate"},
	})
	if err != nil {
		t.Fatal(err)
	}
	amount, err := DecimalNumber("0.10")
	if err != nil {
		t.Fatal(err)
	}
	return env, map[string]any{"amount": amount, "rate": 0.2, "account": map[string]any{
		"balance": StoredDecimal("1234567890123456.78"), "small": StoredDecimal("20.00"), "large": StoredDecimal("100.00"),
		"none": StoredDecimal(nil), "sealed": StoredDecimal("cipher:v1:abc"), "note": "20.00", "count": int64(3), "score": 0.1}}
}

func TestDecimalExpressions(t *testing.T) {
	env, vars := decimalEnv(t)
	for expr, want := range map[string]any{ // an error matches the text "error: ..."
		// exact, whichever side the decimal is on
		`amount + 0.2 == 0.3`:                              true,
		`0.2 + amount == 0.3`:                              true,
		`amount + rate == 0.3`:                             true,
		`rate + rate + rate == 0.6`:                        false, // doubles stay doubles
		`0.1 >= amount && 0.1 <= amount && 0.1 == amount`:  true,
		`0.11 > amount && amount < 0.11 && amount != 0.11`: true,
		`amount * 3.0`:                                     json.Number("0.3"),
		`amount - 0.3`:                                     json.Number("-0.2"),
		`-amount`:                                          json.Number("-0.1"),
		`amount / 3.0 * 3.0 == amount`:                     true,
		`amount / 0.0 > 1.0`:                               "error: division by zero",
		`amount in [0.3, 0.1]`:                             true,
		`0.1 in [amount]`:                                  true,
		`amount in [0.3]`:                                  false,
		`[0.1, 0.2] == [amount, rate]`:                     true,
		`[0.1] == [amount, amount]`:                        false,
		`amount > 0.05 ? amount : 0.0`:                     json.Number("0.1"),
		`int(amount * 25.0)`:                               int64(2),
		`string(amount * 10000000.0)`:                      "1000000",

		// stored decimals are numbers next to numbers
		`account.balance - 0.78 == 1234567890123456.0`:        true,
		`account.large > account.small`:                       true, // as text, 100.00 is less than 20.00
		`account.large - account.small`:                       json.Number("80"),
		`account.small * account.count`:                       json.Number("60"),
		`account.small == 20.0 && 20 == account.small`:        true,
		`-account.small`:                                      json.Number("-20"),
		`double(account.balance) - 0.78`:                      json.Number("1234567890123456"),
		`account.score + account.score + account.score > 0.3`: true, // a double property

		// ... and the text that the API shows everywhere else
		`account.balance`:                               "1234567890123456.78",
		`account.small == "20.00"`:                      true,
		`account.small == account.note`:                 true,
		`"20.00" == account.small`:                      true,
		`account.small in ["20.00"]`:                    true,
		`account.small != ""`:                           true,
		`"CNY " + account.small`:                        "CNY 20.00",
		`account.small + " CNY"`:                        "20.00 CNY",
		`size(account.small)`:                           int64(5),
		`account.small.matches("^[0-9.]+$")`:            true,
		`string(account.small)`:                         "20.00",
		`account.none == null && account.small != null`: true,
		`account.sealed`:                                "cipher:v1:abc",
		`amount == null || amount == true`:              "error: found no matching overload for '_==_' applied to '(double, bool)'",
		`amount == dyn("0.10")`:                         false,
		`account.none < amount`:                         "error: no such overload",
	} {
		got, err := evalExpr(env, vars, expr)
		if text, ok := want.(string); ok && strings.HasPrefix(text, "error: ") {
			if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(text, "error: ")) {
				t.Errorf("%s = %v, %v; want %s", expr, got, err, text)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s = %T %v, %v; want %T %v", expr, got, got, err, want, want)
		}
	}
}

func evalExpr(env *Env, vars map[string]any, src string) (any, error) {
	prg, err := env.Compile(src)
	if err != nil {
		return nil, err
	}
	v, err := prg.Eval(vars)
	if err != nil {
		return nil, err
	}
	return plainValue(v.Value()), nil
}

func TestDecimalsInTemplates(t *testing.T) {
	env, vars := decimalEnv(t)
	big, err := DecimalNumber(json.Number("12345678.90"))
	if err != nil {
		t.Fatal(err)
	}
	vars["amount"] = big
	for template, want := range map[string]string{
		`{{amount}}`:              `12345678.9`,
		`{{account.small}}`:       `"20.00"`,
		`pay {{amount}} CNY`:      `"pay 12345678.9 CNY"`,
		`{{ [amount, rate] }}`:    `[12345678.9,0.2]`,
		`of {{account.balance}}`:  `"of 1234567890123456.78"`,
		`{{ {"total": amount} }}`: ``, // JSON has no form for a CEL map; unchanged
	} {
		v, err := ParseTemplate(template).Render(env, vars)
		if err != nil {
			t.Errorf("%s: %v", template, err)
			continue
		}
		if got, err := json.Marshal(v); want != "" && (err != nil || string(got) != want) {
			t.Errorf("%s = %s, %v; want %s", template, got, err, want)
		}
	}
	whole, err := ParseTemplate(`{{account}}`).Render(env, vars)
	if err != nil {
		t.Fatal(err)
	}
	if m := whole.(map[string]any); m["balance"] != "1234567890123456.78" || m["count"] != int64(3) {
		t.Errorf("whole object = %#v", m)
	}
}

func TestDecimalExpressionsKeepTheCostLimit(t *testing.T) {
	env, vars := decimalEnv(t)
	items := make([]any, 200)
	for i := range items {
		items[i] = StoredDecimal(fmt.Sprintf("%d.50", i))
	}
	vars["account"].(map[string]any)["items"] = items
	if got, err := evalExpr(env, vars, `account.items.exists(x, x == 199.5)`); err != nil || got != true {
		t.Errorf("exists = %v, %v", got, err)
	}
	if _, err := evalExpr(env, vars, `account.items.all(x, account.items.all(y, x + y >= 0.0))`); err == nil || !strings.Contains(err.Error(), "cost limit") {
		t.Errorf("err = %v, want the cost limit to be exceeded", err)
	}
}
