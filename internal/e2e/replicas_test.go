//go:build integration

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const leaseTTL = 3 * time.Second

// replicaSet are the processes of a service of which one works and the others wait.
type replicaSet struct {
	p       *platform
	service string
	procs   map[string]*process // by address of the metrics
}

func (p *platform) replicaSet(t *testing.T, service string, n int) *replicaSet {
	t.Helper()
	s := &replicaSet{p: p, service: service, procs: map[string]*process{}}
	for range n {
		s.add(t)
	}
	return s
}

func (s *replicaSet) add(t *testing.T) string {
	t.Helper()
	addr := freeAddress(t)
	s.procs[addr] = s.p.startReplica(t, s.service, "-"+addr, map[string]string{"ONTO_METRICS_ADDR": addr, "ONTO_LEASE_TTL": leaseTTL.String(),
		"ONTO_INDEXER_INTERVAL": "100ms", "ONTO_FGA_SYNC_INTERVAL": "100ms"})
	return addr
}

// working returns the replicas that say they work on the mro ontology. A paused one says nothing.
func (s *replicaSet) working() (out []string) {
	client := &http.Client{Timeout: time.Second}
	for addr := range s.procs {
		res, err := client.Get("http://" + addr + "/metrics")
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if strings.Contains(string(body), fmt.Sprintf(`onto_work_lease_held{ontology="mro",org="default",worker=%q} 1`, s.service)) {
			out = append(out, addr)
		}
	}
	return out
}

// worker waits until exactly one replica works, other than not.
func (s *replicaSet) worker(t *testing.T, not string) string {
	t.Helper()
	var out []string
	eventually(t, "a working "+s.service, func() bool {
		out = s.working()
		return len(out) == 1 && out[0] != not
	})
	return out[0]
}

// pause stops the process of a replica between two transactions. While one is open, no other replica may take over:
// Kubernetes restarts a process that does not answer, which ends its transactions.
func (s *replicaSet) pause(t *testing.T, db *pgxpool.Pool, addr string) {
	t.Helper()
	eventually(t, "a moment without an open transaction", func() bool {
		_ = s.procs[addr].Signal(syscall.SIGSTOP)
		time.Sleep(100 * time.Millisecond) // until PostgreSQL has finished what it was asked for
		var free bool
		if err := db.QueryRow(t.Context(), `SELECT count(*) = 1 FROM (SELECT 1 FROM ops.work_lease
WHERE org_id = 'default' AND worker = $1 AND ontology = 'mro' FOR UPDATE SKIP LOCKED) l`, s.service).Scan(&free); err == nil && free {
			return true
		}
		_ = s.procs[addr].Signal(syscall.SIGCONT)
		return false
	})
}

