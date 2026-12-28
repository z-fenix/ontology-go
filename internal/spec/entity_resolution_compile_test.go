package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestEntityResolutionCompileOT039(t *testing.T) {
	goodFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mdm_good
  displayName: MDM Good
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: name
    entityResolution:
      enabled: true
      threshold: 0.72
      matchFields:
        - property: code
          weight: 0.5
          matcher: exact
        - property: name
          weight: 0.4
        - property: taxId
          weight: 0.1
          matcher: levenshtein
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      name: { type: string, required: true }
      taxId: string
`)},
	}
	files, diags := spec.LoadFS(goodFS, ".")
	if diags.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", diags)
	}
	compiled, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", cdiags)
	}
	er := compiled.ObjectTypes["Supplier"].EntityResolution
	if er == nil || !er.Enabled || er.Threshold != 0.72 || len(er.MatchFields) != 3 {
		t.Fatalf("unexpected entityResolution: %+v", er)
	}
	if er.MatchFields[1].Matcher != "trigram" {
		t.Fatalf("expected default matcher trigram for string property, got %q", er.MatchFields[1].Matcher)
	}

	badFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mdm_bad
  displayName: MDM Bad
  connectors:
    ext_db:
      type: postgres
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: VirtualVendor
    primaryKey: id
    titleProperty: name
    datasource:
      connector: ext_db
      mode: VIRTUAL
      table: vendors
    entityResolution:
      enabled: true
      threshold: 1.5
      matchFields:
        - property: unknownProp
          weight: 0
          matcher: bogus
        - property: count
          weight: 0.5
          matcher: trigram
        - property: tags
          weight: 0.5
          matcher: exact
    properties:
      id: { type: string, required: true }
      name: string
      count: integer
      tags: array<string>
`)},
	}
	badFiles, badLoad := spec.LoadFS(badFS, ".")
	if badLoad.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", badLoad)
	}
	_, badDiags := spec.Compile(badFiles)
	ot039 := 0
	for _, d := range badDiags {
		if d.Code == "OT039" && d.Severity == spec.SevError {
			ot039++
		}
	}
	if ot039 < 5 {
		t.Fatalf("expected >=5 OT039 diagnostics, got %d: %v", ot039, badDiags)
	}
}

func TestEntityResolutionBlockingAndSurvivorshipOT045(t *testing.T) {
	goodFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mdm_scalable
  displayName: Scalable MDM
  connectors:
    erp_master:
      type: postgres
    crm_sync:
      type: postgres
  cipherChannels:
    - apiName: piiVault
      displayName: PII Vault
      defaultMaskPattern: last4
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: legalName
    datasources:
      - id: erp_master
        connector: erp_master
        table: erp_suppliers
        lifecycle: PRIMARY
        priority: 10
      - id: crm_sync
        connector: crm_sync
        table: crm_suppliers
        lifecycle: ENRICHMENT
        priority: 20
    entityResolution:
      enabled: true
      threshold: 0.78
      blockingKeys:
        - kind: EXACT
          property: countryCode
        - kind: NORMALIZED_PREFIX
          property: legalName
          prefixLength: 4
        - kind: TRIGRAM
          property: legalName
          minSimilarity: 0.4
      matchFields:
        - property: legalName
          matcher: jaro_winkler
          weight: 0.6
        - property: taxId
          matcher: exact
          weight: 0.4
      survivorship:
        defaultStrategy: MOST_RECENT_EDIT
        sourcePriority: [erp_master, crm_sync]
        properties:
          taxId:
            strategy: TARGET_PREFERRED
          creditLimit:
            strategy: SOURCE_PRIORITY
          bankAccount:
            strategy: NON_NULL
    properties:
      id: { type: string, required: true }
      countryCode: { type: string, required: true }
      legalName: { type: string, required: true }
      taxId: string
      creditLimit: double
      bankAccount:
        type: string
        cipher:
          channel: piiVault
`)},
	}
	files, diags := spec.LoadFS(goodFS, ".")
	if diags.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", diags)
	}
	compiled, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", cdiags)
	}
	er := compiled.ObjectTypes["Supplier"].EntityResolution
	if er == nil || len(er.BlockingKeys) != 3 || er.Survivorship == nil {
		t.Fatalf("unexpected entityResolution: %+v", er)
	}
	if er.MatchFields[0].Matcher != "jaro_winkler" {
		t.Fatalf("expected jaro_winkler matcher, got %q", er.MatchFields[0].Matcher)
	}
	if got := er.Survivorship.EffectiveStrategyFor("creditLimit"); got != spec.SurvivorshipSourcePriority {
		t.Fatalf("expected SOURCE_PRIORITY for creditLimit, got %q", got)
	}
	if got := er.Survivorship.EffectiveStrategyFor("legalName"); got != spec.SurvivorshipMostRecentEdit {
		t.Fatalf("expected MOST_RECENT_EDIT default, got %q", got)
	}

	badFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mdm_invalid
  displayName: Invalid MDM
  connectors:
    erp_master:
      type: postgres
  cipherChannels:
    - apiName: piiVault
      displayName: PII Vault
      defaultMaskPattern: full
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: legalName
    datasource:
      id: erp_master
      connector: erp_master
      table: suppliers
    entityResolution:
      enabled: true
      threshold: 0.78
      blockingKeys:
        - kind: NORMALIZED_PREFIX
          property: legalName
          prefixLength: 64
        - kind: TRIGRAM
          property: employeeCount
          minSimilarity: 1.5
        - kind: EXACT
          property: bankAccount
        - kind: BOGUS
          property: legalName
      matchFields:
        - property: bankAccount
          matcher: exact
          weight: 0.5
        - property: legalName
          matcher: jaro_winkler
          weight: 0.5
      survivorship:
        defaultStrategy: SOURCE_PRIORITY
        sourcePriority: [unknown_source]
        properties:
          id:
            strategy: TARGET_PREFERRED
          embedding:
            strategy: NON_NULL
          bankAccount:
            strategy: SOURCE_PRIORITY
    properties:
      id: { type: string, required: true }
      legalName: { type: string, required: true }
      employeeCount: integer
      embedding: vector<8>
      bankAccount:
        type: string
        cipher:
          channel: piiVault
`)},
	}
	badFiles, badLoad := spec.LoadFS(badFS, ".")
	if badLoad.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", badLoad)
	}
	_, badDiags := spec.Compile(badFiles)
	ot045 := 0
	for _, d := range badDiags {
		if d.Code == "OT045" && d.Severity == spec.SevError {
			ot045++
		}
	}
	if ot045 < 8 {
		t.Fatalf("expected >=8 OT045 diagnostics, got %d: %v", ot045, badDiags)
	}
}
