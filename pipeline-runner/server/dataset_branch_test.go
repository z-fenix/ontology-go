package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/acme/ontology/pipeline-runner/engine"
)

// numberedSnapshots takes the rows of any dataset and counts the snapshots.
type numberedSnapshots struct {
	engine.IcebergBackend
	last int64
}

func (n *numberedSnapshots) WriteRows(_ context.Context, _, _, _, _, _, _, _, _ string, _ []string, _ map[string]string, rows []map[string]any) (int64, int64, error) {
	n.last++
	return n.last, int64(len(rows)), nil
}

func TestRunsRecordTheSnapshotOfTheBranchTheyWriteLive(t *testing.T) {
	d := newDeployment(t)
	d.engine.Iceberg = &numberedSnapshots{last: 9007199254740992} // the first number that JSON readers round
	clean := func() { d.sql(`DELETE FROM pipeline.dataset WHERE name = 'branch_check'`) }
	clean()
	t.Cleanup(clean)
	for _, org := range []string{"default", "other"} {
		d.sql(`INSERT INTO pipeline.dataset (id, org_id, ontology, name, catalog_namespace, table_name)
VALUES ('dset_branch_` + org + `', '` + org + `', 'mro', 'branch_check', '` + org + `__mro', 'branch_check')`)
	}
	for i, branch := range []string{"", "staging", "main"} {
		id := "prun_branch_" + string(rune('a'+i))
		d.sql(`INSERT INTO pipeline.run (id, pipeline_id, ontology, pipeline_name, status) VALUES ('` + id + `', '` + pipelineID + `', 'mro', 'progress_check', 'QUEUED')`)
		job, err := json.Marshal(engine.JobRequest{RunID: id, OrgID: "default", Ontology: "mro", CatalogNamespace: "default__mro",
			Definition: engine.PipelineDefinition{ID: pipelineID, APIName: "progress_check", Ontology: "mro",
				Nodes: []engine.PipelineNode{
					{ID: "src", Kind: engine.NodeSource, Config: engine.NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
					{ID: "out", Kind: engine.NodeOutput, Config: engine.NodeConfig{TargetKind: "ICEBERG_DATASET", DatasetName: "branch_check", DatasetBranch: branch}},
				},
				Edges: []engine.PipelineEdge{{ID: "e1", Source: "src", Target: "out"}}}})
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.Post(d.runner.URL+"/v1/jobs", "application/json", bytes.NewReader(job))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		status := ""
		for range 600 {
			if status = d.text(`SELECT status FROM pipeline.run WHERE id = $1`, id); status != "QUEUED" && status != "RUNNING" {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if status != "SUCCEEDED" {
			t.Fatalf("run on branch %q: %s, %s", branch, status, d.text(`SELECT error_message FROM pipeline.run WHERE id = $1`, id))
		}
	}
	if got, want := d.text(`SELECT branch_snapshots::text FROM pipeline.dataset WHERE id = 'dset_branch_default'`),
		`{"main": "9007199254740995", "staging": "9007199254740994"}`; got != want {
		t.Errorf("snapshots = %s, want %s", got, want)
	}
	if got := d.text(`SELECT branch_snapshots::text || last_snapshot_id FROM pipeline.dataset WHERE id = 'dset_branch_other'`); got != "{}0" {
		t.Errorf("the dataset of the same name in another organization changed: %s", got)
	}
}
