//go:build integration

package authz_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/authz/authztest"
)

// The checks must neither allow a name that OpenFGA refuses nor refuse one that it stores.
func TestIntegrationNamesAreCheckedLikeOpenFGADoes(t *testing.T) {
	fga := authztest.Store(t, os.Getenv("ONTO_TEST_FGA_URL"))
	ids := []string{"*", "**", "a*b", "*a"}
	special := []rune{0x00a0, 0x00ad, 0x1680, 0x2000, 0x2003, 0x2007, 0x200b, 0x200d, 0x2028, 0x2029, 0x202e, 0x202f, 0x205f, 0x3000, 0xfeff, 0xfffd, '张', '😀'}
	for r := rune(0); r < 0xa0; r++ {
		special = append(special, r)
	}
	for _, r := range special {
		ids = append(ids, "a"+string(r)+"b", string(r)+"a", "a"+string(r))
	}
	object := func(typ string) func(id string) (error, authz.Tuple) {
		user, relation := "user:ann", map[string]string{"group": "member", "role": "assignee", "application": "org"}[typ]
		if typ == "application" {
			user = "organization:default"
		}
		return func(id string) (error, authz.Tuple) {
			return authz.CheckObjectName(typ + ":" + id), authz.Tuple{User: user, Relation: relation, Object: typ + ":" + id}
		}
	}
	user := func(typ, has, relation, object string) func(id string) (error, authz.Tuple) {
		return func(id string) (error, authz.Tuple) {
			name := typ + ":" + id
			err := authz.CheckUserName(name, has)
			if has != "" {
				name += "#" + has
			}
			return err, authz.Tuple{User: name, Relation: relation, Object: object}
		}
	}
	for _, c := range []struct {
		what string
		room int // bytes or characters that OpenFGA leaves for the ID
		try  func(id string) (error, authz.Tuple)
	}{
		{"user", 507, user("user", "", "member", "group:ops")},
		{"organization", 499, user("organization", "", "org", "resource:r")},
		{"members of a group", 499, user("group", "member", "assignee", "role:r")},
		{"those with a role", 498, user("role", "assignee", "admin", "organization:default")},
		{"group", 250, object("group")},
		{"role", 251, object("role")},
		{"application", 244, object("application")},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			ids := slices.Clone(ids)
			for _, char := range []string{"x", "张", "😀"} {
				for _, n := range []int{c.room / len(char), c.room} {
					ids = append(ids, strings.Repeat(char, n-1), strings.Repeat(char, n), strings.Repeat(char, n+1))
				}
			}
			for _, id := range ids {
				check, tuple := c.try(id)
				err := fga.WriteTuples(t.Context(), []authz.Tuple{tuple}, nil)
				if err != nil && !errors.Is(err, authz.ErrInvalidTuple) {
					t.Fatal(err)
				}
				if (err == nil) != (check == nil) {
					t.Errorf("%.20q (%d bytes): OpenFGA says %v, but the check says %v", id, len(id), err, check)
				}
			}
		})
	}
}
