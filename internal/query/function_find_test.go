package query

import (
	"context"
	"fmt"
	"testing"

	"github.com/acme/ontology/internal/objstore"
)

func TestFunctionFindReadsEveryPage(t *testing.T) {
	s, st := fixture(t)
	st.objs = nil
	deny := map[string]bool{}
	for i := range 2 * MaxPageSize {
		pk := fmt.Sprintf("WO-%06d", i)
		st.objs = append(st.objs, wo(pk, "B-1", "100.00"))
		if i%4 == 0 {
			deny["user:alice|work_order:"+pk] = true
		}
	}
	s.Authz = denyAuthz{deny: deny}
	visible := 2 * MaxPageSize / 4 * 3
	r := &queryCallbackReader{svc: s, caller: alice}
	for _, c := range []struct {
		limit, found int
		more         bool
	}{
		{10, 10, true},
		{MaxPageSize, MaxPageSize, true},
		{visible - 1, visible - 1, true},
		{visible, visible, false},
		{10 * MaxPageSize, visible, false},
	} {
		objs, more, err := r.Find(context.Background(), "WorkOrder", objstore.Filter{}, c.limit)
		seen := map[string]bool{}
		for _, o := range objs {
			if seen[o.Ref.PK] || deny["user:alice|work_order:"+o.Ref.PK] {
				t.Errorf("limit %d: %s is repeated or invisible", c.limit, o.Ref.PK)
			}
			seen[o.Ref.PK] = true
		}
		if err != nil || len(objs) != c.found || more != c.more {
			t.Errorf("limit %d: %d found, more=%v, err=%v; want %d, %v", c.limit, len(objs), more, err, c.found, c.more)
		}
	}
}
