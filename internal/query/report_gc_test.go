package query

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

type fakeReportBlobStore struct {
	objects []struct {
		key          string
		size         int64
		lastModified time.Time
	}
	deleted []string
}

func (f *fakeReportBlobStore) EachObjectWithMeta(_ context.Context, _ string, fn func(key string, size int64, lastModified time.Time)) error {
	for _, o := range f.objects {
		fn(o.key, o.size, o.lastModified)
	}
	return nil
}

func (f *fakeReportBlobStore) DeleteObject(_ context.Context, key string) error {
	f.deleted = append(f.deleted, key)
	return nil
}

func TestSweepOrphanReportObjectsRespectsGracePeriodReferencesAndFailSafeLookup(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store := &fakeReportBlobStore{
		objects: []struct {
			key          string
			size         int64
			lastModified time.Time
		}{
			{key: "reports/default/mro/r1/referenced-old.pdf", size: 100, lastModified: now.Add(-5 * time.Hour)},
			{key: "reports/default/mro/r1/orphan-recent.pdf", size: 100, lastModified: now.Add(-30 * time.Minute)},
			{key: "reports/default/mro/r1/orphan-old-1.pdf", size: 100, lastModified: now.Add(-3 * time.Hour)},
			{key: "reports/org2/mro/r2/orphan-old-2.pdf", size: 200, lastModified: now.Add(-24 * time.Hour)},
		},
	}

	// 1. Fail-safe: DB lookup error deletes zero objects.
	if n, err := sweepOrphanReportObjectsWithLookup(context.Background(), store, func(context.Context) (map[string]bool, error) {
		return nil, errors.New("db unavailable")
	}, now, DefaultOrphanReportGracePeriod, 50); err == nil || n != 0 || len(store.deleted) != 0 {
		t.Fatalf("expected fail-safe 0 deletes on DB error, got n=%d err=%v deleted=%v", n, err, store.deleted)
	}

	// 2. Normal sweep deletes only orphans older than 2h grace period, leaving referenced & recent files untouched.
	n, err := sweepOrphanReportObjectsWithLookup(context.Background(), store, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"reports/default/mro/r1/referenced-old.pdf": true}, nil
	}, now, DefaultOrphanReportGracePeriod, 50)
	if err != nil {
		t.Fatalf("sweep failed: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 deleted orphans, got %d (%v)", n, store.deleted)
	}
	want := []string{"reports/default/mro/r1/orphan-old-1.pdf", "reports/org2/mro/r2/orphan-old-2.pdf"}
	if !slices.Equal(store.deleted, want) {
		t.Fatalf("deleted = %v, want %v", store.deleted, want)
	}
}
