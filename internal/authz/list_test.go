package authz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

func fgaServer(t *testing.T, handle func(path string, body map[string]any, w http.ResponseWriter)) *OpenFGA {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		handle(r.URL.Path, body, w)
	}))
	t.Cleanup(srv.Close)
	return NewOpenFGA(srv.URL, "st1", "m1")
}

func TestListObjects(t *testing.T) {
	var got map[string]any
	f := fgaServer(t, func(path string, body map[string]any, w http.ResponseWriter) {
		if path != "/stores/st1/list-objects" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		got = body
		_, _ = w.Write([]byte(`{"objects":["work_order:WO-2","work_order:WO-1","work_order:WO-2","aircraft:B-1"]}`))
	})
	res, err := f.ListObjects(context.Background(), "user:alice", "viewer", "work_order")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(res.IDs)
	if strings.Join(res.IDs, ",") != "WO-1,WO-2" || !res.Complete {
		t.Errorf("result = %+v (prefix stripped, duplicates and other types dropped)", res)
	}
	if got["user"] != "user:alice" || got["relation"] != "viewer" || got["type"] != "work_order" ||
		got["authorization_model_id"] != "m1" || got["consistency"] != nil {
		t.Errorf("request = %v", got)
	}

	if _, err := f.ListObjects(WithHigherConsistency(context.Background()), "user:alice", "viewer", "work_order"); err != nil {
		t.Fatal(err)
	}
	if got["consistency"] != "HIGHER_CONSISTENCY" {
		t.Errorf("consistency = %v", got["consistency"])
	}
}

func TestListObjectsIncomplete(t *testing.T) {
	f := fgaServer(t, func(_ string, _ map[string]any, w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"objects":["work_order:a","work_order:b"]}`))
	})
	f.ListMaxResults = 2
	if res, err := f.ListObjects(context.Background(), "user:u", "viewer", "work_order"); err != nil || res.Complete {
		t.Errorf("a result at the cap may be cut short: %+v, %v", res, err)
	}

	slow := fgaServer(t, func(_ string, _ map[string]any, w http.ResponseWriter) {
		time.Sleep(60 * time.Millisecond)
		_, _ = w.Write([]byte(`{"objects":["work_order:a"]}`))
	})
	slow.ListDeadline = 50 * time.Millisecond
	if res, err := slow.ListObjects(context.Background(), "user:u", "viewer", "work_order"); err != nil || res.Complete {
		t.Errorf("a call that used the deadline may be cut short: %+v, %v", res, err)
	}
}

func TestStreamedListObjects(t *testing.T) {
	f := fgaServer(t, func(path string, _ map[string]any, w http.ResponseWriter) {
		if path != "/stores/st1/streamed-list-objects" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("{\"result\":{\"object\":\"work_order:a\"}}\n{\"result\":{\"object\":\"work_order:b\"}}\n{\"result\":{\"object\":\"work_order:c\"}}\n"))
	})
	f.ListStreamed = true
	f.ListMaxResults = 2 // the streamed endpoint has no result cap
	res, err := f.ListObjects(context.Background(), "user:u", "viewer", "work_order")
	if err != nil || len(res.IDs) != 3 || !res.Complete {
		t.Errorf("streamed = %+v, %v", res, err)
	}

	bad := fgaServer(t, func(_ string, _ map[string]any, w http.ResponseWriter) {
		_, _ = w.Write([]byte("{\"result\":{\"object\":\"work_order:a\"}}\n{\"error\":{\"code\":4,\"message\":\"deadline exceeded\"}}\n"))
	})
	bad.ListStreamed = true
	if _, err := bad.ListObjects(context.Background(), "user:u", "viewer", "work_order"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("stream error = %v, want ErrUnavailable", err)
	}
}

func TestListObjectsServerError(t *testing.T) {
	f := fgaServer(t, func(_ string, _ map[string]any, w http.ResponseWriter) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := f.ListObjects(context.Background(), "user:u", "viewer", "work_order"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestCheckSendsConsistency(t *testing.T) {
	var got map[string]any
	f := fgaServer(t, func(_ string, body map[string]any, w http.ResponseWriter) {
		got = body
		_, _ = w.Write([]byte(`{"allowed":true}`))
	})
	if ok, err := f.Check(WithHigherConsistency(context.Background()), "user:a", "viewer", "work_order:1"); !ok || err != nil {
		t.Fatalf("check = %v, %v", ok, err)
	}
	if got["consistency"] != "HIGHER_CONSISTENCY" {
		t.Errorf("request = %v", got)
	}
}
