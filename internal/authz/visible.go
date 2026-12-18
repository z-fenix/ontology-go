package authz

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// Reasons a visible set cannot be used for push-down.
const (
	ReasonTruncated = "truncated"
	ReasonTooMany   = "too_many"
)

// Visible is the set of objects of one type that a principal may access.
type Visible struct {
	ids map[string]struct{}
	// IDs is sorted; nil when the set is incomplete.
	IDs []string
	// Complete reports that IDs holds every accessible object.
	Complete bool
	// Reason explains an incomplete set (ReasonTruncated or ReasonTooMany).
	Reason string
}

// NewVisible builds a complete set from ids.
func NewVisible(ids []string) *Visible {
	v := &Visible{ids: make(map[string]struct{}, len(ids)), Complete: true}
	for _, id := range ids {
		v.ids[id] = struct{}{}
	}
	v.IDs = make([]string, 0, len(v.ids))
	for id := range v.ids {
		v.IDs = append(v.IDs, id)
	}
	sort.Strings(v.IDs)
	return v
}

// Has reports whether id is in a complete set.
func (v *Visible) Has(id string) bool {
	_, ok := v.ids[id]
	return ok
}

func incomplete(reason string) *Visible {
	return &Visible{Reason: reason}
}

// intersect keeps the objects present in every set; it is incomplete if any input is.
func intersect(sets []*Visible) *Visible {
	for _, s := range sets {
		if !s.Complete {
			return incomplete(s.Reason)
		}
	}
	var keep []string
	for _, id := range sets[0].IDs {
		in := true
		for _, s := range sets[1:] {
			if !s.Has(id) {
				in = false
				break
			}
		}
		if in {
			keep = append(keep, id)
		}
	}
	return NewVisible(keep)
}

// VisibleSets resolves and caches visible sets through a Lister. One cached set answers every
// query a user makes on a type until it expires, instead of one Check per candidate row.
//
// Staleness: a set can be up to TTL old. Flush (wired to the fga_tuples notification sent by
// fga-sync) drops all sets when derived tuples change; tuples written by other tools are picked up
// when the TTL expires. Requests marked WithHigherConsistency bypass the cache.
type VisibleSets struct {
	// Lister enumerates objects (an *OpenFGA).
	Lister Lister

	// ModelID is part of the cache key, so sets computed under another model are never reused.
	ModelID string

	// TTL is how long a set is cached (default 10s; negative disables caching).
	TTL time.Duration

	// MaxIDs is the largest set used for push-down (default 10000); larger sets are reported
	// incomplete with ReasonTooMany, so callers fall back to per-object checks.
	MaxIDs int

	// MaxEntries bounds the number of cached sets (default 10000).
	MaxEntries int

	now      func() time.Time
	mu       sync.Mutex
	entries  map[string]cachedSet
	inflight map[string]*listCall
	gen      uint64
}

type cachedSet struct {
	set *Visible
	exp time.Time
}

type listCall struct {
	done chan struct{}
	set  *Visible
	err  error
}

func (s *VisibleSets) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *VisibleSets) ttl() time.Duration {
	if s.TTL == 0 {
		return 10 * time.Second
	}
	return s.TTL
}

func (s *VisibleSets) maxIDs() int {
	if s.MaxIDs > 0 {
		return s.MaxIDs
	}
	return 10000
}

// Flush drops every cached set (call it after tuples change).
func (s *VisibleSets) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = nil
	s.gen++
}

// For returns the primary keys of the objects of fgaType in the organization of ctx on which every one of users
// (OpenFGA notation, "user:alice") holds relation. Agents pass themselves and the user they act for. An incomplete result must
// not be used to filter: callers fall back to per-object checks.
func (s *VisibleSets) For(ctx context.Context, users []string, relation, fgaType string) (*Visible, error) {
	return s.resolve(ctx, users, relation, fgaType, tenant.OrgFrom(ctx))
}

// ForScopes is For on a type that no object type is bound to (base, group): its ids have no organization.
func (s *VisibleSets) ForScopes(ctx context.Context, users []string, relation, fgaType string) (*Visible, error) {
	return s.resolve(ctx, users, relation, fgaType, "")
}

// resolve lists the objects of one organization, or every id of the type when org is empty.
func (s *VisibleSets) resolve(ctx context.Context, users []string, relation, fgaType, org string) (*Visible, error) {
	if len(users) == 0 {
		return NewVisible(nil), nil
	}
	sets := make([]*Visible, 0, len(users))
	for _, u := range users {
		v, err := s.one(ctx, u, relation, fgaType, org)
		if err != nil {
			return nil, err
		}
		if v.Complete && len(v.IDs) == 0 {
			return v, nil // nothing to intersect with
		}
		sets = append(sets, v)
	}
	if len(sets) == 1 {
		return sets[0], nil
	}
	return intersect(sets), nil
}

