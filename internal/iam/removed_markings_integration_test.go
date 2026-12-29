//go:build integration

package iam_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/acme/ontology/internal/iam"
)

// markingTables runs a test with the tables of IAM in PostgreSQL and in memory. OpenFGA knows nothing of markings.
func markingTables(t *testing.T, test func(*testing.T, markingFixture)) {
	t.Run("memory", func(t *testing.T) { test(t, markingFixture{iam.NewMemStore()}) })
	t.Run("PostgreSQL", func(t *testing.T) { test(t, markingFixture{newPGStore(t)}) })
}

type markingFixture struct{ iam.Store }

// organization creates an organization with a marking, and returns the ID of the marking.
func (f markingFixture) organization(t *testing.T, org string) string {
	t.Helper()
	if err := f.UpsertOrganization(t.Context(), &iam.Organization{ID: org, Name: org, DisplayName: org}); err != nil {
		t.Fatal(err)
	}
	marking := "COMPARTMENT:" + org
	if err := f.UpsertMarking(t.Context(), &iam.Marking{ID: marking, OrgID: org, Category: "COMPARTMENT", Name: org, DisplayName: org}); err != nil {
		t.Fatal(err)
	}
	return marking
}

// subjects creates a group and a user, who is not in the group.
func (f markingFixture) subjects(t *testing.T, org, group, user string) {
	t.Helper()
	if err := f.UpsertGroup(t.Context(), &iam.Group{ID: group, OrgID: org, Name: group, DisplayName: group, Path: "/" + group}); err != nil {
		t.Fatal(err)
	}
	if err := f.UpsertUser(t.Context(), &iam.User{ID: user, OrgID: org, Username: user, DisplayName: user}); err != nil {
		t.Fatal(err)
	}
}

// assign gives a marking to a group and a user.
func (f markingFixture) assign(t *testing.T, org, marking, group, user string) {
	t.Helper()
	for subjectType, id := range map[string]string{"group": group, "user": user} {
		if err := f.AddMarkingAssignment(t.Context(), iam.MarkingAssignment{MarkingID: marking, OrgID: org, SubjectType: subjectType, SubjectID: id}); err != nil {
			t.Fatal(err)
		}
	}
}

// expect checks the markings that a group and a user have, each by itself.
func (f markingFixture) expect(t *testing.T, org, group, user string, want ...string) {
	t.Helper()
	ofGroup, err := f.ListMarkingsForPrincipal(t.Context(), org, "", []string{group})
	if err != nil {
		t.Fatal(err)
	}
	ofUser, err := f.ListMarkingsForPrincipal(t.Context(), org, user, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ofGroup, want) {
		t.Errorf("group %s has the markings %v, want %v", group, ofGroup, want)
	}
	if !slices.Equal(ofUser, want) {
		t.Errorf("user %s has the markings %v, want %v", user, ofUser, want)
	}
}

// A group or user with the ID of a deleted one does not have its markings. Others keep theirs.
func TestIntegrationReusedIDsHaveNoMarkings(t *testing.T) {
	markingTables(t, func(t *testing.T, f markingFixture) {
		marking := f.organization(t, "marked")
		f.subjects(t, "marked", "grp-hangar", "usr-mia")
		f.subjects(t, "marked", "grp-tower", "usr-noah")
		f.assign(t, "marked", marking, "grp-hangar", "usr-mia")
		f.assign(t, "marked", marking, "grp-tower", "usr-noah")
		f.expect(t, "marked", "grp-hangar", "usr-mia", marking)

		if err := f.DeleteGroup(t.Context(), "grp-hangar"); err != nil {
			t.Fatal(err)
		}
		if err := f.DeleteUser(t.Context(), "usr-mia"); err != nil {
			t.Fatal(err)
		}
		f.subjects(t, "marked", "grp-hangar", "usr-mia")
		f.expect(t, "marked", "grp-hangar", "usr-mia")
		f.expect(t, "marked", "grp-tower", "usr-noah", marking)
	})
}

// Administrators of the platform can give the marking of one organization to a group or user of another. It goes with
// the group and user when their organization is deleted or its data erased, so that nobody else gets it with their ID.
func TestIntegrationMarkingsOfOtherOrganizationsGoWithTheOrganization(t *testing.T) {
	for name, remove := range map[string]func(context.Context, iam.Store) error{
		"deleted": func(ctx context.Context, s iam.Store) error { return s.DeleteOrganization(ctx, "leaving") },
		"erased": func(ctx context.Context, s iam.Store) error {
			if left := s.EraseOrganizationData(ctx, "leaving").Failed; len(left) > 0 {
				return fmt.Errorf("not erased: %v", left)
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			markingTables(t, func(t *testing.T, f markingFixture) {
				marking := f.organization(t, "staying")
				f.organization(t, "leaving")
				f.subjects(t, "leaving", "grp-hangar", "usr-mia")
				f.subjects(t, "staying", "grp-tower", "usr-noah")
				f.assign(t, "staying", marking, "grp-hangar", "usr-mia")
				f.assign(t, "staying", marking, "grp-tower", "usr-noah")

				if err := remove(t.Context(), f); err != nil {
					t.Fatal(err)
				}
				f.subjects(t, "staying", "grp-hangar", "usr-mia")
				f.expect(t, "staying", "grp-hangar", "usr-mia")
				f.expect(t, "staying", "grp-tower", "usr-noah", marking)
			})
		})
	}
}
