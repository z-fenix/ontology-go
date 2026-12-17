package oms

import (
	"context"
	"os"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestGetLineageAndImpactFromMROExample(t *testing.T) {
	files, diags := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	if diags.HasErrors(false) {
		t.Fatalf("load example: %+v", diags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile example: %+v", diags)
	}
	ont.Version = 1

	svc := &Service{}
	full := svc.GetLineage(context.Background(), ont, "", "", 0)
	if len(full.Nodes) == 0 || len(full.Edges) == 0 {
		t.Fatalf("expected non-empty lineage graph for mro example, got %+v", full)
	}

	// Upstream from WorkOrder.tailNumber should include its datasource column.
	up := svc.GetLineage(context.Background(), ont, "prop:WorkOrder.tailNumber", "upstream", 2)
	hasDS := false
	for _, n := range up.Nodes {
		if n.Kind == spec.LineageNodeDatasourceColumn {
			hasDS = true
		}
	}
	if !hasDS {
		t.Fatalf("expected upstream datasource column for WorkOrder.tailNumber, got %+v", up.Nodes)
	}

	// Downstream from WorkOrder.tailNumber should include the FK link workOrderAircraft.
	down := svc.GetLineage(context.Background(), ont, "prop:WorkOrder.tailNumber", "downstream", 3)
	hasLink := false
	for _, n := range down.Nodes {
		if n.Kind == spec.LineageNodeLinkType {
			hasLink = true
		}
	}
	if !hasLink {
		t.Fatalf("expected downstream link type for WorkOrder.tailNumber, got %+v", down.Nodes)
	}
}
