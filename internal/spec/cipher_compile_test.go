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