// replicasTakeOver kills and pauses the working replicas of the indexer and of fga-sync while the maintenance
// database changes all the time. Every change arrives, none arrives twice or after a later one, and the permissions
// are those of the last change.
func (p *platform) replicasTakeOver(t *testing.T) {
	db, err := pgxpool.New(t.Context(), p.env["ONTO_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	services := []*replicaSet{p.replicaSet(t, "indexer", 2), p.replicaSet(t, "fga-sync", 2)}

	const orders = 20
	prefix := fmt.Sprintf("WO-%x-", time.Now().UnixNano()) // OpenFGA may still have the tuples of an earlier test
	var last [orders]int                                   // the number in the last change of every work order
	var changes atomic.Int64
	var writer sync.WaitGroup
	stop := make(chan struct{})
	source, err := pgx.Connect(t.Context(), p.env["ONTO_SOURCE_MRO_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	writer.Go(func() {
		defer source.Close(t.Context()) //nolint:errcheck
		for n := 1; ; n++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			i := n % orders
			if _, err := source.Exec(t.Context(), `INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number, technician_id, updated_at)
VALUES ($1, 'replica test', 'OPEN', $2, '9V-SKA', $3, clock_timestamp())
ON CONFLICT (work_order_id) DO UPDATE SET priority = EXCLUDED.priority, technician_id = EXCLUDED.technician_id, updated_at = EXCLUDED.updated_at`,
				fmt.Sprintf("%s%02d", prefix, i), n, fmt.Sprintf("tech-%d", n)); err != nil {
				t.Errorf("change the source: %v", err)
				return
			}
			last[i] = n
			changes.Store(int64(n))
		}
	})
	// progress waits until the working replicas have applied what has changed by now.
	progress := func(what string) {
		t.Helper()
		target := changes.Load()
		eventually(t, what, func() bool {
			var indexed, granted int64
			_ = db.QueryRow(t.Context(), `SELECT COALESCE(max(priority), 0) FROM obj.mro__work_order WHERE summary = 'replica test'`).Scan(&indexed)
			_ = db.QueryRow(t.Context(), `SELECT COALESCE(max(substr(fga_user, 11)::bigint), 0) FROM authz.derived_tuple WHERE fga_user LIKE 'user:tech-%'`).Scan(&granted)
			return indexed > target && granted > target
		})
	}
	progress("the first changes")

	// Zero-downtime RollingUpdate (maxSurge: 1, maxUnavailable: 0): start a surge replica first,
	// wait for /healthz readiness, then gracefully SIGTERM the active leader so it finishes its
	// active transaction and releases ops.work_lease immediately without a sync gap or double-write.
	for _, s := range services {
		old := s.worker(t, "")
		surge := s.add(t)
		eventually(t, "rolling surge "+s.service+" ready", func() bool {
			res, err := (&http.Client{Timeout: time.Second}).Get("http://" + surge + "/healthz")
			if err != nil {
				return false
			}
			res.Body.Close()
			return res.StatusCode == http.StatusOK
		})
		s.procs[old].stop(t)
		delete(s.procs, old)
		s.worker(t, old)
	}
	progress("changes after zero-downtime rolling upgrade handoff")

	for _, s := range services {
		killed := s.worker(t, "")
		if err := s.procs[killed].Kill(); err != nil {
			t.Fatal(err)
		}
		delete(s.procs, killed)
		s.add(t)
		s.worker(t, killed)
	}
	progress("changes after the working replicas were killed")

	next := map[*replicaSet]string{}
	for _, s := range services {
		paused := s.worker(t, "")
		s.pause(t, db, paused)
		next[s] = s.worker(t, paused)
		_ = s.procs[paused].Signal(syscall.SIGCONT)
	}
	progress("changes after the working replicas were paused")
	for _, s := range services {
		eventually(t, "the paused "+s.service+" to notice that it has been replaced", func() bool {
			return slices.Equal(s.working(), []string{next[s]})
		})
	}

	begin := time.Now()
	p.run(t, map[string]string{"ONTO_LEASE_TTL": leaseTTL.String()}, "indexer", "--once")
	t.Logf("a single run took %s beside two replicas", time.Since(begin).Round(time.Millisecond))
	close(stop)
	writer.Wait()

	for i, n := range last {
		pk := fmt.Sprintf("%s%02d", prefix, i)
		want := []string{"aircraft:9V-SKA aircraft", fmt.Sprintf("user:tech-%d assignee", n)}
		var got []string
		eventually(t, "the last change of "+pk, func() bool {
			got = p.tuples(t, "work_order:"+pk)
			return slices.Equal(got, want)
		})
		p.changedInOrder(t, db, pk, n)
	}
	var doubtful int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM authz.derived_tuple WHERE NOT confirmed`).Scan(&doubtful); err != nil || doubtful != 0 {
		t.Errorf("%d tuples in doubt, %v", doubtful, err)
	}
	t.Logf("%d changes of %d work orders", changes.Load(), orders)
}

// changedInOrder checks the changes of a work order that other services were told about: one creation, then every
// value later than the one before it, up to last.
func (p *platform) changedInOrder(t *testing.T, db *pgxpool.Pool, pk string, last int) {
	t.Helper()
	rows, err := db.Query(t.Context(), `SELECT payload->>'op', COALESCE((payload->'before'->>'priority')::int, 0) FROM edits.outbox
WHERE ontology = 'mro' AND aggregate = 'WorkOrder' AND aggregate_id = $1 ORDER BY id`, pk)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	var values []int // the value that each change but the first replaced
	var op string
	var before int
	if _, err := pgx.ForEachRow(rows, []any{&op, &before}, func() error {
		ops, values = append(ops, op), append(values, before)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var value, version int
	if err := db.QueryRow(t.Context(), `SELECT priority, _version FROM obj.mro__work_order WHERE "_pk" = $1`, pk).Scan(&value, &version); err != nil {
		t.Fatal(err)
	}
	values = append(values, value)
	ascending := true
	for i := 1; i < len(values); i++ {
		ascending = ascending && values[i] > values[i-1]
	}
	if len(ops) < 2 || ops[0] != "CREATE" || slices.ContainsFunc(ops[1:], func(op string) bool { return op != "MODIFY" }) ||
		!ascending || value != last || version != len(ops) {
		t.Errorf("%s: changes %v with the values %v in version %d, want the last value %d", pk, ops, values, version, last)
	}
}

// tuples returns the relationships of an object in OpenFGA.
func (p *platform) tuples(t *testing.T, object string) []string {
	t.Helper()
	body := must(json.Marshal(map[string]any{"tuple_key": map[string]any{"object": object}}))
	res, err := http.Post(p.env["ONTO_FGA_URL"]+"/stores/"+p.env["ONTO_FGA_STORE_ID"]+"/read", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Tuples []struct {
			Key struct{ User, Relation string } `json:"key"`
		} `json:"tuples"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, tu := range out.Tuples {
		got = append(got, tu.Key.User+" "+tu.Key.Relation)
	}
	slices.Sort(got)
	return got
}
