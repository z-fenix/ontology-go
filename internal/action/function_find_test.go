package action

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

// pagedObjects are n work orders, which it returns in pages of at most 1000 as the store does.
type pagedObjects struct {
	fakeObjects
	n, loaded int
}

func workOrderPK(i int) string { return fmt.Sprintf("WO-%06d", i) }

func (p *pagedObjects) Find(ctx context.Context, ont *spec.CompiledOntology, typ string, f objstore.Filter, page objstore.Page) ([]*objstore.Object, string, error) {
	if typ != "WorkOrder" {
		return p.fakeObjects.Find(ctx, ont, typ, f, page)
	}
	start := 0
	if page.Token != "" {
		last, err := strconv.Atoi(strings.TrimPrefix(page.Token, "WO-"))
		if err != nil {
			return nil, "", err
		}
		start = last + 1
	}
	var out []*objstore.Object
	for i := start; i < p.n && len(out) < min(page.Size, 1000); i++ {
		out = append(out, obj("WorkOrder", workOrderPK(i), map[string]any{"workOrderId": workOrderPK(i), "status": "OPEN", "tailNumber": "B-1234"}))
	}
	p.loaded += len(out)
	next := ""
	if start+len(out) < p.n {
		next = out[len(out)-1].Ref.PK
	}
	return out, next, nil
}

// visibleFrom lets users see the work orders from first on.
type visibleFrom struct {
	first  int
	checks *int
}

func (v visibleFrom) Check(_ context.Context, _, _, object string) (bool, error) {
	*v.checks++
	i := strings.LastIndex(object, "WO-")
	if i < 0 {
		return true, nil
	}
	n, err := strconv.Atoi(object[i+3:])
	return n >= v.first, err
}

func findWith(t *testing.T, objects *pagedObjects, visible visibleFrom, limit int) ([]*objstore.Object, bool, error) {
	t.Helper()
	e, _, _ := fixture(t)
	e.Objects, e.Authz, e.Visible = objects, visible, nil
	r := &scopedReader{ont: loadOntology(t), loader: objects, e: e, actor: user}
	return r.Find(context.Background(), "WorkOrder", objstore.Filter{}, limit)
}

func TestFunctionFindCountsOnlyVisibleObjects(t *testing.T) {
	for _, c := range []struct {
		name                      string
		objects, invisible, limit int
		found                     int
		more                      bool
	}{
		{"the visible ones come late", 2500, 2400, 50, 50, true},
		{"exactly as many as asked for", 2500, 2450, 50, 50, false},
		{"fewer than asked for", 2500, 2490, 50, 10, false},
		{"none are visible", 2500, 2500, 50, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var checks int
			objs, more, err := findWith(t, &pagedObjects{n: c.objects}, visibleFrom{c.invisible, &checks}, c.limit)
			if err != nil || len(objs) != c.found || more != c.more {
				t.Fatalf("%d found, more=%v, err=%v; want %d, %v", len(objs), more, err, c.found, c.more)
			}
			if len(objs) > 0 && objs[0].Ref.PK != workOrderPK(c.invisible) {
				t.Errorf("the first is %s", objs[0].Ref.PK)
			}
		})
	}
}

// firstOnly lets users see a single work order.
type firstOnly struct{ checks *int }

func (f firstOnly) Check(_ context.Context, _, _, object string) (bool, error) {
	*f.checks++
	return strings.HasSuffix(object, workOrderPK(0)), nil
}

func TestFunctionFindDoesNotSearchOnForeverForAnotherVisibleObject(t *testing.T) {
	objects, checks := &pagedObjects{n: 50000}, 0
	e, _, _ := fixture(t)
	e.Objects, e.Authz, e.Visible = objects, firstOnly{&checks}, nil
	r := &scopedReader{ont: loadOntology(t), loader: objects, e: e, actor: user}
	objs, more, err := r.Find(context.Background(), "WorkOrder", objstore.Filter{}, 1)
	if err != nil || len(objs) != 1 || !more {
		t.Fatalf("%d found, more=%v, err=%v", len(objs), more, err)
	}
	if checks > findProbe+1 || objects.loaded > 3*findPageSize {
		t.Errorf("%d objects loaded and %d checked", objects.loaded, checks)
	}
}

func TestFunctionFindStopsAtTheReadLimit(t *testing.T) {
	var checks int
	if _, _, err := findWith(t, &pagedObjects{n: MaxFunctionReads + 1}, visibleFrom{MaxFunctionReads, &checks}, 1); err == nil {
		t.Error("a search may not examine more objects than a function may read")
	}
}

func TestFunctionSearchForEverythingNeverReturnsAPart(t *testing.T) {
	for _, c := range []struct {
		objects, limit int
		found          int // -1 when the search has to fail
	}{
		{MaxFindResults, 0, MaxFindResults},
		{MaxFindResults + 1, 0, -1},
		{MaxFindResults + 1, MaxFindResults + 5, -1},
		{1500, 50000, 1500},
	} {
		t.Run(fmt.Sprintf("%d objects, limit %d", c.objects, c.limit), func(t *testing.T) {
			e, _, objs := fixture(t)
			e.Objects = &pagedObjects{fakeObjects: *objs, n: c.objects}
			ga := e.Ontologies.(fakeOnt).o.ActionTypes["groundAircraft"]
			got := -1
			var refused error
			mountActionSDK(t, e, ga.Function.Runtime, ga.Function.Ref, func(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
				found, err := req.Reader.Find(ctx, "WorkOrder", nil, c.limit)
				if refused = err; err != nil {
					return nil, err
				}
				got = len(found)
				return nil, functionsdk.Reject("SEEN", "enough")
			})
			_, err := e.Apply(context.Background(), ApplyRequest{ActionType: "groundAircraft", Actor: user, Mode: ModeApply,
				Parameters: map[string]any{"aircraft": "B-1234", "reason": "bird strike"}})
			if got != c.found {
				t.Errorf("%d found, want %d (%v)", got, c.found, err)
			}
			if c.found < 0 && (refused == nil || !strings.Contains(refused.Error(), "TOO_MANY_OBJECTS")) {
				t.Errorf("the function was told %v", refused)
			}
		})
	}
}

func TestFunctionFindUpToSaysWhetherThereAreMore(t *testing.T) {
	e, _, objs := fixture(t)
	e.Objects = &pagedObjects{fakeObjects: *objs, n: 1500}
	ga := e.Ontologies.(fakeOnt).o.ActionTypes["groundAircraft"]
	var got []string
	mountActionSDK(t, e, ga.Function.Runtime, ga.Function.Ref, func(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
		for _, limit := range []int{1499, 1500} {
			found, more, err := req.Reader.FindUpTo(ctx, "WorkOrder", nil, limit)
			got = append(got, fmt.Sprint(len(found), more, err))
		}
		_, _, err := req.Reader.FindUpTo(ctx, "WorkOrder", nil, 0)
		return nil, errors.Join(err, functionsdk.Reject("SEEN", "enough"))
	})
	_, err := e.Apply(context.Background(), ApplyRequest{ActionType: "groundAircraft", Actor: user, Mode: ModeApply,
		Parameters: map[string]any{"aircraft": "B-1234", "reason": "bird strike"}})
	if want := []string{"1499 true <nil>", "1500 false <nil>"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q (%v)", got, want, err)
	}
}
