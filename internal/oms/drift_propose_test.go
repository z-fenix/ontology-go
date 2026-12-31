package oms

import (
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestDriftWideningsHaveACastMigration(t *testing.T) {
	types := []string{"string", "uuid", "boolean", "integer", "long", "double", "decimal(10,2)", "decimal(18,4)", "date", "timestamp"}
	proposed := 0
	for _, from := range types {
		for _, to := range types {
			if !isCompatibleTypeWidening(from, to) {
				continue
			}
			proposed++
			f, err := spec.ParseTypeRef(from)
			if err != nil {
				t.Fatal(err)
			}
			g, err := spec.ParseTypeRef(to)
			if err != nil {
				t.Fatal(err)
			}
			if !spec.WideningCast(f, g) {
				t.Errorf("%s to %s is proposed, but castProperty does not support it", from, to)
			}
		}
	}
	if proposed == 0 || !isCompatibleTypeWidening("integer", "long") {
		t.Errorf("%d widenings are proposed", proposed)
	}
}
