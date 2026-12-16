// Package runtimeclient manages dynamic, ontology-scoped remote function runtimes shared across
// action-service, query-service, and automate-service. It hot-reloads registrations from OMS
// (triggered by PostgreSQL NOTIFY oms_runtime plus a periodic fallback sync) and supports static
// ONTO_FUNCTION_RUNTIMES overrides (both "ontology:name=url" and global "name=url").
package runtimeclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/platform/obs"
)

// Options configures a dynamic remote function runtime registry.
type Options struct {
	OMSURL             string
	OMSToken           string
	OMSActor           string
	CallbackURL        string
	DefaultToken       string
	DefaultTimeout     time.Duration
	DefaultConcurrency int
	CircuitThreshold   int
	CircuitOpenFor     time.Duration
	StaticRuntimesRaw  string // ONTO_FUNCTION_RUNTIMES ("ont:name=url,name=url")
	Callbacks          *action.FunctionCallbacks
}

// OptionsFromEnv builds Options from standard ONTO_FUNCTION_* environment variables.
func OptionsFromEnv(omsURL, omsToken, omsActor, defaultCallbackURL string, callbacks *action.FunctionCallbacks) Options {
	cbURL := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_CALLBACK_URL"))
	if cbURL == "" {
		cbURL = defaultCallbackURL
	}
	return Options{
		OMSURL:             strings.TrimRight(strings.TrimSpace(omsURL), "/"),
		OMSToken:           strings.TrimSpace(omsToken),
		OMSActor:           omsActor,
		CallbackURL:        strings.TrimRight(cbURL, "/"),
		DefaultToken:       strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")),
		DefaultTimeout:     envDuration("ONTO_FUNCTION_TIMEOUT", 10*time.Second),
		DefaultConcurrency: envInt("ONTO_FUNCTION_MAX_CONCURRENCY", 0),
		CircuitThreshold:   envInt("ONTO_FUNCTION_CIRCUIT_FAIL_THRESHOLD", 5),
		CircuitOpenFor:     envDuration("ONTO_FUNCTION_CIRCUIT_OPEN_FOR", 30*time.Second),
		StaticRuntimesRaw:  strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIMES")),
		Callbacks:          callbacks,
	}
}

// Registry resolves (ontology, runtimeName) -> *action.RemoteRuntime.
type Registry struct {
	opts Options
	http *http.Client

	mu       sync.RWMutex
	static   map[string]*action.RemoteRuntime // key: "ont\x00name" or "\x00name"
	dynamic  map[string]*action.RemoteRuntime // key: "ont\x00name"
	breakers map[string]*action.CircuitBreaker
}

// New creates a Registry populated with any static ONTO_FUNCTION_RUNTIMES entries.
func New(opts Options) *Registry {
	r := &Registry{
		opts:     opts,
		http:     obs.Client(5 * time.Second),
		static:   map[string]*action.RemoteRuntime{},
		dynamic:  map[string]*action.RemoteRuntime{},
		breakers: map[string]*action.CircuitBreaker{},
	}
	r.parseStatic(opts.StaticRuntimesRaw)
	return r
}

func (r *Registry) parseStatic(raw string) {
	if raw == "" {
		return
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		lhs, baseURL, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		lhs, baseURL = strings.TrimSpace(lhs), strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if lhs == "" || baseURL == "" {
			continue
		}
		ont, name := "", lhs
		if o, n, scoped := strings.Cut(lhs, ":"); scoped {
			ont, name = strings.TrimSpace(o), strings.TrimSpace(n)
		}
		key := ont + "\x00" + name
		r.static[key] = r.buildRuntime(key, name, baseURL, r.opts.DefaultTimeout, r.opts.DefaultConcurrency)
	}
}

