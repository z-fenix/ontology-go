// Package runtimeclient manages dynamic, ontology-scoped remote function runtimes shared across
// action-service, query-service, and automate-service. It hot-reloads multi-version routing tables
// from OMS (triggered by PostgreSQL NOTIFY oms_runtime plus a periodic fallback sync), enforces
// weighted canary splits, header/group/branch targeted rules, per-version independent circuit
// breakers, and automatic canary rollback notifications back to OMS.
package runtimeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/tenant"
)

// Options configures a dynamic multi-version remote function runtime registry.
type Options struct {
	OMSURL             string
	OMSToken           string
	ServiceToken       string // X-Service-Token for /api/v1/internal/runtimes/*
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

// CallbackURL is the base URL that the runtimes get for a configured one. Kubernetes gives a pod its IPv6 address without
// the brackets that a URL needs: http://$(POD_IP):8091 arrives as http://fd00::1:8091, where the last colon starts the port.
func CallbackURL(configured string) string {
	configured = strings.TrimRight(strings.TrimSpace(configured), "/")
	scheme, rest, _ := strings.Cut(configured, "://")
	authority, path, hasPath := strings.Cut(rest, "/")
	i := strings.LastIndex(authority, ":")
	if i < 0 {
		return configured
	}
	if ip, err := netip.ParseAddr(authority[:i]); err != nil || !ip.Is6() {
		return configured
	}
	url := scheme + "://" + net.JoinHostPort(authority[:i], authority[i+1:])
	if hasPath {
		url += "/" + path
	}
	return url
}

// OptionsFromEnv builds Options from standard ONTO_FUNCTION_* environment variables.
func OptionsFromEnv(omsURL, omsToken, omsActor, defaultCallbackURL string, callbacks *action.FunctionCallbacks) Options {
	cbURL := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_CALLBACK_URL"))
	if cbURL == "" {
		cbURL = defaultCallbackURL
	}
	svcTok := strings.TrimSpace(os.Getenv("ONTO_FUNCTION_ROUTING_TOKEN"))
	if svcTok == "" {
		svcTok = strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN"))
	}
	return Options{
		OMSURL:             strings.TrimRight(strings.TrimSpace(omsURL), "/"),
		OMSToken:           strings.TrimSpace(omsToken),
		ServiceToken:       svcTok,
		OMSActor:           omsActor,
		CallbackURL:        CallbackURL(cbURL),
		DefaultToken:       strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")),
		DefaultTimeout:     envDuration("ONTO_FUNCTION_TIMEOUT", 10*time.Second),
		DefaultConcurrency: envInt("ONTO_FUNCTION_MAX_CONCURRENCY", 0),
		CircuitThreshold:   envInt("ONTO_FUNCTION_CIRCUIT_FAIL_THRESHOLD", 5),
		CircuitOpenFor:     envDuration("ONTO_FUNCTION_CIRCUIT_OPEN_FOR", 30*time.Second),
		StaticRuntimesRaw:  strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIMES")),
		Callbacks:          callbacks,
	}
}

type canaryGuard struct {
	mu           sync.Mutex
	samples      int
	infraErrors  int
	aborted      bool
	rollbackSent bool
}

type versionedPool struct {
	entry     fnhost.RoutingEntry
	targets   map[string][]*action.RemoteRuntime // version -> replica runtimes
	weightSeq atomic.Uint64
	replicaRR atomic.Uint64
	guard     *canaryGuard
}

// Registry resolves (ontology, runtimeName, routeContext) -> *action.RemoteRuntime.
type Registry struct {
	opts Options
	http *http.Client

	mu       sync.RWMutex
	static   map[string]*action.RemoteRuntime // key: "ont\x00name" or "\x00name"
	pools    map[string]*versionedPool        // key: "ont\x00name"
	breakers map[string]*action.CircuitBreaker
}

// New creates a Registry populated with any static ONTO_FUNCTION_RUNTIMES entries.
func New(opts Options) *Registry {
	r := &Registry{
		opts:     opts,
		http:     obs.Client(5 * time.Second),
		static:   map[string]*action.RemoteRuntime{},
		pools:    map[string]*versionedPool{},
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
		r.static[key] = r.buildRuntime(key, name, "static", baseURL, r.opts.DefaultToken, r.opts.DefaultTimeout, r.opts.DefaultConcurrency, nil)
	}
}

func (r *Registry) buildRuntime(
	breakerKey, name, version, baseURL, token string,
	timeout time.Duration, maxConc int,
	onOutcome func(infraErr, breakerOpen bool, dur time.Duration),
) *action.RemoteRuntime {
	if timeout <= 0 {
		timeout = r.opts.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if maxConc <= 0 {
		maxConc = r.opts.DefaultConcurrency
	}
	if token == "" {
		token = r.opts.DefaultToken
	}
	br := r.breakers[breakerKey]
	if br == nil {
		br = &action.CircuitBreaker{
			Name:          breakerKey,
			FailThreshold: r.opts.CircuitThreshold,
			OpenFor:       r.opts.CircuitOpenFor,
		}
		r.breakers[breakerKey] = br
	}
	return &action.RemoteRuntime{
		Name:           name,
		Version:        version,
		URL:            strings.TrimRight(baseURL, "/"),
		CallbackURL:    r.opts.CallbackURL,
		Token:          token,
		Timeout:        timeout,
		MaxConcurrency: maxConc,
		Breaker:        br,
		Callbacks:      r.opts.Callbacks,
		OnOutcome:      onOutcome,
	}
}

// Resolve returns the *action.RemoteRuntime for (ontology, runtimeName) without request context.
func (r *Registry) Resolve(ontology, runtimeName string) *action.RemoteRuntime {
	return r.Select(context.Background(), action.RuntimeRouteContext{
		Ontology:    ontology,
		RuntimeName: runtimeName,
	})
}

// Select resolves the versioned *action.RemoteRuntime applying routing precedence:
//  1. Explicit X-Onto-Function-Version header (direct version match or HEADER rollout rule)
//  2. Non-main draft branch pin (BranchPins[branch] or BRANCH rollout rule)
//  3. Caller group targeted rule (GROUP rollout rule)
//  4. Deterministic 1%-precision weighted Canary split (when canary is healthy & not auto-aborted)
//  5. Active stable release -> static ONTO_FUNCTION_RUNTIMES fallback.
func (r *Registry) Select(ctx context.Context, rc action.RuntimeRouteContext) *action.RemoteRuntime {
	if r == nil || rc.RuntimeName == "" {
		return nil
	}
	reqVer := strings.TrimSpace(rc.RequestedVersion)
	if reqVer == "" {
		reqVer = tenant.FunctionVersionFrom(ctx)
	}
	branch := strings.TrimSpace(rc.Branch)
	if branch == "" {
		branch = tenant.BranchFrom(ctx)
	}
	key := rc.Ontology + "\x00" + rc.RuntimeName

	r.mu.RLock()
	pool := r.pools[key]
	staticOnt := r.static[key]
	staticGlobal := r.static["\x00"+rc.RuntimeName]
	r.mu.RUnlock()

	if pool != nil {
		if rt := pool.pick(reqVer, branch, rc.Groups); rt != nil {
			return rt
		}
	}
	if staticOnt != nil {
		return staticOnt
	}
	return staticGlobal
}

func (p *versionedPool) pick(reqVer, branch string, groups []string) *action.RemoteRuntime {
	pickReplica := func(ver string) *action.RemoteRuntime {
		replicas := p.targets[ver]
		if len(replicas) == 0 {
			return nil
		}
		if len(replicas) == 1 {
			return replicas[0]
		}
		idx := int(p.replicaRR.Add(1)-1) % len(replicas)
		return replicas[idx]
	}

	// 1. Explicit X-Onto-Function-Version header match or HEADER rollout rule.
	if reqVer != "" {
		if rt := pickReplica(reqVer); rt != nil {
			return rt
		}
		for _, rule := range p.entry.RolloutRules {
			if rule.Kind == fnhost.RuleKindHeader && strings.EqualFold(rule.MatchValue, reqVer) {
				if rt := pickReplica(rule.TargetVersion); rt != nil {
					return rt
				}
			}
		}
	}

	// 2. Draft branch pin or BRANCH rollout rule.
	if branch != "" && branch != tenant.DefaultBranch {
		if pinned, ok := p.entry.BranchPins[branch]; ok && pinned != "" {
			if rt := pickReplica(pinned); rt != nil {
				return rt
			}
		}
		for _, rule := range p.entry.RolloutRules {
			if rule.Kind == fnhost.RuleKindBranch && rule.MatchValue == branch {
				if rt := pickReplica(rule.TargetVersion); rt != nil {
					return rt
				}
			}
		}
	}

	// 3. Caller group targeted rollout rule.
	if len(groups) > 0 {
		groupSet := make(map[string]bool, len(groups))
		for _, g := range groups {
			groupSet[strings.TrimSpace(g)] = true
		}
		for _, rule := range p.entry.RolloutRules {
			if rule.Kind == fnhost.RuleKindGroup && groupSet[rule.MatchValue] {
				if rt := pickReplica(rule.TargetVersion); rt != nil {
					return rt
				}
			}
		}
	}

	// 4. Weighted Canary split (smooth 1%-precision Bresenham pacing across every 100-call cycle).
	if p.entry.CanaryVersion != "" && p.entry.CanaryWeight > 0 {
		aborted := false
		if p.guard != nil {
			p.guard.mu.Lock()
			aborted = p.guard.aborted
			p.guard.mu.Unlock()
		}
		if !aborted {
			w := uint64(p.entry.CanaryWeight)
			if w > 100 {
				w = 100
			}
			prev := (p.weightSeq.Add(1) - 1) % 100
			cur := prev + 1
			if (cur*w)/100 > (prev*w)/100 {
				if rt := pickReplica(p.entry.CanaryVersion); rt != nil {
					return rt
				}
			}
		}
	}

	// 5. Stable active version (or first available target).
	if p.entry.ActiveVersion != "" {
		if rt := pickReplica(p.entry.ActiveVersion); rt != nil {
			return rt
		}
	}
	for ver := range p.targets {
		if rt := pickReplica(ver); rt != nil {
			return rt
		}
	}
	return nil
}

// ApplyRoutingEntries atomically replaces the live dynamic routing table (used by Refresh and tests).
func (r *Registry) ApplyRoutingEntries(entries []fnhost.RoutingEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := make(map[string]*versionedPool, len(entries))
	for _, entry := range entries {
		if !strings.EqualFold(entry.Status, "ACTIVE") || len(entry.Targets) == 0 {
			continue
		}
		key := entry.Ontology + "\x00" + entry.RuntimeName
		guard := &canaryGuard{}
		pool := &versionedPool{
			entry:   entry,
			targets: make(map[string][]*action.RemoteRuntime, len(entry.Targets)),
			guard:   guard,
		}
		timeout := time.Duration(entry.TimeoutMs) * time.Millisecond
		for ver, tgt := range entry.Targets {
			if len(tgt.Endpoints) == 0 {
				continue
			}
			var outcomeFn func(infraErr, breakerOpen bool, dur time.Duration)
			if entry.CanaryVersion != "" && ver == entry.CanaryVersion && entry.AutoRollbackEnabled {
				capturedEntry := entry
				capturedVer := ver
				outcomeFn = func(infraErr, breakerOpen bool, _ time.Duration) {
					r.observeCanaryOutcome(pool, capturedEntry, capturedVer, infraErr, breakerOpen)
				}
			}
			replicas := make([]*action.RemoteRuntime, 0, len(tgt.Endpoints))
			breakerKey := key + "\x00" + ver
			for _, ep := range tgt.Endpoints {
				if strings.TrimSpace(ep) == "" {
					continue
				}
				replicas = append(replicas, r.buildRuntime(
					breakerKey, entry.RuntimeName, ver, ep, entry.BearerToken,
					timeout, entry.MaxConcurrency, outcomeFn,
				))
			}
			if len(replicas) > 0 {
				pool.targets[ver] = replicas
			}
		}
		if len(pool.targets) > 0 {
			next[key] = pool
		}
	}
	r.pools = next
}

func (r *Registry) observeCanaryOutcome(pool *versionedPool, entry fnhost.RoutingEntry, canaryVer string, infraErr, breakerOpen bool) {
	g := pool.guard
	g.mu.Lock()
	g.samples++
	if infraErr {
		g.infraErrors++
	}
	minSamples := entry.AutoRollbackMinSamples
	if minSamples <= 0 {
		minSamples = 10
	}
	threshold := entry.AutoRollbackErrorRate
	if threshold <= 0 {
		threshold = 0.20
	}
	errRate := float64(g.infraErrors) / float64(g.samples)
	shouldRollback := !g.rollbackSent && (breakerOpen || (g.samples >= minSamples && errRate >= threshold))
	samples := g.samples
	if shouldRollback {
		g.aborted = true
		g.rollbackSent = true
	}
	g.mu.Unlock()

	if !shouldRollback {
		return
	}
	metrics.CountFunctionCanaryRollback(entry.Ontology, entry.RuntimeName)
	reason := fmt.Sprintf("canary %s error rate %.1f%% (%d/%d) breakerOpen=%v exceeded threshold %.1f%%",
		canaryVer, errRate*100, int(errRate*float64(samples)), samples, breakerOpen, threshold*100)
	slog.Warn("triggering automatic function canary rollback",
		"ontology", entry.Ontology, "runtime", entry.RuntimeName, "canaryVersion", canaryVer, "reason", reason)
	go r.notifyAutoRollback(fnhost.AutoRollbackInput{
		OrgID:         entry.OrgID,
		Ontology:      entry.Ontology,
		RuntimeName:   entry.RuntimeName,
		CanaryVersion: canaryVer,
		ErrorRate:     errRate,
		SampleCount:   samples,
		Reason:        reason,
	})
}

func (r *Registry) notifyAutoRollback(in fnhost.AutoRollbackInput) {
	if r.opts.OMSURL == "" {
		return
	}
	body, err := json.Marshal(in)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.opts.OMSURL+"/api/v1/internal/runtimes/auto-rollback", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	r.setInternalAuth(req)
	resp, err := r.http.Do(req)
	if err != nil {
		slog.Warn("auto-rollback callback to OMS failed", "err", err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func (r *Registry) setInternalAuth(req *http.Request) {
	if r.opts.ServiceToken != "" {
		req.Header.Set("X-Service-Token", r.opts.ServiceToken)
		return
	}
	if r.opts.OMSToken != "" {
		req.Header.Set("Authorization", "Bearer "+r.opts.OMSToken)
	} else if r.opts.OMSActor != "" {
		req.Header.Set("X-Actor", r.opts.OMSActor)
		req.Header.Set("X-Actor-Kind", "SERVICE")
	}
}

// Refresh fetches the full multi-version routing table from OMS (/api/v1/internal/runtimes/routing),
// falling back cleanly to legacy /api/v1/runtimes when connected to an older OMS instance.
func (r *Registry) Refresh(ctx context.Context) error {
	if r.opts.OMSURL == "" {
		return nil
	}
	entries, ok, err := r.fetchInternalRouting(ctx)
	if err == nil && ok {
		r.ApplyRoutingEntries(entries)
		return nil
	}
	// Fallback to legacy /api/v1/runtimes endpoint.
	legacy, lerr := r.fetchLegacyRuntimes(ctx)
	if lerr != nil {
		if err != nil {
			return fmt.Errorf("internal routing (%v) and legacy runtimes (%w)", err, lerr)
		}
		return lerr
	}
	r.ApplyRoutingEntries(legacy)
	return nil
}

func (r *Registry) fetchInternalRouting(ctx context.Context) ([]fnhost.RoutingEntry, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.opts.OMSURL+"/api/v1/internal/runtimes/routing", nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	r.setInternalAuth(req)
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusServiceUnavailable {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, false, fmt.Errorf("oms internal routing HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Entries []fnhost.RoutingEntry `json:"entries"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, false, err
	}
	return payload.Entries, true, nil
}

func (r *Registry) fetchLegacyRuntimes(ctx context.Context) ([]fnhost.RoutingEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.opts.OMSURL+"/api/v1/runtimes", nil)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("oms list runtimes HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Runtimes []oms.FunctionRuntimeRecord `json:"runtimes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	entries := make([]fnhost.RoutingEntry, 0, len(payload.Runtimes))
	for _, rec := range payload.Runtimes {
		if rec.Status != "ACTIVE" || strings.TrimSpace(rec.BaseURL) == "" {
			continue
		}
		entries = append(entries, fnhost.RoutingEntry{
			Ontology:       rec.Ontology,
			RuntimeName:    rec.RuntimeName,
			Driver:         fnhost.DriverExternal,
			Status:         "ACTIVE",
			TimeoutMs:      rec.TimeoutMs,
			MaxConcurrency: rec.MaxConcurrency,
			ActiveVersion:  "v1",
			Targets: map[string]fnhost.RouteTarget{
				"v1": {Version: "v1", Status: fnhost.StatusActive, Driver: fnhost.DriverExternal, Endpoints: []string{rec.BaseURL}},
			},
		})
	}
	return entries, nil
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

func envDuration(key string, def time.Duration) time.Duration {
	if s := strings.TrimSpace(os.Getenv(key)); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func envInt(key string, def int) int {
	if s := strings.TrimSpace(os.Getenv(key)); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			return n
		}
	}
	return def
}
