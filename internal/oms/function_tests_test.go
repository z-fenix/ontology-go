package oms

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const testedTypesYAML = `objectTypes:
  - apiName: Pump
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      hours: { type: integer }
      rate: { type: "decimal(10,2)" }
      builtOn: { type: date }
      seenAt: { type: timestamp }
      note: { type: string }
`

const testedExpressionsYAML = `functionTypes:
  - apiName: whoAsks
    output: string
    expression: "caller.kind + ' ' + caller.id"
  - apiName: whichOrg
    output: string
    expression: "caller.orgId"
  - apiName: rolesOfCaller
    output: integer
    expression: "size(caller.groups) + size(caller.roles) + size(caller.markings)"
  - apiName: inMinutes
    parameters: { hours: { type: double, required: true } }
    output: double
    expression: "convertUnit(hours, 'h', 'min')"
  - apiName: echoRate
    parameters: { rate: { type: "decimal(10,2)", required: true } }
    output: "decimal(10,2)"
    expression: rate
  - apiName: echoDay
    parameters: { day: { type: date, required: true } }
    output: date
    expression: day
  - apiName: hoursOf
    parameters: { pump: { type: "objectRef<Pump>", required: true } }
    output: integer
    expression: "pump.hours"
  - apiName: noteOf
    parameters: { pump: { type: "objectRef<Pump>", required: true } }
    output: string
    expression: "pump.note == null ? 'none' : pump.note"
  - apiName: builtOn
    parameters: { pump: { type: "objectRef<Pump>", required: true } }
    output: date
    expression: "pump.builtOn"
  - apiName: totalHours
    parameters: { pumps: { type: "objectRefList<Pump>", required: true } }
    output: integer
    expression: "pumps[0].hours + pumps[1].hours"
  - apiName: atMost
    parameters: { count: { type: integer, required: true, constraints: { max: 5 } } }
    output: integer
    expression: count
  - apiName: textAsNumber
    output: integer
    expression: "'many'"
`

// runTested runs the tests of ont as it was compiled, and as the database returns it.
func runTested(t *testing.T, ont *spec.CompiledOntology, check func(t *testing.T, results map[string]FunctionTestCaseResult)) {
	raw, err := json.Marshal(ont)
	if err != nil {
		t.Fatal(err)
	}
	var stored spec.CompiledOntology
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for name, ont := range map[string]*spec.CompiledOntology{"compiled": ont, "stored": &stored} {
		t.Run(name, func(t *testing.T) {
			res, err := NewService(nil).RunFunctionContractTests(tenant.WithOrg(context.Background(), "org-7"), ont, MainBranch, nil)
			if err != nil {
				t.Fatal(err)
			}
			check(t, byTestName(res))
		})
	}
}

func compileTested(t *testing.T, functions, tests string) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml":  {Data: []byte("ontology:\n  apiName: mro\n")},
		"types.yaml":     {Data: []byte(testedTypesYAML)},
		"functions.yaml": {Data: []byte(functions)},
		"tests.yaml":     {Data: []byte("functionTests:\n" + tests)},
	}, "mem")
	ont, cd := spec.Compile(files)
	if ld.HasErrors(false) || cd.HasErrors(false) {
		t.Fatalf("%v %v", ld, cd)
	}
	return ont
}

func byTestName(res *FunctionTestSuiteResult) map[string]FunctionTestCaseResult {
	out := map[string]FunctionTestCaseResult{}
	for _, r := range res.Results {
		out[r.APIName] = r
	}
	return out
}

func TestContractTestsEvaluateExpressionsAsForACaller(t *testing.T) {
	const pumps = `mockObjects: { Pump: [ { id: P-1, hours: 7, builtOn: 2026-07-01 }, { id: P-2, hours: 5, note: old } ] }`
	tests := `  - { apiName: caller, functionType: whoAsks, expect: { output: USER function-contract-test } }
  - { apiName: org, functionType: whichOrg, expect: { output: org-7 } }
  - { apiName: noRoles, functionType: rolesOfCaller, expect: { output: 0 } }
  - { apiName: unit, functionType: inMinutes, inputs: { hours: 1.5 }, expect: { output: 90 } }
  - { apiName: wholeHours, functionType: inMinutes, inputs: { hours: 2 }, expect: { output: 120 } }
  - { apiName: decimal, functionType: echoRate, inputs: { rate: 12.5 }, expect: { output: 12.50 } }
  - { apiName: day, functionType: echoDay, inputs: { day: 2026-07-01 }, expect: { output: 2026-07-01 } }
  - { apiName: quotedDay, functionType: echoDay, inputs: { day: "2026-07-01" }, expect: { output: "2026-07-01" } }
  - { apiName: object, functionType: hoursOf, inputs: { pump: P-1 }, ` + pumps + `, expect: { output: 7 } }
  - { apiName: missingValue, functionType: noteOf, inputs: { pump: P-1 }, ` + pumps + `, expect: { output: none } }
  - { apiName: storedDay, functionType: builtOn, inputs: { pump: P-1 }, ` + pumps + `, expect: { output: 2026-07-01 } }
  - { apiName: list, functionType: totalHours, inputs: { pumps: [P-1, P-2] }, ` + pumps + `, expect: { output: 12 } }
  - { apiName: unknownObject, functionType: hoursOf, inputs: { pump: P-9 }, ` + pumps + `, expect: { errorCode: OBJECT_NOT_FOUND } }
  - { apiName: tooMany, functionType: atMost, inputs: { count: 6 }, expect: { errorCode: INVALID_PARAMETER } }
  - { apiName: wrongType, functionType: textAsNumber, expect: { errorCode: FUNCTION_INVALID_OUTPUT } }
  - { apiName: noValue, functionType: hoursOf, inputs: { pump: P-3 }, mockObjects: { Pump: [ { id: P-3 } ] }, expect: { errorCode: FUNCTION_INVALID_OUTPUT } }
`
	runTested(t, compileTested(t, testedExpressionsYAML, tests), func(t *testing.T, results map[string]FunctionTestCaseResult) {
		if len(results) != 16 {
			t.Errorf("%d tests ran", len(results))
		}
		for name, r := range results {
			if !r.Passed {
				t.Errorf("%s: %s", name, r.FailureReason)
			}
		}
	})
}

