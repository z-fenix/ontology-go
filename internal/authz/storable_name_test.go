package authz

import (
	"strings"
	"testing"
)

func TestReasonsWhyNamesCannotBeStored(t *testing.T) {
	for _, c := range []struct{ name, relation, object, user string }{
		{"group:ops", "member", "", ""},
		{"group:张三", "member", "", ""},
		{"user:ACME\\ann|x/y@example.com~1", "", "", ""},
		{"group:", "", "empty", "empty"},
		{"group:a:b", "member", `":"`, `":"`},
		{"group:a#b", "member", `"#"`, `"#"`},
		{"group:a b", "member", "spaces", "spaces"},
		{"group:a\tb", "member", "control", "control"},
		{"user:*", "", `"*"`, `"*"`},
		{"user:a*b", "", "", ""},
		{"group:a*b", "member", "", `"*"`},
		{"user:" + strings.Repeat("x", 251), "", "", ""},
		{"user:" + strings.Repeat("x", 252), "", "by 1 characters", ""},
		{"user:" + strings.Repeat("x", 507), "", "long", ""},
		{"user:" + strings.Repeat("x", 510), "", "long", "by 3 bytes"},
		{"group:" + strings.Repeat("张", 167), "member", "", "by 2 bytes"},
	} {
		for what, got := range map[string]struct {
			err  error
			want string
		}{"object": {CheckObjectName(c.name), c.object}, "user": {CheckUserName(c.name, c.relation), c.user}} {
			if (got.err == nil) != (got.want == "") || got.err != nil && !strings.Contains(got.err.Error(), got.want) {
				t.Errorf("%.40q as %s: %v, want %q", c.name, what, got.err, got.want)
			}
		}
	}
}
