package compassguard

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestSnapshotEvaluateMultiFolderUnionAndTrash(t *testing.T) {
	now := time.Now().UTC()
	snap := BuildSnapshot(
		[]folderRow{
			{
				ID:       "root_sec",
				Markings: []string{"EXPORT_CONTROL:CN_ONLY"},
				Members:  []Member{{Principal: "ops_team", Role: RoleViewer}},
			},
			{
				ID:       "child_mro",
				ParentID: "root_sec",
				Markings: []string{"COMPARTMENT:FINANCE"},
				Members:  []Member{{Principal: "bob", Role: RoleEditor}},
			},
			{
				ID:       "other_space",
				Markings: []string{"COMPARTMENT:PII"},
				Members:  []Member{{Principal: "carol", Role: RoleOwner}},
			},
			{
				ID:        "trashed_root",
				Markings:  []string{},
				TrashedAt: &now,
			},
			{
				ID:       "trashed_child",
				ParentID: "trashed_root",
				Markings: []string{},
			},
		},
		[]mountRow{
			{ProjectID: "child_mro", ResourceKind: KindPipeline, Ontology: "mro", ResourceID: "pipe_dual"},
			{ProjectID: "other_space", ResourceKind: KindPipeline, Ontology: "mro", ResourceID: "pipe_dual"},
			{ProjectID: "trashed_child", ResourceKind: KindLiveReport, Ontology: "mro", ResourceID: "rep_trashed"},
		},
	)

	// 1. Unmounted resource stays backward-compatible and allowed.
	unmounted := snap.Evaluate(Subject{ID: "nobody"}, KindPipeline, "mro", "pipe_free", "")
	if unmounted.Mounted || !unmounted.Allowed {
		t.Fatalf("expected unmounted resource allowed, got %+v", unmounted)
	}

	// 2. Multi-folder mount requires UNION of ancestor+self markings from ALL active folders.
	missingPII := snap.Evaluate(Subject{
		ID:       "bob",
		Groups:   []string{"ops_team"},
		Markings: []string{"EXPORT_CONTROL:CN_ONLY", "COMPARTMENT:FINANCE"},
	}, KindPipeline, "mro", "pipe_dual", "")
	if missingPII.Allowed || missingPII.DenialCode != "COMPASS_MARKING_DENIED" || missingPII.DenialStatus != http.StatusForbidden {
		t.Fatalf("expected 403 COMPASS_MARKING_DENIED when missing 2nd folder marking, got %+v", missingPII)
	}
	if len(missingPII.EffectiveMarkings) != 3 {
		t.Fatalf("expected 3 union markings, got %v", missingPII.EffectiveMarkings)
	}

	// 3. Caller with ALL 3 union markings passes and receives highest role across reachable folders (EDITOR > VIEWER).
	fullCleared := snap.Evaluate(Subject{
		ID:       "bob",
		Groups:   []string{"ops_team"},
		Markings: []string{"EXPORT_CONTROL:CN_ONLY", "COMPARTMENT:FINANCE", "COMPARTMENT:PII"},
	}, KindPipeline, "mro", "pipe_dual", "")
	if !fullCleared.Allowed || !fullCleared.Mounted || fullCleared.GrantedRole != RoleEditor {
		t.Fatalf("expected allowed with EDITOR role, got %+v", fullCleared)
	}
	if !slices.Contains(fullCleared.EffectiveMarkings, "COMPARTMENT:PII") {
		t.Fatalf("missing COMPARTMENT:PII in union markings: %v", fullCleared.EffectiveMarkings)
	}

	// 4. Resource mounted only under a trashed ancestor folder returns 409 RESOURCE_IN_TRASH.
	inTrash := snap.Evaluate(Subject{ID: "alice", IsAdmin: true}, KindLiveReport, "mro", "rep_trashed", "")
	if inTrash.Allowed || !inTrash.AllTrashed || inTrash.DenialCode != "RESOURCE_IN_TRASH" || inTrash.DenialStatus != http.StatusConflict {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH, got %+v", inTrash)
	}
}
