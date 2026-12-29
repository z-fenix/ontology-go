//go:build integration

package iam_test

import (
	"slices"
	"testing"

	"github.com/acme/ontology/internal/iam"
)

// Administrators of the platform can create a grant in one organization for a user, group or role of another. It goes
// with them when their organization is deleted or its data erased, so that nobody else gets it with their ID.
func TestIntegrationGrantsOfOtherOrganizationsGoWithTheOrganization(t *testing.T) {
	for name, remove := range map[string]func(*testing.T, iam.Store){
		"deleted": func(t *testing.T, s iam.Store) {
			if err := s.DeleteOrganization(t.Context(), "LEAVING"); err != nil {
				t.Fatal(err)
			}
		},
		"erased": func(t *testing.T, s iam.Store) {
			erasure := s.EraseOrganizationData(t.Context(), "LEAVING")
			if len(erasure.Failed) > 0 {
				t.Fatalf("not erased: %v", erasure.Failed)
			}
			if got := erasure.Erased["grants"]; got != 5 {
				t.Errorf("%d grants are erased, want 5", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			markingTables(t, func(t *testing.T, f markingFixture) {
				f.organization(t, "STAYING")
				f.organization(t, "LEAVING")
				subjects := func(org, group, user, role string) {
					t.Helper()
					f.subjects(t, org, group, user)
					if err := f.UpsertRole(t.Context(), &iam.Role{ID: role, OrgID: org, Name: role, DisplayName: role}); err != nil {
						t.Fatal(err)
					}
				}
				grant := func(id, org, subjectType, subjectID string) {
					t.Helper()
					if err := f.CreatePermissionGrant(t.Context(), &iam.PermissionGrant{ID: id, OrgID: org, SubjectType: subjectType, SubjectID: subjectID,
						ObjectType: "ontology", ObjectID: org, Relation: "editor"}); err != nil {
						t.Fatal(err)
					}
				}
				subjects("LEAVING", "grp-hangar", "usr-mia", "role-releaser")
				subjects("STAYING", "grp-tower", "usr-noah", "role-planner")
				grant("grt-hangar", "STAYING", "group", "grp-hangar")
				grant("grt-mia", "STAYING", "user", "usr-mia")
				grant("grt-releaser", "STAYING", "role", "role-releaser")
				grant("grt-tower", "STAYING", "group", "grp-tower")
				grant("grt-noah", "STAYING", "user", "usr-noah")
				grant("grt-planner", "STAYING", "role", "role-planner")
				grant("grt-leaving-hangar", "LEAVING", "group", "grp-hangar")
				grant("grt-leaving-tower", "LEAVING", "group", "grp-tower")

				remove(t, f)
				subjects("STAYING", "grp-hangar", "usr-mia", "role-releaser")
				for org, want := range map[string][]string{"STAYING": {"grt-noah", "grt-planner", "grt-tower"}, "LEAVING": nil} {
					grants, err := f.ListPermissionGrants(t.Context(), org)
					if err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, g := range grants {
						got = append(got, g.ID)
					}
					slices.Sort(got)
					if !slices.Equal(got, want) {
						t.Errorf("%s has the grants %v, want %v", org, got, want)
					}
				}
			})
		})
	}
}
