package spec

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestCompileCipherChannelsAndOT043Validation(t *testing.T) {
	validOnt := `
ontology:
  apiName: secure_ops
  displayName: Secure Ops
  cipherChannels:
    - apiName: piiVault
      displayName: PII Vault
      defaultMaskPattern: last4
`
	validObj := `
objectType:
  apiName: Technician
  displayName: Technician
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    nationalId:
      type: string
      sensitivity: RESTRICTED
      cipher:
        channel: piiVault
    contactEmail:
      type: string
      cipher:
        channel: piiVault
        maskPattern: email
`
	files, loadDiags := LoadFS(fstest.MapFS{
		"ontology.yaml":     &fstest.MapFile{Data: []byte(validOnt)},
		"objects/tech.yaml": &fstest.MapFile{Data: []byte(validObj)},
	}, "test")
	if loadDiags.HasErrors(false) {
		t.Fatalf("load valid cipher spec: %v", loadDiags)
	}
	ont, diags := Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid cipher spec, got errors: %v", diags)
	}
	ch := ont.CipherChannels["piiVault"]
	if ch == nil || ch.DefaultMaskPattern != CipherMaskLast4 || !ch.EffectiveRequireJustification() {
		t.Fatalf("unexpected cipherChannel: %+v", ch)
	}
	prop := ont.ObjectTypes["Technician"].Properties["nationalId"]
	if prop.Cipher == nil || prop.Cipher.Channel != "piiVault" || prop.Cipher.EffectiveMaskPattern() != CipherMaskLast4 {
		t.Fatalf("expected inherited last4 maskPattern, got %+v", prop.Cipher)
	}
	if prop.Indexable() {
		t.Fatal("cipher property must never be indexable")
	}

	// Verify OT043 rejections: unknown channel, non-string type, primaryKey/titleProperty, search.textFields, vector derivedFrom
	badObj := `
objectType:
  apiName: BadEntity
  primaryKey: id
  titleProperty: title
  search:
    enabled: true
    textFields: [secretCode]
  properties:
    id:
      type: string
      required: true
      cipher: { channel: piiVault }
    title:
      type: string
      cipher: { channel: piiVault }
    secretCode:
      type: string
      cipher: { channel: piiVault }
    secretNum:
      type: integer
      cipher: { channel: unknownChan, maskPattern: badpat }
    emb:
      type: vector(4)
      derivedFrom: secretCode
`
	badFiles, badLoad := LoadFS(fstest.MapFS{
		"ontology.yaml":    &fstest.MapFile{Data: []byte(validOnt)},
		"objects/bad.yaml": &fstest.MapFile{Data: []byte(badObj)},
	}, "test")
	if badLoad.HasErrors(false) {
		t.Fatalf("load bad cipher spec: %v", badLoad)
	}
	_, badDiags := Compile(badFiles)
	ot043 := 0
	for _, d := range badDiags {
		if d.Code == "OT043" {
			ot043++
		}
	}
	if ot043 < 6 {
		t.Fatalf("expected >= 6 OT043 diagnostics, got %d: %v", ot043, badDiags)
	}
	if !strings.Contains(fmt.Sprint(badDiags), "unknownChan") {
		t.Fatalf("expected unknownChan in diagnostics: %v", badDiags)
	}
}

// Rules on rows read the stored ciphertext, so that one with != or NOT would let every row through.
func TestRowRulesCannotReferToEncryptedProperties(t *testing.T) {
	compile := func(policy, property, expr string) Diagnostics {
		t.Helper()
		files, load := LoadFS(fstest.MapFS{
			"ontology.yaml": {Data: []byte("ontology:\n  apiName: secure_ops\n  displayName: Secure Ops\n  cipherChannels:\n    - apiName: piiVault\n")},
			"shared.yaml":   {Data: []byte("sharedProperties:\n  - apiName: sealedUnit\n    type: string\n    cipher: { channel: piiVault }\n")},
			"case.yaml": {Data: []byte("objectType:\n  apiName: Case\n  primaryKey: id\n  titleProperty: id\n  properties:\n" +
				"    id: { type: string, required: true }\n    owner: { type: string }\n    unit: " + property + "\n" +
				"  " + policy + ":\n    rules:\n      - expr: \"" + expr + "\"\n")},
		}, "test")
		if load.HasErrors(false) {
			t.Fatalf("load: %v", load)
		}
		_, diags := Compile(files)
		return slices.DeleteFunc(diags, func(d Diagnostic) bool { return d.Severity != SevError })
	}
	encrypted := map[string]string{
		"own cipher":             "{ type: string, cipher: { channel: piiVault } }",
		"cipher of shared field": "{ sharedProperty: sealedUnit }",
	}
	for _, policy := range []string{"restrictedView", "writePolicy"} {
		for name, property := range encrypted {
			for _, expr := range []string{"unit != 'BLACK'", "owner == actor.id OR NOT unit == 'BLACK'", "actor.department == unit"} {
				diags := compile(policy, property, expr)
				if len(diags) != 1 || diags[0].Code != "OT043" || !strings.Contains(diags[0].Message, "Case.unit") {
					t.Errorf("%s on a property with %s, %q: got %v, want one OT043 about Case.unit", policy, name, expr, diags)
				}
			}
			if diags := compile(policy, property, "owner == actor.id"); diags.HasErrors(false) {
				t.Errorf("%s that does not refer to the property with %s: %v", policy, name, diags)
			}
		}
		if diags := compile(policy, "{ type: string }", "unit != 'BLACK'"); diags.HasErrors(false) {
			t.Errorf("%s on a property without cipher: %v", policy, diags)
		}
	}
}

