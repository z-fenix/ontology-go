package authz

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type plainAuthorizer struct{ calls int }

func (p *plainAuthorizer) Check(context.Context, string, string, string) (bool, error) {
	p.calls++
	return false, nil
}

func TestCheckWithSendsTheExtraRelationships(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = io.WriteString(w, `{"allowed":true}`)
	}))
	defer srv.Close()
	f := NewOpenFGA(srv.URL, "S", "")
	extra := []Tuple{{User: "site:SHA", Relation: "site", Object: "material:M-2"}}
	if ok, err := CheckWith(context.Background(), f, "user:alice", "viewer", "material:M-2", extra); err != nil || !ok {
		t.Fatalf("check = %v, %v", ok, err)
	}
	if want := `{"tuple_key":{"user":"user:alice","relation":"viewer","object":"material:M-2"},` +
		`"contextual_tuples":{"tuple_keys":[{"user":"site:SHA","relation":"site","object":"material:M-2"}]}}`; body != want {
		t.Errorf("request = %s\nwant %s", body, want)
	}
	if _, err := CheckWith(context.Background(), f, "user:alice", "viewer", "material:M-2", nil); err != nil ||
		body != `{"tuple_key":{"user":"user:alice","relation":"viewer","object":"material:M-2"}}` {
		t.Errorf("request without extra relationships = %s, %v", body, err)
	}
	// An authorizer that knows no contextual relationships decides without them.
	p := &plainAuthorizer{}
	if ok, err := CheckWith(context.Background(), p, "user:alice", "viewer", "material:M-2", extra); ok || err != nil || p.calls != 1 {
		t.Errorf("plain authorizer: %v, %v after %d calls", ok, err, p.calls)
	}
}
