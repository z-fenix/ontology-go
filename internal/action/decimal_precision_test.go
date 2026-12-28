package action

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

// Amounts beyond the 15 significant digits that a binary floating-point number is sure to keep.
const (
	largeAmount = "99999999999999.99"
	hugeAmount  = "1234567890123456.78"
	largeCount  = "9007199254740993" // 2^53 + 1
)

func compileMoneyOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: money_test\n  displayName: Money\n")},
		"objects/account.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Account
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    balance: "decimal(20,2)"
    frozen: "decimal(20,2)"
    units: long
`)},
		"actions/money.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: openAccount
    parameters:
      id: { type: string, required: true }
      amount: { type: decimal, required: true }
      units: { type: long, required: false, default: 0 }
    rules:
      - createObject:
          objectType: Account
          set: { id: "{{id}}", balance: "{{amount}}", units: "{{units}}" }
  - apiName: setBalance
    parameters:
      account: { type: objectRef<Account>, required: true }
      amount: { type: decimal, required: true }
    rules:
      - modifyObject:
          object: "{{account}}"
          set: { balance: "{{amount}}" }
  - apiName: closeAccount
    parameters:
      account: { type: objectRef<Account>, required: true }
    rules:
      - deleteObject: { object: "{{account}}" }
  - apiName: setBalanceApproved
    parameters:
      account: { type: objectRef<Account>, required: true }
      amount: { type: decimal, required: true }
    approval:
      stages:
        - { name: review, approverGroups: ["approvers"], minApprovals: 1 }
    rules:
      - modifyObject:
          object: "{{account}}"
          set: { balance: "{{amount}}" }
  - apiName: withdraw
    parameters:
      account: { type: objectRef<Account>, required: true }
      amount: { type: decimal, required: true, constraints: { min: 0.01, max: 99999999999999.98 } }
    submissionCriteria:
      - expr: "amount <= account.balance - account.frozen"
        message: "insufficient balance"
    rules:
      - modifyObject:
          object: "{{account}}"
          set: { balance: "{{account.balance - amount}}" }
  - apiName: bookFunction
    parameters:
      account: { type: objectRef<Account>, required: true }
      amount: { type: decimal, required: true }
    function: { runtime: money_fn, ref: book }
`)},
	}
	loaded, d := spec.LoadFS(files, "mem")
	if d.HasErrors(false) {
		t.Fatalf("load: %v", d)
	}
	ont, d := spec.Compile(loaded)
	if d.HasErrors(false) {
		t.Fatalf("compile: %v", d)
	}
	ont.Version = 1
	return ont
}

func moneyEngine(t *testing.T, account map[string]any) (*Engine, *fakeCommitter) {
	t.Helper()
	acc := obj("Account", "A-1", account)
	c := &fakeCommitter{}
	return &Engine{Ontologies: fakeOnt{compileMoneyOntology(t)}, Authz: fakeAuthz{}, Committer: c,
		Objects: &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{acc.Ref: acc}}}, c
}

func moneyRequest(action string, amount any) ApplyRequest {
	return ApplyRequest{ActionType: action, Actor: user, Mode: ModeApply,
		Parameters: map[string]any{"account": "A-1", "amount": amount}}
}

func TestDecimalParametersKeepEveryDigit(t *testing.T) {
	for _, amount := range []string{"0.30", largeAmount, hugeAmount, "-" + hugeAmount} {
		for _, form := range []any{json.Number(amount), amount} {
			t.Run(fmt.Sprintf("%T %v", form, form), func(t *testing.T) {
				e, c := moneyEngine(t, map[string]any{"id": "A-1", "balance": "1.00"})
				if _, err := e.Apply(context.Background(), moneyRequest("setBalance", form)); err != nil {
					t.Fatal(err)
				}
				wantDecimal(t, c.commits[0].Edits[0].Changes["balance"], amount)
			})
		}
	}
}

func TestMalformedDecimalParametersAreRefused(t *testing.T) {
	for _, amount := range []any{"", "abc", "1/3", "0x10", "1_000", "NaN", "Infinity", "1e999999999", json.Number("1e999999999"), true} {
		e, c := moneyEngine(t, map[string]any{"id": "A-1", "balance": "1.00"})
		_, err := e.Apply(context.Background(), moneyRequest("setBalance", amount))
		if err == nil || code(t, err) != "INVALID_PARAMETER" || len(c.commits) != 0 {
			t.Errorf("amount %v: err = %v, commits = %d; want INVALID_PARAMETER", amount, err, len(c.commits))
		}
	}
}

