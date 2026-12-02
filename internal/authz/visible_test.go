package authz

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countingLister struct {
	calls   atomic.Int32
	sets    map[string][]string
	partial map[string]bool
	err     error
	gate    chan struct{}
}

func (l *countingLister) ListObjects(_ context.Context, user, _, _ string) (ListResult, error) {
	l.calls.Add(1)
	if l.gate != nil {
		<-l.gate
	}
	if l.err != nil {
		return ListResult{}, l.err
	}
	return ListResult{IDs: l.sets[user], Complete: !l.partial[user]}, nil
}

func TestVisibleSetsCache(t *testing.T) {
	l := &countingLister{sets: map[string][]string{"user:a": {"3", "1", "2"}}}
	clock := time.Unix(0, 0)
	s := &VisibleSets{Lister: l, TTL: time.Minute, now: func() time.Time { return clock }}
	ctx := context.Background()
	v, err := s.For(ctx, []string{"user:a"}, "viewer", "work_order")
	if err != nil || !v.Complete || strings.Join(v.IDs, ",") != "1,2,3" || !v.Has("2") || v.Has("9") {
		t.Fatalf("set = %+v, %v", v, err)
	}
	s.For(ctx, []string{"user:a"}, "viewer", "work_order") //nolint:errcheck
	if l.calls.Load() != 1 {
		t.Errorf("calls = %d, want 1 (cached)", l.calls.Load())
	}
	clock = clock.Add(2 * time.Minute)
	s.For(ctx, []string{"user:a"}, "viewer", "work_order") //nolint:errcheck
	if l.calls.Load() != 2 {
		t.Errorf("calls = %d, want 2 (expired)", l.calls.Load())
	}
	s.Flush()
	s.For(ctx, []string{"user:a"}, "viewer", "work_order")                        //nolint:errcheck
	s.For(WithHigherConsistency(ctx), []string{"user:a"}, "viewer", "work_order") //nolint:errcheck
	if l.calls.Load() != 4 {
		t.Errorf("calls = %d, want 4 (flush, then a higher-consistency read)", l.calls.Load())
	}
	s.TTL = -1
	s.For(ctx, []string{"user:a"}, "viewer", "work_order") //nolint:errcheck
	s.For(ctx, []string{"user:a"}, "viewer", "work_order") //nolint:errcheck
	if l.calls.Load() != 6 {
		t.Errorf("calls = %d, want 6 (cache disabled)", l.calls.Load())
	}
}

func TestVisibleSetsIntersectionAndLimits(t *testing.T) {
	l := &countingLister{sets: map[string][]string{
		"user:agent": {"1", "2", "3"}, "user:bob": {"2", "3", "4"}, "user:carol": {"1"}, "user:none": {},
	}, partial: map[string]bool{"user:carol": true}}
	s := &VisibleSets{Lister: l}
	ctx := context.Background()
	if v, _ := s.For(ctx, []string{"user:agent", "user:bob"}, "viewer", "t"); !v.Complete || strings.Join(v.IDs, ",") != "2,3" {
		t.Errorf("intersection = %+v", v)
	}
	if v, _ := s.For(ctx, []string{"user:agent", "user:carol"}, "viewer", "t"); v.Complete || v.Reason != ReasonTruncated {
		t.Errorf("with a partial set = %+v", v)
	}
	if v, _ := s.For(ctx, []string{"user:none", "user:carol"}, "viewer", "t"); !v.Complete || len(v.IDs) != 0 {
		t.Errorf("an empty complete set needs no intersection: %+v", v)
	}
	s.MaxIDs = 2
	s.Flush()
	if v, _ := s.For(ctx, []string{"user:agent"}, "viewer", "t"); v.Complete || v.Reason != ReasonTooMany || v.IDs != nil {
		t.Errorf("above MaxIDs = %+v", v)
	}
	l.err = errors.New("down")
	s.Flush()
	if _, err := s.For(ctx, []string{"user:agent"}, "viewer", "t"); err == nil {
		t.Error("errors must be returned")
	}
	l.err = nil
	if v, err := s.For(ctx, []string{"user:agent"}, "viewer", "t"); err != nil || v.Reason != ReasonTooMany {
		t.Errorf("errors must not be cached: %+v, %v", v, err)
	}
}

func TestVisibleSetsDeduplicatesConcurrentMisses(t *testing.T) {
	l := &countingLister{sets: map[string][]string{"user:a": {"1"}}, gate: make(chan struct{})}
	s := &VisibleSets{Lister: l}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := s.For(context.Background(), []string{"user:a"}, "viewer", "t"); err != nil || !v.Has("1") {
				t.Errorf("set = %+v, %v", v, err)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond) // let every goroutine reach the in-flight call
	close(l.gate)
	wg.Wait()
	if n := l.calls.Load(); n != 1 {
		t.Errorf("ListObjects calls = %d, want 1", n)
	}
}

func TestVisibleSetsFromEnv(t *testing.T) {
	for _, k := range []string{"ONTO_QUERY_PUSHDOWN", "ONTO_QUERY_PUSHDOWN_MAX_IDS", "ONTO_FGA_LIST_MAX_RESULTS",
		"ONTO_FGA_LIST_DEADLINE", "ONTO_FGA_LIST_STREAMED", "ONTO_FGA_LIST_CACHE_TTL"} {
		t.Setenv(k, "")
	}
	if s, err := VisibleSetsFromEnv(AllowAll{}); s != nil || err != nil {
		t.Errorf("an authorizer that cannot list = %v, %v", s, err)
	}
	f := NewOpenFGA("http://fga", "st", "m1")
	t.Setenv("ONTO_FGA_LIST_MAX_RESULTS", "5000")
	t.Setenv("ONTO_FGA_LIST_DEADLINE", "10s")
	t.Setenv("ONTO_FGA_LIST_STREAMED", "true")
	t.Setenv("ONTO_FGA_LIST_CACHE_TTL", "0")
	t.Setenv("ONTO_QUERY_PUSHDOWN_MAX_IDS", "50000")
	s, err := VisibleSetsFromEnv(f)
	if err != nil || s == nil || s.ModelID != "m1" || s.MaxIDs != 50000 || s.TTL >= 0 {
		t.Fatalf("sets = %+v, %v", s, err)
	}
	if f.ListMaxResults != 5000 || f.ListDeadline != 10*time.Second || !f.ListStreamed {
		t.Errorf("client = %+v", f)
	}
	t.Setenv("ONTO_QUERY_PUSHDOWN", "off")
	if s, err := VisibleSetsFromEnv(f); s != nil || err != nil {
		t.Errorf("off = %v, %v", s, err)
	}
	for k, v := range map[string]string{"ONTO_QUERY_PUSHDOWN": "maybe", "ONTO_FGA_LIST_DEADLINE": "soon",
		"ONTO_FGA_LIST_MAX_RESULTS": "-1", "ONTO_FGA_LIST_CACHE_TTL": "-5s"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv("ONTO_QUERY_PUSHDOWN", "on")
			t.Setenv(k, v)
			if _, err := VisibleSetsFromEnv(NewOpenFGA("http://fga", "st", "")); err == nil {
				t.Errorf("%s=%s must be rejected", k, v)
			}
		})
	}
}