func (r *Registry) buildRuntime(key, name, baseURL string, timeout time.Duration, maxConc int) *action.RemoteRuntime {
	if timeout <= 0 {
		timeout = r.opts.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if maxConc <= 0 {
		maxConc = r.opts.DefaultConcurrency
	}
	br := r.breakers[key]
	if br == nil {
		br = &action.CircuitBreaker{
			Name:          key,
			FailThreshold: r.opts.CircuitThreshold,
			OpenFor:       r.opts.CircuitOpenFor,
		}
		r.breakers[key] = br
	}
	return &action.RemoteRuntime{
		Name:           name,
		URL:            strings.TrimRight(baseURL, "/"),
		CallbackURL:    r.opts.CallbackURL,
		Token:          r.opts.DefaultToken,
		Timeout:        timeout,
		MaxConcurrency: maxConc,
		Breaker:        br,
		Callbacks:      r.opts.Callbacks,
	}
}

// Resolve returns the *action.RemoteRuntime for (ontology, runtimeName), checking live OMS dynamic
// registrations first, then ontology-scoped static entries, then global static entries.
func (r *Registry) Resolve(ontology, runtimeName string) *action.RemoteRuntime {
	if r == nil || runtimeName == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if rt := r.dynamic[ontology+"\x00"+runtimeName]; rt != nil {
		return rt
	}
	if rt := r.static[ontology+"\x00"+runtimeName]; rt != nil {
		return rt
	}
	return r.static["\x00"+runtimeName]
}

// Refresh fetches all active dynamic runtimes from OMS and atomically swaps the routing table.
func (r *Registry) Refresh(ctx context.Context) error {
	if r.opts.OMSURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.opts.OMSURL+"/api/v1/runtimes", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if r.opts.OMSToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.opts.OMSToken)
	} else if r.opts.OMSActor != "" {
		req.Header.Set("X-Actor", r.opts.OMSActor)
		req.Header.Set("X-Actor-Kind", "SERVICE")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("oms list runtimes HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Runtimes []oms.FunctionRuntimeRecord `json:"runtimes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return err
	}
	r.mu.Lock()
	next := make(map[string]*action.RemoteRuntime, len(payload.Runtimes))
	for _, rec := range payload.Runtimes {
		if rec.Status != "ACTIVE" {
			continue
		}
		key := rec.Ontology + "\x00" + rec.RuntimeName
		next[key] = r.buildRuntime(key, rec.RuntimeName, rec.BaseURL, time.Duration(rec.TimeoutMs)*time.Millisecond, rec.MaxConcurrency)
	}
	r.dynamic = next
	r.mu.Unlock()
	return nil
}

// Watch keeps the runtime registry synchronized with OMS via PostgreSQL LISTEN oms_runtime plus a
// 30s periodic reconciliation fallback.
func (r *Registry) Watch(ctx context.Context, connect func(context.Context) (*pgx.Conn, error)) {
	if err := r.Refresh(ctx); err != nil {
		slog.WarnContext(ctx, "initial runtime registry refresh failed", "err", err)
	}
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := r.Refresh(ctx); err != nil && ctx.Err() == nil {
					slog.WarnContext(ctx, "periodic runtime registry refresh failed", "err", err)
				}
			}
		}
	}()
	if connect == nil {
		return
	}
	for ctx.Err() == nil {
		if err := r.listenOnce(ctx, connect); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "oms_runtime listener error, reconnecting", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (r *Registry) listenOnce(ctx context.Context, connect func(context.Context) (*pgx.Conn, error)) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "LISTEN "+oms.RuntimeChannel); err != nil {
		return err
	}
	for ctx.Err() == nil {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		if err := r.Refresh(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "runtime registry refresh after notify failed", "err", err)
		}
	}
	return ctx.Err()
}

func envDuration(k string, d time.Duration) time.Duration {
	if s := strings.TrimSpace(os.Getenv(k)); s != "" {
		if v, err := time.ParseDuration(s); err == nil {
			return v
		}
	}
	return d
}

func envInt(k string, d int) int {
	if s := strings.TrimSpace(os.Getenv(k)); s != "" {
		if v, err := strconv.Atoi(s); err == nil {
			return v
		}
	}
	return d
}
