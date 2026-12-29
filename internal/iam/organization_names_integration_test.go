//go:build integration

package iam_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/tenant"
)

// eachTables runs a test with the tables of IAM in PostgreSQL and in memory.
func eachTables(t *testing.T, test func(*testing.T, *organizationsFixture)) {
	t.Run("memory", func(t *testing.T) { test(t, newOrganizationsFixture(t)) })
	t.Run("PostgreSQL", func(t *testing.T) { test(t, newOrganizationsFixtureWith(t, newPGStore(t))) })
}

func (f *organizationsFixture) in(ctx context.Context, ontology string) context.Context {
	if ontology == "" {
		return ctx
	}
	return omsclient.WithOntology(ctx, ontology)
}

func (f *organizationsFixture) tuples(t *testing.T, ontology string) (out []authz.Tuple) {
	t.Helper()
	if err := f.fga.EachTuple(t.Context(), f.fga.StoreOf(ontology), func(tu authz.Tuple) { out = append(out, tu) }); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *organizationsFixture) byHand(t *testing.T, ontology string, tuples ...authz.Tuple) {
	t.Helper()
	if err := f.fga.WriteTuples(f.in(t.Context(), ontology), tuples, nil); err != nil {
		t.Fatal(err)
	}
}

var organizationInName = regexp.MustCompile(`^(group|role):org~[a-z]+~`)

