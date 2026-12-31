//go:build integration

package objstore

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
)

// allStoredTypes adds a property of every type that has a column to Aircraft and to the join table of aircraftParts.
func allStoredTypes(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	ont := loadExample(t)
	ac, lt := ont.ObjectTypes["Aircraft"], ont.LinkTypes["aircraftParts"]
	for i, typ := range []spec.TypeRef{
		{Base: spec.TString}, {Base: spec.TUUID}, {Base: spec.TInteger}, {Base: spec.TLong}, {Base: spec.TDouble},
		{Base: spec.TDecimal}, {Base: spec.TDecimal, Precision: 14, Scale: 2}, {Base: spec.TBoolean}, {Base: spec.TDate},
		{Base: spec.TTimestamp}, {Base: spec.TGeoPoint}, {Base: spec.TGeoShape}, {Base: spec.TAttachment},
		{Base: spec.TArray, Elem: &spec.TypeRef{Base: spec.TString}}, {Base: spec.TStruct}, {Base: spec.TTimeSeries},
		{Base: spec.TMediaReference},
	} {
		name := fmt.Sprintf("stored%d", i)
		ac.Properties[name] = &spec.Property{APIName: name, Type: typ}
		ac.PropertyOrder = append(ac.PropertyOrder, name)
		lt.Properties[name] = &spec.Property{APIName: name, Type: typ}
		lt.PropertyOrder = append(lt.PropertyOrder, name)
	}
	return ont
}

func execAll(ctx context.Context, pool *pgxpool.Pool, stmts []string) error {
	for _, stmt := range stmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// Every type is recognized in the columns that it creates, whether the table is new or not.
func TestIntegrationAddedColumnsKeepTheirType(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	all := allStoredTypes(t)
	add, err := PlanDDL(ont, all)
	if err != nil {
		t.Fatal(err)
	}
	first, err := GenerateDDL(all)
	if err != nil {
		t.Fatal(err)
	}
	for name, stmts := range map[string][]string{"new properties": add, "first version": first} {
		for _, start := range []string{"without the columns", "with the columns"} {
			if start == "without the columns" {
				if _, err := pool.Exec(ctx, `DROP SCHEMA obj CASCADE`); err != nil {
					t.Fatal(err)
				}
				base, err := GenerateDDL(ont)
				if err != nil {
					t.Fatal(err)
				}
				if err := execAll(ctx, pool, base); err != nil {
					t.Fatal(err)
				}
			}
			if err := execAll(ctx, pool, stmts); err != nil {
				t.Errorf("%s, table %s: %v", name, start, err)
			}
		}
	}
}

func TestIntegrationColumnTypeConflictNamesEveryProperty(t *testing.T) {
	ctx, pool, _, _ := setup(t)
	all := allStoredTypes(t)
	stmts, err := GenerateDDL(all)
	if err != nil {
		t.Fatal(err)
	}
	if err := execAll(ctx, pool, stmts); err != nil {
		t.Fatal(err)
	}
	ac := all.ObjectTypes["Aircraft"]
	for name, typ := range map[string]spec.TypeRef{
		"stored0":  {Base: spec.TUUID},                             // was text
		"stored6":  {Base: spec.TDecimal, Precision: 14, Scale: 3}, // was numeric(14,2)
		"stored11": {Base: spec.TGeoPoint},                         // was geometry(Geometry,4326)
	} {
		ac.Properties[name].Type = typ
	}
	if stmts, err = GenerateDDL(all); err != nil {
		t.Fatal(err)
	}
	err = execAll(ctx, pool, stmts)
	msg, ok := ColumnTypeConflict(err)
	if !ok {
		t.Fatalf("err = %v, want a column type conflict", err)
	}
	for _, want := range []string{"Aircraft.stored0 (needs UUID)", "Aircraft.stored6 (needs NUMERIC(14,3))", "Aircraft.stored11 (needs GEOGRAPHY(Point, 4326))"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message = %q, want it to contain %q", msg, want)
		}
	}
	if strings.Count(msg, "needs") != 3 {
		t.Errorf("message = %q, want 3 properties", msg)
	}
}
