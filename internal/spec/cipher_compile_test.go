package spec

import (
	"fmt"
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