// Conditions of actions read the stored ciphertext too: an approval that depends on one would never be asked for.
func TestActionConditionsCannotReferToEncryptedProperties(t *testing.T) {
	compile := func(object, action string) Diagnostics {
		t.Helper()
		files, load := LoadFS(fstest.MapFS{
			"ontology.yaml":   {Data: []byte("ontology:\n  apiName: secure_ops\n  displayName: Secure Ops\n  cipherChannels:\n    - apiName: piiVault\n")},
			"interfaces.yaml": {Data: []byte("interfaceType:\n  apiName: Tracked\n  properties:\n    level: { type: string }\n")},
			"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: caseSuspect
    from: { objectType: Case, apiName: suspect, cardinality: ONE }
    to: { objectType: Person, apiName: cases, cardinality: MANY }
    foreignKey: { on: Case, property: suspectId }
`)},
			"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Person
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      phone: { type: string, cipher: { channel: piiVault } }
      city: { type: string }
  - apiName: Case
    primaryKey: id
    titleProperty: id
    implements: [Tracked]
    authz: { fgaType: case` + object + ` }
    properties:
      id: { type: string, required: true }
      level: { type: string, cipher: { channel: piiVault } }
      phone: { type: string }
      suspectId: { type: string }
`)},
			"action.yaml": {Data: []byte(`
actionType:
  apiName: closeCase
  parameters:
    case: { type: objectRef<Case>, required: true }
    others: { type: objectRefList<Case> }
    thing: { type: "objectRef<@Tracked>" }
    level: { type: string }
  rules:
    - modifyObject: { object: "{{case}}", set: { level: "{{level}}" } }
` + action)},
		}, "test")
		if load.HasErrors(false) {
			t.Fatalf("load: %v", load)
		}
		_, diags := Compile(files)
		return slices.DeleteFunc(diags, func(d Diagnostic) bool { return d.Severity != SevError })
	}
	criterion := func(expr string) string {
		return "  submissionCriteria:\n    - { expr: \"" + expr + "\", message: no }\n"
	}
	approval := func(field string) string {
		return "  approval:\n    " + field + "\n    stages:\n      - { name: lead, approverGroups: [leads] }\n"
	}
	for name, tc := range map[string]struct{ object, action, property string }{
		"criterion":               {action: criterion("case.level != 'SECRET'"), property: "Case.level"},
		"criterion through link":  {action: criterion("case.suspect.phone.startsWith('139')"), property: "Person.phone"},
		"criterion on a list":     {action: criterion("others.all(o, o.level == 'OPEN')"), property: "Case.level"},
		"criterion on interface":  {action: criterion("thing.level == 'OPEN'"), property: "Case.level"},
		"approval condition":      {action: approval("when: \"case.level == 'SECRET'\""), property: "Case.level"},
		"approver from property":  {action: "  approval:\n    stages:\n      - { name: lead, approverFromProperty: case.level }\n", property: "Case.level"},
		"approver through a link": {action: "  approval:\n    stages:\n      - { name: lead, approverFromProperty: case.suspect.phone }\n", property: "Person.phone"},
		"state machine":           {object: " }\n    stateMachine: { property: level, initial: OPEN, transitions: [{ from: OPEN, to: DONE }]", property: "level"},
		"authz tuple":             {object: ", tuples: [{ relation: unit, target: \"unit:{{level}}\" }]", property: "level"},
	} {
		diags := compile(tc.object, tc.action)
		if len(diags) != 1 || diags[0].Code != "OT043" || !strings.Contains(diags[0].Message, tc.property) {
			t.Errorf("%s: got %v, want one OT043 about %s", name, diags, tc.property)
		}
	}
	for name, action := range map[string]string{
		"parameter of the same name": criterion("level != '' && level.size() < 9"),
		"property of the same name":  criterion("case.phone != ''"),
		"other type through a link":  criterion("case.suspect.city == 'BJ' && others.all(o, o.phone != '')"),
		"text that looks like it":    criterion("case.phone != 'case.level'"),
		"approval":                   approval("when: \"case.phone == '110' || level == 'SECRET'\""),
	} {
		if diags := compile("", action); len(diags) != 0 {
			t.Errorf("%s: %v", name, diags)
		}
	}
}