// asBefore renames the groups and roles in both stores as version 1.2.0 did, which kept no record either, and starts a
// new iam-service.
func (f *organizationsFixture) asBefore(t *testing.T) {
	t.Helper()
	for _, ont := range []string{"", separateOntology} {
		var former, present []authz.Tuple
		for _, tu := range f.tuples(t, ont) {
			was := authz.Tuple{User: organizationInName.ReplaceAllString(tu.User, "$1:"), Relation: tu.Relation, Object: organizationInName.ReplaceAllString(tu.Object, "$1:")}
			if was != tu {
				former, present = append(former, was), append(present, tu)
			}
		}
		if len(former) == 0 {
			t.Fatalf("no group or role in the store of ontology %q has an organization in its name", ont)
		}
		ctx := f.in(t.Context(), ont)
		if err := errors.Join(f.fga.WriteTuples(ctx, nil, present), f.fga.WriteTuples(ctx, former, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if pg, ok := f.svc.Store.(*iam.PGStore); ok {
		stores := []string{f.fga.StoreID, f.fga.StoreOf(separateOntology)}
		for _, table := range []string{"authz.iam_tuple", "authz.iam_store"} {
			if _, err := pg.Pool.Exec(t.Context(), "DELETE FROM "+table+" WHERE store_id = ANY($1)", stores); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.restart(t)
}

func (f *organizationsFixture) restart(t *testing.T) {
	t.Helper()
	svc, err := iam.NewService(t.Context(), f.svc.Store, f.svc.Box, &iam.FGABridge{Client: f.fga}, f.svc.Issuer, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
}

type rightInStore struct{ ontology, user, relation, object string }

func (f *organizationsFixture) expect(t *testing.T, want bool, rights ...rightInStore) {
	t.Helper()
	for _, r := range rights {
		if got := f.holds(t, r.ontology, "user:"+r.user, r.relation, r.object); got != want {
			t.Errorf("%s has %s on %s in the store of %q: %v, want %v", r.user, r.relation, r.object, r.ontology, got, want)
		}
	}
}

// sameNames adds a group shift_b to every organization, and the group hangar_7 and the role part_releaser to acme only.
func (f *organizationsFixture) sameNames(t *testing.T) {
	t.Helper()
	acme, globex := f.tokenOf(t, "acme_admin"), f.tokenOf(t, "globex_admin")
	f.must(t, f.admin, "POST", "/groups", map[string]any{"id": "grp-default-shift", "orgId": "default", "name": "shift_b"})
	f.must(t, f.admin, "PUT", "/users/usr-bob", map[string]any{"groupIds": []string{"grp-default-shift"}})
	f.must(t, acme, "POST", "/groups", map[string]any{"id": "grp-acme-shift", "orgId": "acme", "name": "shift_b"})
	f.must(t, acme, "POST", "/groups", map[string]any{"id": "grp-acme-hangar", "orgId": "acme", "name": "hangar_7"})
	f.must(t, acme, "PUT", "/users/usr-acme", map[string]any{"groupIds": []string{"grp-acme-shift", "grp-acme-hangar"}})
	f.must(t, acme, "POST", "/roles", map[string]any{"id": "role-acme-releaser", "name": "part_releaser"})
	f.addGroup(t, globex, "globex", "shift_b", "usr-globex")
	f.must(t, acme, "POST", "/grants", map[string]any{"subjectType": "group", "subjectId": "grp-acme-shift", "objectType": "ontology", "objectId": "acme_parts", "relation": "viewer"})
}

func TestIntegrationUpgradePutsOrganizationsIntoNames(t *testing.T) {
	eachTables(t, func(t *testing.T, f *organizationsFixture) {
		f.sameNames(t)
		f.asBefore(t)
		unclear := authz.Tuple{User: "group:shift_b#member", Relation: "engineer", Object: "base:CAN"}
		f.byHand(t, "", unclear,
			authz.Tuple{User: "group:hangar_7#member", Relation: "engineer", Object: "base:SHA"},           // only acme has the group
			authz.Tuple{User: "group:shift_b#member", Relation: "manager", Object: "base:org~acme~PEK"},    // the object is acme's
			authz.Tuple{User: "group:shift_b#member", Relation: "admin", Object: "organization:globex"},    // the same
			authz.Tuple{User: "group:hangar_7#member", Relation: "assignee", Object: "role:part_releaser"}, // both are acme's
			authz.Tuple{User: "role:part_releaser#assignee", Relation: "can_publish", Object: "ontology:acme_parts"},
			authz.Tuple{User: "user:guest", Relation: "member", Object: "group:hangar_7"})
		f.byHand(t, separateOntology, authz.Tuple{User: "group:hangar_7#member", Relation: "engineer", Object: "base:SHA"})

		kept := []rightInStore{
			{"", "acme_member", "viewer", "ontology:acme_parts"},
			{"", "acme_member", "engineer", "base:SHA"},
			{separateOntology, "acme_member", "engineer", "base:SHA"},
			{"", "acme_member", "manager", "base:org~acme~PEK"},
			{"", "acme_member", "can_publish", "ontology:acme_parts"},
			{"", "guest", "engineer", "base:SHA"},
			{"", "globex_member", "admin", "organization:globex"},
			{"", "acme_admin", "admin", "organization:acme"},
			{"", "globex_admin", "owner", "ontology:globex_parts"},
			{"", "bob", "engineer", "base:CAN"},
		}
		lost := []rightInStore{
			{"", "acme_admin", "admin", "organization:default"},
			{"", "acme_admin", "owner", "ontology:globex_parts"},
			{"", "globex_member", "viewer", "ontology:acme_parts"},
			{"", "globex_member", "manager", "base:org~acme~PEK"},
			{"", "bob", "admin", "organization:globex"},
			{"", "acme_member", "engineer", "base:CAN"},
			{"", "globex_member", "engineer", "base:CAN"},
		}
		f.expect(t, true, slices.Concat(kept, lost)...)

		done, err := f.svc.SeparateOrganizationNames(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f.expect(t, true, kept...)
		f.expect(t, false, lost...)
		if want := []iam.UnrecordedTuple{{Tuple: unclear, Store: f.fga.StoreID}}; !slices.Equal(done.Unclear, want) {
			t.Errorf("left for an administrator: %v, want %v", done.Unclear, want)
		}
		if done.Converted != 7 || done.Deleted == 0 {
			t.Errorf("converted %d, want 7; deleted %d of its own", done.Converted, done.Deleted)
		}
		if n := f.sharedMembers(t, "") + f.sharedMembers(t, separateOntology); n != 0 {
			t.Errorf("%d groups have members of both organizations", n)
		}
		for _, ont := range []string{"", separateOntology} {
			for _, tu := range f.tuples(t, ont) {
				if strings.Contains(tu.User+" "+tu.Object+" ", "hangar_7") && !strings.Contains(tu.User+tu.Object, "org~acme~hangar_7") {
					t.Errorf("the store of ontology %q has %v", ont, tu)
				}
			}
		}

		// From now on a name without an organization means the default organization, also on an object of acme.
		// An iam-service of the former version that is still running writes its names again.
		if _, ok := f.svc.Store.(*iam.PGStore); ok { // the record in memory lasts as long as the process
			f.restart(t)
		}
		f.byHand(t, "", authz.Tuple{User: "group:shift_b#member", Relation: "engineer", Object: "base:org~acme~CTU"},
			authz.Tuple{User: "user:globex_member", Relation: "member", Object: "group:shift_b"},
			authz.Tuple{User: "role:org_admin#assignee", Relation: "admin", Object: "organization:acme"},
			authz.Tuple{User: "user:guest", Relation: "member", Object: "group:shift_b"})
		f.byHand(t, separateOntology, authz.Tuple{User: "user:globex_member", Relation: "member", Object: "group:shift_b"})
		done, err = f.svc.SeparateOrganizationNames(t.Context())
		if err != nil || done.Converted != 0 || done.Deleted != 3 || len(done.Unclear) != 0 {
			t.Errorf("the second start: %+v, %v, want 3 deleted", done, err)
		}
		f.expect(t, true, append(kept, rightInStore{"", "bob", "engineer", "base:org~acme~CTU"}, rightInStore{"", "guest", "engineer", "base:CAN"})...)
		f.expect(t, false, append(lost, rightInStore{"", "acme_member", "engineer", "base:org~acme~CTU"})...)
		if n := f.sharedMembers(t, "") + f.sharedMembers(t, separateOntology); n != 0 {
			t.Errorf("the second start: %d groups have members of both organizations", n)
		}
	})
}

// Up to version 1.2.0 a disabled account kept its tuples. It must not come back as a member of another organization's group.
func TestIntegrationUpgradeOfNamesWithADisabledAccount(t *testing.T) {
	f := newOrganizationsFixture(t)
	f.sameNames(t)
	f.asBefore(t)
	f.byHand(t, "", authz.Tuple{User: "group:shift_b#member", Relation: "engineer", Object: "base:CAN"})
	u, err := f.svc.Store.GetUserByUsername(t.Context(), "acme_member")
	if err != nil {
		t.Fatal(err)
	}
	u.Status = iam.UserStatusDisabled
	if err := f.svc.Store.UpsertUser(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SeparateOrganizationNames(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.expect(t, false, rightInStore{"", "acme_member", "engineer", "base:CAN"})
	f.expect(t, true, rightInStore{"", "bob", "engineer", "base:CAN"})
}

// OpenFGA takes no name with a space, and none with more than 256 characters. The former name of a group may have been
// short enough. Such groups do not stop the others from getting their names.
func TestIntegrationUpgradeWithNamesThatOpenFGARefuses(t *testing.T) {
	f := newOrganizationsFixture(t)
	f.sameNames(t)
	acme, long := f.tokenOf(t, "acme_admin"), strings.Repeat("x", 246)
	groups := []string{"grp-acme-shift", "grp-acme-hangar"}
	for id, name := range map[string]string{"grp-acme-space": "night shift", "grp-acme-long": long} {
		f.must(t, acme, "POST", "/groups", map[string]any{"id": id, "orgId": "acme", "name": id})
		if err := iam.SetNameUnchecked(t.Context(), f.svc.Store, "group", id, name); err != nil {
			t.Fatal(err)
		}
		groups = append(groups, id)
	}
	f.must(t, acme, "PUT", "/users/usr-acme", map[string]any{"groupIds": groups})
	f.asBefore(t)
	guest := authz.Tuple{User: "user:guest", Relation: "member", Object: "group:" + long}
	f.byHand(t, "", guest)

	done, err := f.svc.SeparateOrganizationNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []iam.UnrecordedTuple{{Tuple: guest, Store: f.fga.StoreID}}; !slices.Equal(done.Unclear, want) {
		t.Errorf("left for an administrator: %v, want %v", done.Unclear, want)
	}
	f.expect(t, true, rightInStore{"", "acme_member", "viewer", "ontology:acme_parts"})
	if n := f.sharedMembers(t, ""); n != 0 {
		t.Errorf("%d groups have members of both organizations", n)
	}
}

// fga-sync has its own record of the tuples that it derived from objects. It gives those of other organizations their
// new names itself; the ones on objects of the default organization keep theirs.
func TestIntegrationUpgradeLeavesDerivedTuplesOfTheDefaultOrganization(t *testing.T) {
	f := newOrganizationsFixtureWith(t, newPGStore(t))
	f.sameNames(t)
	f.asBefore(t)
	pool := f.svc.Store.(*iam.PGStore).Pool
	t.Cleanup(func() {
		admin, err := pgxpool.New(context.Background(), os.Getenv("ONTO_TEST_DSN"))
		if err != nil {
			t.Error(err)
			return
		}
		defer admin.Close()
		if _, err := admin.Exec(context.Background(), `DELETE FROM authz.derived_tuple WHERE ontology = 'names'`); err != nil {
			t.Error(err)
		}
	})
	ofDefault := authz.Tuple{User: "group:hangar_7#member", Relation: "engineer", Object: "base:HGH"}
	ofAcme := authz.Tuple{User: "group:hangar_7#member", Relation: "engineer", Object: "base:org~acme~HGH"}
	f.byHand(t, "", ofDefault, ofAcme)
	for org, tu := range map[string]authz.Tuple{"default": ofDefault, "acme": ofAcme} {
		ctx := tenant.WithOrg(t.Context(), org)
		if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO authz.derived_tuple (org_id, ontology, object_type, object_pk, fga_user, relation, fga_object) VALUES ($1, 'names', 'Base', 'HGH', $2, $3, $4)`,
				org, tu.User, tu.Relation, tu.Object)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	done, err := f.svc.SeparateOrganizationNames(t.Context())
	if err != nil || done.Converted != 1 || len(done.Unclear) != 0 {
		t.Fatalf("%+v, %v, want 1 converted", done, err)
	}
	have := f.tuples(t, "")
	for tu, want := range map[authz.Tuple]bool{
		ofDefault: true, ofAcme: false,
		{User: "group:org~acme~hangar_7#member", Relation: "engineer", Object: "base:org~acme~HGH"}: true,
	} {
		if slices.Contains(have, tu) != want {
			t.Errorf("OpenFGA has %v: %v, want %v", tu, !want, want)
		}
	}
}

// Members keep their rights while a store cannot be reached, and lose no more than the ones of others afterwards.
func TestIntegrationUpgradeOfNamesAfterAnOutage(t *testing.T) {
	f := newOrganizationsFixture(t)
	f.sameNames(t)
	f.asBefore(t)
	f.byHand(t, separateOntology, authz.Tuple{User: "group:hangar_7#member", Relation: "engineer", Object: "base:SHA"})
	right := rightInStore{separateOntology, "acme_member", "engineer", "base:SHA"}

	var down atomic.Bool
	down.Store(true)
	f.fga.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if down.Load() && strings.HasSuffix(r.URL.Path, "/stores/"+f.fga.StoreOf(separateOntology)+"/write") {
			return nil, errors.New("connection refused")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	if done, err := f.svc.SeparateOrganizationNames(t.Context()); err == nil {
		t.Fatalf("a store that cannot be reached does not matter: %+v", done)
	}
	f.expect(t, true, right)
	if n := f.sharedMembers(t, ""); n != 0 {
		t.Errorf("%d groups in the store that can be reached have members of both organizations", n)
	}

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		f.svc.KeepSeparatingOrganizationNames(t.Context(), 10*time.Millisecond)
	}()
	down.Store(false)
	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		t.Fatal("the names still have no organizations")
	}
	f.expect(t, true, right)
	if n := f.sharedMembers(t, separateOntology); n != 0 {
		t.Errorf("%d groups in the store that was away have members of both organizations", n)
	}
}

// IAM must not accept a name that OpenFGA refuses once the organization is part of it.
func TestIntegrationLongestNamesInAnOrganization(t *testing.T) {
	eachTables(t, func(t *testing.T, f *organizationsFixture) {
		admin := f.tokenOf(t, "acme_admin")
		for path, longest := range map[string]int{"/groups": 241, "/roles": 242} {
			f.must(t, admin, "POST", path, map[string]any{"name": strings.Repeat("x", longest)})
			if status, out := f.call(t, admin, "POST", path, map[string]any{"name": strings.Repeat("y", longest+1)}); status != http.StatusBadRequest || out["errorCode"] != "NAME_NOT_ALLOWED" {
				t.Errorf("%s with a name that is too long: %d %v", path, status, out)
			}
		}
		f.addGroup(t, admin, "acme", strings.Repeat("z", 241), "usr-acme")
		for _, ontology := range []string{"", separateOntology} {
			f.expect(t, true, rightInStore{ontology, "acme_member", "member", "group:org~acme~" + strings.Repeat("z", 241)})
		}
		if out := f.must(t, f.admin, "GET", "/fga/tuples/outstanding", nil); out["refused"] != 0.0 || out["waiting"] != 0.0 {
			t.Errorf("OpenFGA lacks rights: %v", out)
		}
	})
}
