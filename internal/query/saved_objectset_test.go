package query

import (
	"context"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

func TestSavedObjectSetACLsAndVisibilityInMemory(t *testing.T) {
	ont := loadOntology(t)
	mem := NewMemObjectSetStore()
	svc := &Service{Ontologies: fakeOnt{ont}, ObjectSets: mem}
	ctx := context.Background()

	alice := Caller{ID: "alice", Groups: []string{"ops"}}
	bob := Caller{ID: "bob", Groups: []string{"analysts"}}
	carol := Caller{ID: "carol", Groups: []string{"viewers"}}
	dave := Caller{ID: "dave", Groups: []string{"external"}}

	// 1. Alice creates a PRIVATE DYNAMIC saved ObjectSet.
	priv, err := svc.CreateSavedObjectSet(ctx, alice, CreateSavedObjectSetRequest{
		Name:        "Open Work Orders",
		Description: "Dynamic filter on OPEN status",
		Kind:        SavedObjectSetKindDynamic,
		Visibility:  SavedVisibilityPrivate,
		ObjectSet: &objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}},
				Where: &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "OPEN"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("create dynamic saved set: %v", err)
	}
	if priv.MyRole != ShareRoleOwner || priv.ResultType != "WorkOrder" {
		t.Fatalf("unexpected created saved set: %+v", priv)
	}

	// Bob cannot see Alice's private set (404, never leaks existence).
	if _, err := svc.GetSavedObjectSet(ctx, bob, priv.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 for non-shared caller, got %v", err)
	}

	// 2. Alice shares with Bob as EDITOR and group viewers as VIEWER.
	shares, err := svc.ReplaceSavedObjectSetShares(ctx, alice, priv.ID, []SavedObjectSetShare{
		{PrincipalKind: SharePrincipalUser, PrincipalID: "bob", Role: ShareRoleEditor},
		{PrincipalKind: SharePrincipalGroup, PrincipalID: "viewers", Role: ShareRoleViewer},
	}, SavedVisibilityShared)
	if err != nil || len(shares) != 2 {
		t.Fatalf("replace shares: %v, len=%d", err, len(shares))
	}

	// Bob can read and edit name, but cannot change visibility or delete.
	gotBob, err := svc.GetSavedObjectSet(ctx, bob, priv.ID)
	if err != nil || gotBob.MyRole != ShareRoleEditor {
		t.Fatalf("bob get: %+v, err=%v", gotBob, err)
	}
	newName := "Urgent Open Work Orders"
	if _, err := svc.UpdateSavedObjectSet(ctx, bob, priv.ID, UpdateSavedObjectSetRequest{Name: &newName}); err != nil {
		t.Fatalf("bob editor update failed: %v", err)
	}
	orgVis := SavedVisibilityOrg
	if _, err := svc.UpdateSavedObjectSet(ctx, bob, priv.ID, UpdateSavedObjectSetRequest{Visibility: &orgVis}); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 when EDITOR changes visibility, got %v", err)
	}
	if err := svc.DeleteSavedObjectSet(ctx, bob, priv.ID); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 when EDITOR deletes saved set, got %v", err)
	}

	// Carol (in group "viewers") can read via group ACL, cannot update.
	gotCarol, err := svc.GetSavedObjectSet(ctx, carol, priv.ID)
	if err != nil || gotCarol.MyRole != ShareRoleViewer {
		t.Fatalf("carol get via group: %+v, err=%v", gotCarol, err)
	}
	if _, err := svc.UpdateSavedObjectSet(ctx, carol, priv.ID, UpdateSavedObjectSetRequest{Name: &newName}); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 when VIEWER updates saved set, got %v", err)
	}

	// 3. Static saved set with addPks / removePks and ORG visibility.
	stat, err := svc.CreateSavedObjectSet(ctx, alice, CreateSavedObjectSetRequest{
		Name:             "Pinned Fleet",
		Kind:             SavedObjectSetKindStatic,
		StaticTargetType: "WorkOrder",
		StaticPKs:        []string{"WO-1", "WO-2", "WO-1"},
		Visibility:       SavedVisibilityOrg,
	})
	if err != nil {
		t.Fatalf("create static saved set: %v", err)
	}
	if stat.StaticCount != 2 {
		t.Fatalf("expected deduped staticCount=2, got %d", stat.StaticCount)
	}
	updated, err := svc.UpdateSavedObjectSet(ctx, alice, stat.ID, UpdateSavedObjectSetRequest{
		AddPKs:    []string{"WO-3"},
		RemovePKs: []string{"WO-2"},
	})
	if err != nil || updated.StaticCount != 2 {
		t.Fatalf("update static pks: %+v, err=%v", updated, err)
	}

	// Dave (unshared external user in same org) sees ORG set as VIEWER, not SHARED set.
	listDave, err := svc.ListSavedObjectSets(ctx, dave, SavedObjectSetFilter{})
	if err != nil {
		t.Fatalf("list dave: %v", err)
	}
	if len(listDave) != 1 || listDave[0].ID != stat.ID || listDave[0].MyRole != ShareRoleViewer {
		t.Fatalf("expected Dave to see only ORG set as VIEWER, got %+v", listDave)
	}

	// Alice deletes her saved set.
	if err := svc.DeleteSavedObjectSet(ctx, alice, priv.ID); err != nil {
		t.Fatalf("alice delete: %v", err)
	}
	if _, err := svc.GetSavedObjectSet(ctx, alice, priv.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %v", err)
	}
}