func (s *VisibleSets) one(ctx context.Context, user, relation, fgaType, org string) (*Visible, error) {
	ont := omsclient.OntologyFromContext(ctx)
	key := strings.Join([]string{ont, org, user, relation, fgaType, s.ModelID}, "\x00")
	fresh := HigherConsistency(ctx)
	s.mu.Lock()
	if !fresh {
		if e, ok := s.entries[key]; ok && s.ttl() > 0 && s.clock().Before(e.exp) {
			s.mu.Unlock()
			metrics.CountFGAListCache(true)
			return e.set, nil
		}
		if c, ok := s.inflight[key]; ok {
			s.mu.Unlock()
			select {
			case <-c.done:
				return c.set, c.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	c := &listCall{done: make(chan struct{})}
	if !fresh {
		if s.inflight == nil {
			s.inflight = map[string]*listCall{}
		}
		s.inflight[key] = c
	}
	gen := s.gen
	s.mu.Unlock()
	metrics.CountFGAListCache(false)

	res, err := s.Lister.ListObjects(ctx, user, relation, fgaType)
	if org != "" {
		res.IDs = objectPKs(ctx, res.IDs)
	}
	switch {
	case err != nil:
		c.err = err
	case !res.Complete:
		c.set = incomplete(ReasonTruncated)
	case len(res.IDs) > s.maxIDs():
		c.set = incomplete(ReasonTooMany)
	default:
		c.set = NewVisible(res.IDs)
	}
	close(c.done)

	s.mu.Lock()
	defer s.mu.Unlock()
	if !fresh {
		delete(s.inflight, key)
	}
	// Cache only results computed after the last Flush, and only on success.
	if err == nil && s.ttl() > 0 && gen == s.gen {
		limit := s.MaxEntries
		if limit <= 0 {
			limit = 10000
		}
		if s.entries == nil || len(s.entries) >= limit {
			s.entries = map[string]cachedSet{} // simple bound: start over when full
		}
		s.entries[key] = cachedSet{set: c.set, exp: s.clock().Add(s.ttl())}
	}
	return c.set, c.err
}

// TuplesChannel is the PostgreSQL notification channel fga-sync signals after writing tuples.
const TuplesChannel = "fga_tuples"

// ListenInvalidations flushes sets whenever fga-sync reports written tuples (LISTEN fga_tuples),
// and on every (re)connect, since notifications sent while disconnected are lost.
func ListenInvalidations(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), sets *VisibleSets) {
	for ctx.Err() == nil {
		err := listenTuples(ctx, connect, sets)
		if ctx.Err() != nil {
			return
		}
		slog.WarnContext(ctx, "fga_tuples listener error, reconnecting", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func listenTuples(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), sets *VisibleSets) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+TuplesChannel); err != nil {
		return err
	}
	sets.Flush()
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		sets.Flush()
	}
}

// VisibleSetsFromEnv configures permission push-down for az:
//
//   - ONTO_QUERY_PUSHDOWN: on (default) | off
//   - ONTO_QUERY_PUSHDOWN_MAX_IDS: largest visible set used in SQL (default 10000)
//   - ONTO_FGA_LIST_MAX_RESULTS / ONTO_FGA_LIST_DEADLINE: must mirror the OpenFGA server's
//     OPENFGA_LIST_OBJECTS_MAX_RESULTS (default 1000) and OPENFGA_LIST_OBJECTS_DEADLINE (default 3s)
//   - ONTO_FGA_LIST_STREAMED: true uses streamed-list-objects (no result cap, deadline only)
//   - ONTO_FGA_LIST_CACHE_TTL: visible-set cache lifetime (default 10s; 0 disables the cache)
//
// It returns nil (per-object checks) when push-down is off or az cannot list objects.
func VisibleSetsFromEnv(az Authorizer) (*VisibleSets, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_QUERY_PUSHDOWN"))) {
	case "", "on", "true", "auto":
	case "off", "false":
		return nil, nil
	default:
		return nil, fmt.Errorf("ONTO_QUERY_PUSHDOWN must be on or off")
	}
	lister, ok := az.(Lister)
	if !ok {
		return nil, nil
	}
	sets := &VisibleSets{Lister: lister}
	if f, ok := az.(*OpenFGA); ok {
		sets.ModelID = f.ModelID
		n, err := envInt("ONTO_FGA_LIST_MAX_RESULTS")
		if err != nil {
			return nil, err
		}
		f.ListMaxResults = n
		d, err := envDuration("ONTO_FGA_LIST_DEADLINE")
		if err != nil {
			return nil, err
		}
		f.ListDeadline = d
		if v := os.Getenv("ONTO_FGA_LIST_STREAMED"); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("ONTO_FGA_LIST_STREAMED: %v", err)
			}
			f.ListStreamed = b
		}
	}
	n, err := envInt("ONTO_QUERY_PUSHDOWN_MAX_IDS")
	if err != nil {
		return nil, err
	}
	sets.MaxIDs = n
	if v := os.Getenv("ONTO_FGA_LIST_CACHE_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if v == "0" {
			d, err = 0, nil
		}
		if err != nil || d < 0 {
			return nil, fmt.Errorf("ONTO_FGA_LIST_CACHE_TTL must be a duration such as 10s, or 0")
		}
		sets.TTL = d
		if d == 0 {
			sets.TTL = -1 // disabled
		}
	}
	return sets, nil
}

func envInt(name string) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}

func envDuration(name string) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 3s", name)
	}
	return d, nil
}
