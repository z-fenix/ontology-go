package query

import (
	"context"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

// grantedObjects answers Check from the same OpenFGA names ListObjects returns.
type grantedObjects map[string]bool

func (g grantedObjects) Check(_ context.Context, _, _, object string) (bool, error) {
	return g[object], nil
}

// Two organizations may use the same primary key; a grant on one of the objects says nothing about the other.
func TestGrantsStayInTheirOrganization(t *testing.T) {
	granted := []string{"WO-1", "org~acme~WO-2", "org~beta~WO-3"}
	az := grantedObjects{}
	for _, id := range granted {
		az["work_order:"+id] = true
	}
	for name, sets := range map[string]*authz.VisibleSets{
		"list objects": {Lister: &fakeLister{allowed: map[string][]string{"user:alice": granted}}},
		"checks":       nil,
	} {
		s, _ := fixture(t)
		s.Authz, s.Visible = az, sets
		for org, want := range map[string]string{"": "WO-1", "acme": "WO-2"} {
			c := Caller{ID: "alice", Kind: "USER", OrgID: org}
			ctx := tenant.WithOrg(context.Background(), org)
			page, err := s.Search(ctx, c, "WorkOrder", SearchRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(pksOf(page.Data)); got != want {
				t.Errorf("%s, organization %q sees %s, want %s", name, org, got, want)
			}
			for _, pk := range []string{"WO-1", "WO-2", "WO-3"} {
				if _, _, err := s.Get(ctx, c, nil, "WorkOrder", pk); (err == nil) != (pk == want) {
					t.Errorf("%s, organization %q reads %s: %v", name, org, pk, err)
				}
			}
		}
	}
}
