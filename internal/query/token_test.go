package query

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
)

func TestPageTokenBeforeTheUpgradeHasExpired(t *testing.T) {
	s, _ := fixture(t)
	ont, _ := s.Ontologies.Active(context.Background())
	old := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"o":2,"v":%d,"q":%q,"m":"pushdown"}`, ont.Version, queryHash("WorkOrder", SearchRequest{})))
	if _, err := s.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageToken: old}); code(t, err) != "PAGE_TOKEN_EXPIRED" {
		t.Fatalf("err = %v", err)
	}
}

func TestPageTokenHidesWhereTheScanStopped(t *testing.T) {
	// The scan stops at MaxScan candidates, at an object that alice must not see.
	s, st := fixture(t)
	st.objs = nil
	deny := map[string]bool{}
	for i := range MaxScan + 1 {
		o := wo(fmt.Sprintf("SECRET-%05d", i), "B-1234", "1")
		st.objs = append(st.objs, o)
		deny["user:alice|work_order:"+o.Ref.PK] = i < MaxScan
	}
	s.Authz = denyAuthz{deny: deny}
	first, err := s.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageSize: 10})
	if err != nil || !first.ScanLimited || len(first.Data) != 0 || first.NextPageToken == "" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(first.NextPageToken, pageTokenPrefix))
	if strings.Contains(string(raw), "SECRET") {
		t.Errorf("the token names an object that the caller may not see: %q", raw)
	}
	next, err := s.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageSize: 10, PageToken: first.NextPageToken})
	if err != nil || len(next.Data) != 1 || next.NextPageToken != "" {
		t.Fatalf("next = %+v, %v", next, err)
	}
}

func TestPageTokensNeedTheSameKey(t *testing.T) {
	a := processTokens()
	b, err := NewPageTokens(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	after := &objstore.Position{PK: "WO-1"}
	if got, err := a.decode(a.encode(after, 3, "q"), 3, "q"); err != nil || got.PK != "WO-1" {
		t.Fatalf("decode = %+v, %v", got, err)
	}
	if _, err := b.decode(a.encode(after, 3, "q"), 3, "q"); code(t, err) != "INVALID_PAGE_TOKEN" {
		t.Errorf("token of another key: %v", err)
	}
	if _, err := NewPageTokens([]byte("short")); err == nil {
		t.Error("a short key was accepted")
	}
}
