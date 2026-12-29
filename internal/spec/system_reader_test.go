package spec

import (
	"fmt"
	"strings"
	"testing"
)

func systemReaderFiles(systemReader string) map[string]string {
	return map[string]string{
		"ontology.yaml": `ontology:
  apiName: finance
  displayName: Finance
  connectors:
    erp_pg: { kind: postgres, dsnRef: "vault://erp" }
  cipherChannels:
    - apiName: pii
`,
		"objects.yaml": `objectTypes:
  - apiName: Invoice
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      number: string
      status: string
      embedding: { type: vector(4) }
      taxId: { type: string, cipher: { channel: pii } }
      duplicates: { type: integer, derived: { expr: { op: add, args: [{ literal: 1 }, { literal: 1 }] } } }
  - apiName: LedgerRow
    primaryKey: id
    titleProperty: id
    datasource: { connector: erp_pg, table: public.ledger, mode: VIRTUAL }
    properties:
      id: { type: string, required: true }
`,
		"actions.yaml": `actionTypes:
  - apiName: register
    parameters:
      number: { type: string, required: true }
    function:
      runtime: finance_fn
      ref: register
` + systemReader,
	}
}

func TestSystemReaderNamesAnAccountAndEveryProperty(t *testing.T) {
	for name, c := range map[string]struct{ reader, refused string }{
		"valid":            {reader: "{ principalId: svc-check, objectTypes: { Invoice: [number, status, id] } }"},
		"no account":       {reader: "{ objectTypes: { Invoice: [number] } }", refused: "service account is required"},
		"blank account":    {reader: `{ principalId: " ", objectTypes: { Invoice: [number] } }`, refused: "service account is required"},
		"no types":         {reader: "{ principalId: svc-check }", refused: "at least one object type"},
		"unknown type":     {reader: "{ principalId: svc-check, objectTypes: { Invoce: [number] } }", refused: `unknown object type "Invoce"`},
		"virtual type":     {reader: "{ principalId: svc-check, objectTypes: { LedgerRow: [id] } }", refused: "is virtual"},
		"no properties":    {reader: "{ principalId: svc-check, objectTypes: { Invoice: [] } }", refused: "list the properties"},
		"all properties":   {reader: `{ principalId: svc-check, objectTypes: { Invoice: ["*"] } }`, refused: `no property "*"`},
		"unknown property": {reader: "{ principalId: svc-check, objectTypes: { Invoice: [nummber] } }", refused: `no property "nummber"`},
		"listed twice":     {reader: "{ principalId: svc-check, objectTypes: { Invoice: [number, number] } }", refused: "listed twice"},
		"encrypted":        {reader: "{ principalId: svc-check, objectTypes: { Invoice: [taxId] } }", refused: "is encrypted"},
		"derived":          {reader: "{ principalId: svc-check, objectTypes: { Invoice: [duplicates] } }", refused: "computed by queries"},
		"vector":           {reader: "{ principalId: svc-check, objectTypes: { Invoice: [embedding] } }", refused: "is a vector"},
		"misspelt key":     {reader: "{ principal: svc-check, principalId: svc-check, objectTypes: { Invoice: [number] } }", refused: "principal"},
	} {
		t.Run(name, func(t *testing.T) {
			_, diags := compileMap(t, systemReaderFiles("      systemReader: "+c.reader+"\n"))
			var found []string
			for _, d := range diags {
				if d.Severity == SevError {
					found = append(found, d.Code+": "+d.Message)
				}
			}
			got := strings.Join(found, "; ")
			if c.refused == "" && got != "" || c.refused != "" && !strings.Contains(got, c.refused) {
				t.Errorf("errors %q, want %q", got, c.refused)
			}
			if c.refused != "" && name != "misspelt key" && !strings.HasPrefix(got, "AT017") {
				t.Errorf("errors %q, want AT017", got)
			}
		})
	}
}

func TestSystemReaderIsNotForReadOnlyFunctions(t *testing.T) {
	files := systemReaderFiles("")
	files["functions.yaml"] = `functionTypes:
  - apiName: countInvoices
    parameters: { number: { type: string } }
    output: { type: long }
    function:
      runtime: finance_fn
      ref: countInvoices
      systemReader: { principalId: svc-check, objectTypes: { Invoice: [number] } }
`
	if _, diags := compileMap(t, files); !diags.HasErrors(false) || !strings.Contains(fmt.Sprint(diags), "systemReader") {
		t.Errorf("diagnostics %v", diags)
	}
}

func TestDiffShowsWhatAFunctionReadsAsAServiceAccount(t *testing.T) {
	compile := func(reader string) *CompiledOntology {
		if reader != "" {
			reader = "      systemReader: " + reader + "\n"
		}
		ont, diags := compileMap(t, systemReaderFiles(reader))
		if diags.HasErrors(false) {
			t.Fatal(diags)
		}
		return ont
	}
	none := compile("")
	number := compile("{ principalId: svc-check, objectTypes: { Invoice: [number] } }")
	both := compile("{ principalId: svc-check, objectTypes: { Invoice: [number, status] } }")
	reordered := compile("{ principalId: svc-check, objectTypes: { Invoice: [status, number] } }")
	other := compile("{ principalId: svc-other, objectTypes: { Invoice: [number] } }")
	without := compile("{ principalId: svc-check, objectTypes: { Invoice: [number] } }")
	delete(without.ActionTypes, "register")
	for name, c := range map[string]struct {
		before, after *CompiledOntology
		want          string
	}{
		"added":             {none, number, "reads as service account svc-check: Invoice(number)"},
		"more properties":   {number, both, "Invoice(number, status)"},
		"fewer properties":  {both, number, "Invoice(number)"},
		"another account":   {number, other, "reads as service account svc-other: Invoice(number)"},
		"removed":           {number, none, "no longer reads as a service account"},
		"with a new action": {without, number, "reads as service account svc-check: Invoice(number)"},
		"same":              {both, both, ""},
		"another order":     {both, reordered, ""},
	} {
		var got []string
		for _, ch := range Diff(c.before, c.after).Changes {
			if ch.Kind == ChangeSystemReader {
				got = append(got, ch.Path+" "+ch.Detail)
				if ch.Breaking {
					t.Errorf("%s: breaking", name)
				}
			}
		}
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "actionTypes.register.function.systemReader ") || !strings.HasSuffix(got[0], c.want)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
