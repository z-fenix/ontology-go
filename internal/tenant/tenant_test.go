package tenant

import (
	"context"
	"testing"
)

func TestNormalizeAndContext(t *testing.T) {
	if got := OrgFrom(context.Background()); got != DefaultOrgID {
		t.Fatalf("default OrgFrom = %q, want %q", got, DefaultOrgID)
	}
	if got := OrgFromExplicit(context.Background()); got != "" {
		t.Fatalf("empty OrgFromExplicit = %q, want empty", got)
	}

	ctx := WithOrg(context.Background(), "Acme_Corp-1")
	if got := OrgFrom(ctx); got != "acme_corp-1" {
		t.Fatalf("OrgFrom = %q, want acme_corp-1", got)
	}
	if got := OrgFromExplicit(ctx); got != "acme_corp-1" {
		t.Fatalf("OrgFromExplicit = %q, want acme_corp-1", got)
	}

	for _, ok := range []string{"", "default", "tenant-a", "org_01"} {
		norm, err := NormalizeOrgID(ok)
		if err != nil {
			t.Fatalf("NormalizeOrgID(%q) unexpected err: %v", ok, err)
		}
		if ok == "" && norm != DefaultOrgID {
			t.Fatalf("empty NormalizeOrgID = %q, want default", norm)
		}
	}
	for _, bad := range []string{"-bad", "has space", "a;drop table", "org/sub"} {
		if _, err := NormalizeOrgID(bad); err == nil {
			t.Fatalf("NormalizeOrgID(%q) expected error, got nil", bad)
		}
	}

	if StrictRLSFrom(ctx) {
		t.Fatalf("StrictRLSFrom should default to false")
	}
	if !StrictRLSFrom(WithStrictRLS(ctx, true)) {
		t.Fatalf("StrictRLSFrom(true) should be true")
	}
}