func TestContractTestsFailWithAReason(t *testing.T) {
	functions := `functionTypes:
  - apiName: hoursOf
    parameters: { pump: { type: "objectRef<Pump>", required: true } }
    output: integer
    expression: "pump.hours"
  - apiName: summary
    kind: llm
    parameters: { text: { type: string, required: true } }
    output: string
    llm:
      model: { provider: openai, name: m }
      promptVersion: v1
      prompt: { system: Summarize., template: "{{text}}" }
  - apiName: remote
    output: integer
    function: { runtime: typescript, ref: remote }
  - apiName: setOf
    parameters: { pumps: { type: "objectSet<Pump>", required: true } }
    output: integer
    expression: "1"
`
	tests := `  - { apiName: wrongOutput, functionType: hoursOf, inputs: { pump: P-1 }, mockObjects: { Pump: [ { id: P-1, hours: 7 } ] }, expect: { output: 8 } }
  - { apiName: badExpectation, functionType: hoursOf, inputs: { pump: P-1 }, mockObjects: { Pump: [ { id: P-1, hours: 7 } ] }, expect: { output: many } }
  - { apiName: badMock, functionType: hoursOf, inputs: { pump: P-1 }, mockObjects: { Pump: [ { id: P-1, hours: many } ] }, expect: { output: 7 } }
  - { apiName: unknownProperty, functionType: hoursOf, inputs: { pump: P-1 }, mockObjects: { Pump: [ { id: P-1, hour: 7 } ] }, expect: { errorCode: FUNCTION_INVALID_OUTPUT } }
  - { apiName: model, functionType: summary, inputs: { text: x }, expect: { output: x } }
  - { apiName: noRuntimes, functionType: remote, expect: { output: 1 } }
  - { apiName: savedSet, functionType: setOf, inputs: { pumps: { ref: { objectSetId: s-1 } } }, expect: { output: 1 } }
`
	runTested(t, compileTested(t, functions, tests), func(t *testing.T, results map[string]FunctionTestCaseResult) {
		for name, reason := range map[string]string{
			"wrongOutput":     "want 8, got 7",
			"badExpectation":  "expect.output does not match",
			"badMock":         "mockObjects.Pump[0].hours",
			"unknownProperty": `no property "hour"`,
			"model":           "calls a language model",
			"noRuntimes":      "no access to function runtimes",
			"savedSet":        "saved object set",
		} {
			r, ran := results[name]
			if !ran || r.Passed || !strings.Contains(r.FailureReason, reason) {
				t.Errorf("%s: %+v, want a failure with %q", name, r, reason)
			}
		}
	})
}

func parseWhere(t *testing.T, raw string) *objstore.Where {
	t.Helper()
	if raw == "" {
		return nil
	}
	var w objstore.Where
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		t.Fatal(err)
	}
	return &w
}

func parseOrder(s string) []objstore.OrderBy {
	field, direction, ok := strings.Cut(s, " ")
	if !ok {
		return nil
	}
	return []objstore.OrderBy{{Field: field, Direction: direction}}
}

func TestMockObjectsAreSearchedLikeStoredOnes(t *testing.T) {
	ont := compileTested(t, testedExpressionsYAML, "  - { apiName: org, functionType: whichOrg, expect: { output: x } }\n")
	mocks, err := newMockObjects(ont, map[string][]map[string]any{"Pump": {
		{"id": "P-3", "hours": 5, "rate": "10.00", "builtOn": "2026-03-01"},
		{"id": "P-1", "hours": 7, "rate": "9.50", "builtOn": "2026-01-01"},
		{"id": "P-2", "rate": "9.50"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		where, order string
		want         []string
	}{
		{"", "", []string{"P-1", "P-2", "P-3"}},
		{`{"eq":{"field":"rate","value":"9.5"}}`, "", []string{"P-1", "P-2"}},
		{`{"gte":{"field":"builtOn","value":"2026-02-01"}}`, "", []string{"P-3"}},
		{"", "hours asc", []string{"P-3", "P-1", "P-2"}},
		{"", "hours desc", []string{"P-1", "P-3", "P-2"}},
		{"", "rate desc", []string{"P-3", "P-1", "P-2"}}, // as numbers, not as text
	} {
		found, err := mocks.search("Pump", parseWhere(t, c.where), parseOrder(c.order))
		if err != nil {
			t.Errorf("%s %s: %v", c.where, c.order, err)
		}
		var got []string
		for _, o := range found {
			got = append(got, o.Ref.PK)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s %s: got %v, want %v", c.where, c.order, got, c.want)
		}
	}
	if _, err := mocks.search("Pump", parseWhere(t, `{"eq":{"field":"hour","value":1}}`), nil); err == nil {
		t.Error("a condition on an unknown property is accepted")
	}
	if _, err := mocks.search("Pump", nil, parseOrder("hour asc")); err == nil {
		t.Error("an order by an unknown property is accepted")
	}
}
