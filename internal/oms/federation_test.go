package oms

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestEvaluateCrossOntologyImpactsDetectsExportRemovalsAndTypeDrifts(t *testing.T) {
	mainOnt := &spec.CompiledOntology{
		APIName: "enterprise_core",
		Version: 2,
		Exports: &spec.OntologyExports{
			ValueTypes:       []string{"CostCenterCode"},
			SharedProperties: []string{"orgUnitCode"},
			InterfaceTypes:   []string{"CostBearing"},
			ObjectTypes:      []string{"CostCenter"},
		},
		ValueTypes: map[string]*spec.ValueType{
			"CostCenterCode": {APIName: "CostCenterCode", BaseType: spec.TString},
		},
		SharedProperties: map[string]*spec.SharedProperty{
			"orgUnitCode": {APIName: "orgUnitCode", Type: spec.TypeRef{Base: spec.TString}},
		},
		InterfaceTypes: map[string]*spec.InterfaceType{
			"CostBearing": {
				APIName:       "CostBearing",
				PropertyOrder: []string{"costCenterId"},
				Properties: map[string]*spec.Property{
					"costCenterId": {APIName: "costCenterId", Type: spec.TypeRef{Base: spec.TString}, Required: true},
				},
			},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"CostCenter": {
				APIName:    "CostCenter",
				PrimaryKey: "id",
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
				},
			},
		},
	}

	downstream := []OntologyImportRef{
		{
			ConsumerOntology: "supply_ops",
			ConsumerVersion:  5,
			ProviderOntology: "enterprise_core",
			Alias:            "core",
			MinVersion:       1,
			ReferencedAssets: ReferencedExportAssets{
				ValueTypes:       []string{"CostCenterCode"},
				SharedProperties: []string{"orgUnitCode"},
				InterfaceTypes:   []string{"CostBearing"},
				ObjectTypes:      []string{"CostCenter"},
			},
		},
	}

	// Compatible branch passes cleanly.
	if impacts := evaluateCrossOntologyImpacts(mainOnt, mainOnt, downstream); len(impacts) != 0 {
		t.Fatalf("expected 0 impacts for identical exports, got %+v", impacts)
	}

	// Removing CostCenter from exports and changing CostCenterCode baseType breaks supply_ops.
	brokenBranch := &spec.CompiledOntology{
		APIName: "enterprise_core",
		Version: 3,
		Exports: &spec.OntologyExports{
			ValueTypes:       []string{"CostCenterCode"},
			SharedProperties: []string{"orgUnitCode"},
			InterfaceTypes:   []string{"CostBearing"},
			ObjectTypes:      nil, // CostCenter removed!
		},
		ValueTypes: map[string]*spec.ValueType{
			"CostCenterCode": {APIName: "CostCenterCode", BaseType: spec.TInteger},
		},
		SharedProperties: mainOnt.SharedProperties,
		InterfaceTypes:   mainOnt.InterfaceTypes,
		ObjectTypes:      mainOnt.ObjectTypes,
	}
	impacts := evaluateCrossOntologyImpacts(mainOnt, brokenBranch, downstream)
	if len(impacts) != 1 || impacts[0].ConsumerOntology != "supply_ops" || len(impacts[0].Reasons) != 2 {
		t.Fatalf("expected 1 impacted consumer with 2 reasons, got %+v", impacts)
	}
	joined := strings.Join(impacts[0].Reasons, " | ")
	if !strings.Contains(joined, `objectType "CostCenter" removed from exports`) || !strings.Contains(joined, `valueType "CostCenterCode" baseType changed`) {
		t.Fatalf("unexpected impact reasons: %s", joined)
	}
}