func TestFunctionsExchangeExactDecimals(t *testing.T) {
	for name, form := range map[string]func(string) any{
		"returned as text":   func(s string) any { return s },
		"returned as number": func(s string) any { return json.Number(s) },
	} {
		t.Run(name, func(t *testing.T) {
			e, c := moneyEngine(t, map[string]any{"id": "A-1", "balance": hugeAmount})
			var sent any
			mountActionSDK(t, e, "money_fn", "book", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
				sent = req.Params["amount"]
				return []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", ExpectedVersion: &req.Objects["account"].Version,
					Changes: map[string]any{"balance": form(largeAmount)}}}, nil
			})
			if _, err := e.Apply(context.Background(), moneyRequest("bookFunction", hugeAmount)); err != nil {
				t.Fatal(err)
			}
			if sent != json.Number(hugeAmount) {
				t.Errorf("the function received %T %v, want the number %s", sent, sent, hugeAmount)
			}
			wantDecimal(t, c.commits[0].Edits[0].Changes["balance"], largeAmount)
		})
	}
}

// Python functions tell 100 from 100.0, so a whole amount goes to them as 100 however it was submitted.
func TestFunctionsReceiveDecimalsWithoutTrailingZeros(t *testing.T) {
	e, _ := moneyEngine(t, map[string]any{"id": "A-1", "balance": "1.00"})
	var sent any
	mountActionSDK(t, e, "money_fn", "book", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
		sent = req.Params["amount"]
		return nil, functionsdk.Reject("STOP", "seen")
	})
	for submitted, want := range map[any]json.Number{"100.00": "100", json.Number("100.50"): "100.5", 100.0: "100", json.Number("1.5e3"): "1500"} {
		if _, err := e.Apply(context.Background(), moneyRequest("bookFunction", submitted)); err == nil || code(t, err) != "STOP" {
			t.Fatalf("%v: %v", submitted, err)
		}
		if sent != want {
			t.Errorf("submitted %v, the function received %v, want %v", submitted, sent, want)
		}
	}
}

func TestDecimalConditionsAndArithmeticAreExact(t *testing.T) {
	for _, tc := range []struct{ balance, frozen, amount, left string }{ // left empty: refused
		{"0.30", "0.10", "0.20", "0.10"},
		{"100.00", "0.00", "20.00", "80"}, // compared as text, 100.00 is less than 20.00
		{"20.00", "0.00", "100.00", ""},
		{hugeAmount, "0.00", "0.01", "1234567890123456.77"},
		{"10000000000000.01", "0.00", "10000000000000.02", ""},
	} {
		e, c := moneyEngine(t, map[string]any{"id": "A-1", "balance": tc.balance, "frozen": tc.frozen})
		_, err := e.Apply(context.Background(), moneyRequest("withdraw", tc.amount))
		if tc.left == "" {
			if err == nil || code(t, err) != "SUBMISSION_CRITERIA_FAILED" {
				t.Errorf("%+v: err = %v, want SUBMISSION_CRITERIA_FAILED", tc, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%+v: %v", tc, err)
			continue
		}
		wantDecimal(t, c.commits[0].Edits[0].Changes["balance"], tc.left)
	}
}

func TestDecimalLimitsAreExact(t *testing.T) {
	e, _ := moneyEngine(t, map[string]any{"id": "A-1", "balance": hugeAmount, "frozen": "0.00"})
	if _, err := e.Apply(context.Background(), moneyRequest("withdraw", "99999999999999.98")); err != nil {
		t.Errorf("the maximum itself: %v", err)
	}
	for _, amount := range []string{largeAmount, "0.0099999999999999999999"} {
		if _, err := e.Apply(context.Background(), moneyRequest("withdraw", amount)); err == nil || code(t, err) != "INVALID_PARAMETER" {
			t.Errorf("%s: err = %v, want INVALID_PARAMETER", amount, err)
		}
	}
}

func TestImportedDecimalsKeepEveryDigit(t *testing.T) {
	p := &spec.ActionParam{APIName: "amount", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDecimal}}
	v, err := coerceImportCell(p, "1,234,567,890,123,456.78")
	if err != nil {
		t.Fatal(err)
	}
	wantDecimal(t, v, hugeAmount)
}

// wantDecimal checks that v is a number or a text of exactly the value want, not a floating-point number.
func wantDecimal(t *testing.T, v any, want string) {
	t.Helper()
	switch v.(type) {
	case string, json.Number:
	default:
		t.Errorf("got %T %v, want exactly %s", v, v, want)
		return
	}
	if !sameDecimal(fmt.Sprint(v), want) {
		t.Errorf("got %v, want %s", v, want)
	}
}

func sameDecimal(a, b string) bool {
	x, ok1 := new(big.Rat).SetString(a)
	y, ok2 := new(big.Rat).SetString(b)
	return ok1 && ok2 && x.Cmp(y) == 0
}
