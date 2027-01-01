//go:build integration

package oms

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

type pipelineBranch struct {
	ctx, branch context.Context
	pool        *pgxpool.Pool
	svc         *Service
	pipes       *pipeline.PGStore
}

// newPipelineBranch publishes an ontology with the pipeline ingest_wo on main, saved by prepare, and opens a branch.
func newPipelineBranch(t *testing.T, prepare func(*pipeline.PipelineDefinition)) *pipelineBranch {
	t.Helper()
	ctx, pool, svc, _ := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment, pipeline.definition CASCADE`); err != nil {
		t.Fatal(err)
	}
	f := &pipelineBranch{ctx: ctx, branch: tenant.WithBranch(ctx, "feat/pipes"), pool: pool, svc: svc, pipes: pipeline.NewPGStore(pool)}
	svc.SetPipelineExecutor(pipeline.NewExecutor(pool, f.pipes))
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "v1", Actor: "alice", Files: files(woYAML(""))}); err != nil {
		t.Fatal(err)
	}
	f.save(t, ctx, prepare)
	if _, err := svc.CreateBranch(ctx, "mro", "feat/pipes", "alice"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *pipelineBranch) save(t *testing.T, ctx context.Context, change func(*pipeline.PipelineDefinition)) *pipeline.PipelineDefinition {
	t.Helper()
	def := pipeline.PipelineDefinition{Ontology: "mro", APIName: "ingest_wo", DisplayName: "Main v1", TargetObjectType: "WorkOrder", Status: "ACTIVE", CreatedBy: "alice"}
	if change != nil {
		change(&def)
	}
	saved, err := f.pipes.UpsertDefinition(ctx, def)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func (f *pipelineBranch) conflicts(t *testing.T) []CrossAssetConflict {
	t.Helper()
	diff, err := f.svc.ComputeGlobalBranchDiff(f.ctx, "mro", "feat/pipes")
	if err != nil {
		t.Fatal(err)
	}
	return diff.Conflicts
}

func (f *pipelineBranch) merge(t *testing.T) {
	t.Helper()
	if res, err := f.svc.MergeBranch(f.ctx, "mro", "feat/pipes", "alice"); err != nil || len(res.Conflicts) > 0 {
		t.Fatalf("merge: %+v, %v", res, err)
	}
}

func (f *pipelineBranch) subscriptions(t *testing.T) []pipeline.TriggerSubscription {
	t.Helper()
	subs, err := pipeline.NewOrchestrator(f.pool, nil, nil).ListTriggerSubscriptions(f.ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	return subs
}

func triggeredBy(objectType string) func(*pipeline.PipelineDefinition) {
	return func(d *pipeline.PipelineDefinition) {
		d.Triggers.Upstreams = []pipeline.PipelineUpstreamTrigger{{Kind: pipeline.TriggerUpstreamObjectType, Name: objectType, DebounceSeconds: 60}}
	}
}

func TestBranchesFromEarlierReleasesDoNotConflictWithAnUnchangedPipeline(t *testing.T) {
	const hashFromV130 = "ad048d688b6d744df1948ba3f1e5b7ddc5e217a06b5f787176d5e833e64a9469" // of ingest_wo on main
	for name, edit := range map[string]func(*testing.T, *pipelineBranch){
		"changed": func(t *testing.T, f *pipelineBranch) {
			f.save(t, f.branch, func(d *pipeline.PipelineDefinition) { d.DisplayName = "Branch" })
		},
		"deleted": func(t *testing.T, f *pipelineBranch) {
			if err := f.pipes.DeleteDefinition(f.branch, "mro", "ingest_wo"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPipelineBranch(t, nil)
			edit(t, f)
			if _, err := f.pool.Exec(f.ctx, `UPDATE pipeline.definition SET base_hash = $1 WHERE branch = 'feat/pipes'`, hashFromV130); err != nil {
				t.Fatal(err)
			}
			if got := f.conflicts(t); len(got) != 0 {
				t.Fatalf("main did not change, yet the branch conflicts: %+v", got)
			}
			f.save(t, f.ctx, triggeredBy("WorkOrder"))
			if got := f.conflicts(t); len(got) != 1 {
				t.Fatalf("main got a trigger: %d conflicts, want 1: %+v", len(got), got)
			}
		})
	}
}

func TestBranchMergeSubscribesPipelinesToTheirTriggers(t *testing.T) {
	t.Run("a trigger added on the branch", func(t *testing.T) {
		f := newPipelineBranch(t, nil)
		main, err := f.pipes.GetDefinition(f.ctx, "mro", "ingest_wo")
		if err != nil {
			t.Fatal(err)
		}
		f.save(t, f.branch, triggeredBy("WorkOrder"))
		if subs := f.subscriptions(t); len(subs) != 0 {
			t.Fatalf("subscribed before the merge: %+v", subs)
		}
		f.merge(t)
		subs := f.subscriptions(t)
		if len(subs) != 1 || subs[0].DownstreamPipelineID != main.ID || subs[0].UpstreamKind != pipeline.TriggerUpstreamObjectType ||
			subs[0].UpstreamName != "WorkOrder" || subs[0].DebounceSeconds != 60 || !subs[0].Enabled {
			t.Fatalf("got %+v, want one subscription of %s to WorkOrder", subs, main.ID)
		}
	})
	t.Run("a pipeline created on the branch", func(t *testing.T) {
		f := newPipelineBranch(t, nil)
		f.save(t, f.branch, func(d *pipeline.PipelineDefinition) {
			d.APIName = "derive_wo"
			triggeredBy("WorkOrder")(d)
		})
		f.merge(t)
		main, err := f.pipes.GetDefinition(f.ctx, "mro", "derive_wo")
		if err != nil {
			t.Fatal(err)
		}
		if subs := f.subscriptions(t); len(subs) != 1 || subs[0].DownstreamPipelineID != main.ID {
			t.Fatalf("got %+v, want one subscription of %s", subs, main.ID)
		}
	})
	t.Run("a trigger kept by the branch", func(t *testing.T) {
		f := newPipelineBranch(t, triggeredBy("WorkOrder"))
		if _, err := f.pool.Exec(f.ctx, `UPDATE pipeline.trigger_subscription SET last_event_token = 'sync:1', last_triggered_at = now()`); err != nil {
			t.Fatal(err)
		}
		f.save(t, f.branch, func(d *pipeline.PipelineDefinition) {
			d.DisplayName = "Branch"
			triggeredBy("WorkOrder")(d)
		})
		f.merge(t)
		if subs := f.subscriptions(t); len(subs) != 1 || subs[0].LastEventToken != "sync:1" || subs[0].LastTriggeredAt == nil {
			t.Fatalf("the merge lost what the pipeline ran for last: %+v", subs)
		}
	})
	t.Run("a trigger removed on the branch", func(t *testing.T) {
		f := newPipelineBranch(t, triggeredBy("WorkOrder"))
		f.save(t, f.branch, nil)
		f.merge(t)
		if subs := f.subscriptions(t); len(subs) != 0 {
			t.Fatalf("still subscribed: %+v", subs)
		}
	})
}

func cascade(enabled bool, cooldownSeconds int) func(*pipeline.PipelineDefinition) {
	return func(d *pipeline.PipelineDefinition) {
		d.CascadeEnabled, d.CooldownSeconds = &enabled, cooldownSeconds
	}
}

func TestBranchesCompareTheCascadeSettingsOfMain(t *testing.T) {
	for name, edit := range map[string]func(*testing.T, *pipelineBranch){
		"changed": func(t *testing.T, f *pipelineBranch) {
			f.save(t, f.branch, func(d *pipeline.PipelineDefinition) {
				d.DisplayName = "Branch"
				cascade(false, 60)(d)
			})
		},
		"deleted": func(t *testing.T, f *pipelineBranch) {
			if err := f.pipes.DeleteDefinition(f.branch, "mro", "ingest_wo"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPipelineBranch(t, cascade(false, 60))
			edit(t, f)
			if got := f.conflicts(t); len(got) != 0 {
				t.Fatalf("main did not change, yet the branch conflicts: %+v", got)
			}
			for _, change := range []func(*pipeline.PipelineDefinition){cascade(false, 30), cascade(true, 60)} {
				f.save(t, f.ctx, change)
				if got := f.conflicts(t); len(got) != 1 {
					t.Fatalf("main changed its cascade settings: %d conflicts, want 1: %+v", len(got), got)
				}
			}
			f.save(t, f.ctx, cascade(false, 60))
			if got := f.conflicts(t); len(got) != 0 {
				t.Fatalf("main is as it was, yet the branch conflicts: %+v", got)
			}
		})
	}
}

func TestBranchMergeKeepsEverySettingOfAPipeline(t *testing.T) {
	every := func(name string) func(*pipeline.PipelineDefinition) {
		return func(d *pipeline.PipelineDefinition) {
			d.APIName, d.DisplayName, d.Description, d.Status = name, "Branch", "From the branch", "PAUSED"
			d.Nodes = []pipeline.PipelineNode{{ID: "out", Kind: pipeline.NodeOutput, Label: "Output"}}
			d.Edges = []pipeline.PipelineEdge{{ID: "e", Source: "in", Target: "out"}}
			d.ScheduleCron, d.WatermarkColumn, d.WatermarkLookback = "0 3 * * *", "updated_at", "24h"
			d.DependsOnDatasets = []string{"orders_raw"}
			triggeredBy("WorkOrder")(d)
			cascade(false, 60)(d)
		}
	}
	for name, tc := range map[string]struct {
		main, branch func(*pipeline.PipelineDefinition)
	}{
		"created on the branch":       {nil, every("derive_wo")},
		"changed on the branch":       {nil, every("ingest_wo")},
		"set to the defaults instead": {every("ingest_wo"), cascade(true, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPipelineBranch(t, tc.main)
			want := f.save(t, f.branch, tc.branch)
			f.merge(t)
			got, err := f.pipes.GetDefinition(f.ctx, "mro", want.APIName)
			if err != nil {
				t.Fatal(err)
			}
			if got.EffectiveCascadeEnabled() != want.EffectiveCascadeEnabled() || got.CooldownSeconds != want.CooldownSeconds {
				t.Errorf("cascade %v with a cooldown of %d s, want %v with %d s",
					got.EffectiveCascadeEnabled(), got.CooldownSeconds, want.EffectiveCascadeEnabled(), want.CooldownSeconds)
			}
			if got.Branch != "main" || got.ContentHash() != want.ContentHash() {
				t.Errorf("main has\n%+v\nafter the merge, want\n%+v", *got, *want)
			}
		})
	}
}

func TestBranchPipelineInvalidDeleteWhenBlocksMergeAndProposal(t *testing.T) {
	f := newPipelineBranch(t, nil)
	f.save(t, f.branch, func(d *pipeline.PipelineDefinition) {
		d.Nodes = []pipeline.PipelineNode{
			{ID: "in", Kind: pipeline.NodeSource, Label: "Input"},
			{ID: "out", Kind: pipeline.NodeOutput, Label: "Output", Config: pipeline.NodeConfig{
				DatasetName: "wo_ds",
				DeleteWhen:  "_op = 'DELETE'; DROP TABLE x",
			}},
		}
		d.Edges = []pipeline.PipelineEdge{{ID: "e1", Source: "in", Target: "out"}}
	})

	if _, err := f.svc.MergeBranch(f.ctx, "mro", "feat/pipes", "alice"); err == nil {
		t.Fatal("expected MergeBranch to reject invalid deleteWhen on branch pipeline")
	} else {
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.Code != "INVALID_DELETE_WHEN" {
			t.Fatalf("MergeBranch error = %v, want INVALID_DELETE_WHEN", err)
		}
	}

	prop, err := f.svc.CreateProposal(f.ctx, "mro", CreateProposalInput{
		Title:        "Reject invalid deleteWhen",
		SourceBranch: "feat/pipes",
	}, "alice")
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	detail, err := f.svc.GetProposalDetail(f.ctx, "mro", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail: %v", err)
	}
	foundFail := false
	for _, ch := range detail.Checks {
		if ch.Name == "compile_diagnostics" && ch.Status == CheckFail && ch.Details["pipelineErrorCode"] == "INVALID_DELETE_WHEN" {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected compile_diagnostics FAIL with INVALID_DELETE_WHEN, got checks=%+v", detail.Checks)
	}
}
