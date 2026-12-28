package query

import (
	"context"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

// Auditors see every shareable resource and who it is shared with, but change only their own.
func TestAuditorsOnlyReadWhatOthersSaved(t *testing.T) {
	s := &Service{Ontologies: fakeOnt{loadOntology(t)}, Store: &fakeStore{}, Authz: authz.AllowAll{}, AuditGroups: []string{"auditors"}}
	ctx := context.Background()
	bob, ann, root := Caller{ID: "bob"}, Caller{ID: "ann", Groups: []string{"auditors"}}, Caller{ID: "root", Groups: []string{"platform_admin"}}

	set, err := s.CreateSavedObjectSet(ctx, bob, CreateSavedObjectSetRequest{Name: "mine", ObjectSet: &objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}},
		Shares: []SavedObjectSetShare{{PrincipalKind: "USER", PrincipalID: "carol", Role: "VIEWER"}}, Visibility: "SHARED"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.CreateLiveReport(ctx, bob, CreateLiveReportRequest{Title: "mine", Sections: []LiveReportSection{{Kind: "markdown", Markdown: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	board, err := s.CreateQuiverBoard(ctx, bob, CreateQuiverBoardRequest{Name: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	graph, err := s.CreateVertexGraphView(ctx, bob, CreateVertexGraphViewRequest{Name: "mine", State: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}

	changed := "changed"
	for what, op := range map[string]struct {
		read, list, change, remove func(Caller) error
	}{
		"object set": {
			func(c Caller) error {
				got, err := s.GetSavedObjectSet(ctx, c, set.ID)
				if err == nil && len(got.Shares) != 1 {
					t.Errorf("%s sees the shares %v", c.ID, got.Shares)
				}
				return err
			},
			func(c Caller) error { _, err := s.ListSavedObjectSetShares(ctx, c, set.ID); return err },
			func(c Caller) error {
				_, err := s.UpdateSavedObjectSet(ctx, c, set.ID, UpdateSavedObjectSetRequest{Name: &changed})
				return err
			},
			func(c Caller) error { return s.DeleteSavedObjectSet(ctx, c, set.ID) },
		},
		"report": {
			func(c Caller) error { _, err := s.GetLiveReport(ctx, c, report.ID); return err },
			func(c Caller) error { _, err := s.ListLiveReportShares(ctx, c, report.ID); return err },
			func(c Caller) error {
				_, err := s.CreateLiveReportSubscription(ctx, c, report.ID, CreateLiveReportSubscriptionRequest{Name: "weekly", CronExpr: "0 8 * * 1", RecipientUsers: []string{"carol"}})
				if c.ID == "root" { // whatever else the request lacks, it is not the right
					if err != nil && apperr.As(err).Code == "PERMISSION_DENIED" {
						return err
					}
					return nil
				}
				return err
			},
			func(c Caller) error { return s.DeleteLiveReport(ctx, c, report.ID) },
		},
		"board": {
			func(c Caller) error { _, err := s.GetQuiverBoard(ctx, c, board.ID); return err },
			func(c Caller) error { _, err := s.ListQuiverBoardShares(ctx, c, board.ID); return err },
			func(c Caller) error {
				_, err := s.UpdateQuiverBoard(ctx, c, board.ID, UpdateQuiverBoardRequest{Name: &changed})
				return err
			},
			func(c Caller) error { return s.DeleteQuiverBoard(ctx, c, board.ID) },
		},
		"graph": {
			func(c Caller) error { _, err := s.GetVertexGraphView(ctx, c, graph.ID); return err },
			func(c Caller) error { _, err := s.ListVertexGraphViewShares(ctx, c, graph.ID); return err },
			func(c Caller) error {
				_, err := s.UpdateVertexGraphView(ctx, c, graph.ID, UpdateVertexGraphViewRequest{Name: &changed})
				return err
			},
			func(c Caller) error { return s.DeleteVertexGraphView(ctx, c, graph.ID) },
		},
	} {
		t.Run(what, func(t *testing.T) {
			for name, read := range map[string]func(Caller) error{"reads it": op.read, "lists its shares": op.list} {
				if err := read(ann); err != nil {
					t.Errorf("the auditor %s: %v", name, err)
				}
			}
			for name, change := range map[string]func(Caller) error{"changes it": op.change, "deletes it": op.remove} {
				if err := change(ann); err == nil || apperr.As(err).HTTPStatus != http.StatusForbidden {
					t.Errorf("the auditor %s: %v, want 403", name, err)
				}
			}
			if err := op.change(root); err != nil {
				t.Errorf("the platform administrator changes it: %v", err)
			}
			if err := op.remove(root); err != nil {
				t.Errorf("the platform administrator deletes it: %v", err)
			}
		})
	}

	view := &WorkshopSavedView{OwnerID: "bob", Visibility: SavedVisibilityPrivate}
	for _, tc := range []struct {
		who  Caller
		role string
	}{{bob, ShareRoleOwner}, {root, ShareRoleOwner}, {ann, ShareRoleViewer}, {Caller{ID: "mallory"}, ""}} {
		if got := s.effectiveSavedViewRole(view, nil, tc.who); got != tc.role {
			t.Errorf("%s has the role %q on the saved view, want %q", tc.who.ID, got, tc.role)
		}
	}
	if got := s.effectiveSavedViewRole(view, []WorkshopSavedViewShare{{GranteeKind: SharePrincipalUser, GranteeID: "ann", Role: ShareRoleEditor}}, ann); got != ShareRoleEditor {
		t.Errorf("an auditor the view is shared with has the role %q", got)
	}
	if s.isCommentAdmin(ann) {
		t.Error("auditors edit the comments of others")
	}
}
