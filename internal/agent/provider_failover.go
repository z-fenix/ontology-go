package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
)

const (
	defaultBreakerThreshold = 3
	defaultBreakerCooldown  = 60 * time.Second
)

// CircuitState represents the health state of one (provider, model) endpoint.
type CircuitState string

const (
	CircuitClosed   CircuitState = "CLOSED"
	CircuitOpen     CircuitState = "OPEN"
	CircuitHalfOpen CircuitState = "HALF_OPEN"
)

// ModelEndpointHealth describes one (provider, model) breaker status for observability APIs.
type ModelEndpointHealth struct {
	Provider          string       `json:"provider"`
	Model             string       `json:"model"`
	State             CircuitState `json:"state"`
	ConsecutiveErrors int          `json:"consecutiveErrors"`
	LastError         string       `json:"lastError,omitempty"`
	CooldownRemaining int64        `json:"cooldownRemainingSec,omitempty"`
	LastFailureAt     *time.Time   `json:"lastFailureAt,omitempty"`
}

type breakerEntry struct {
	consecutiveErrors int
	openUntil         time.Time
	halfOpenInFlight  bool
	lastError         string
	lastFailureAt     time.Time
}

// ModelCircuitBreaker tracks per-(provider, model) sliding failure counts and automatic half-open probes.
type ModelCircuitBreaker struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	nowFn     func() time.Time
	entries   map[string]*breakerEntry
}

// NewModelCircuitBreaker creates a breaker with configurable consecutive failure threshold and cooldown.
func NewModelCircuitBreaker(threshold int, cooldown time.Duration) *ModelCircuitBreaker {
	if threshold <= 0 {
		threshold = defaultBreakerThreshold
	}
	if cooldown <= 0 {
		cooldown = defaultBreakerCooldown
	}
	return &ModelCircuitBreaker{
		threshold: threshold,
		cooldown:  cooldown,
		nowFn:     time.Now,
		entries:   map[string]*breakerEntry{},
	}
}

func breakerKey(provider, model string) string {
	return strings.ToLower(strings.TrimSpace(provider)) + ":" + strings.TrimSpace(model)
}

func (b *ModelCircuitBreaker) now() time.Time {
	if b != nil && b.nowFn != nil {
		return b.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Allow reports whether a call to (provider, model) is permitted right now, transitioning expired
// OPEN circuits into HALF_OPEN for a single probe request.
func (b *ModelCircuitBreaker) Allow(provider, model string) (bool, CircuitState) {
	if b == nil {
		return true, CircuitClosed
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := breakerKey(provider, model)
	e := b.entries[k]
	if e == nil {
		return true, CircuitClosed
	}
	now := b.now()
	if !e.openUntil.IsZero() {
		if now.Before(e.openUntil) {
			return false, CircuitOpen
		}
		if e.halfOpenInFlight {
			return false, CircuitHalfOpen
		}
		e.halfOpenInFlight = true
		return true, CircuitHalfOpen
	}
	return true, CircuitClosed
}

// RecordSuccess resets consecutive errors and closes the circuit.
func (b *ModelCircuitBreaker) RecordSuccess(provider, model string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := breakerKey(provider, model)
	delete(b.entries, k)
}

// RecordFailure increments consecutive errors and opens the circuit once threshold is reached
// (or immediately re-opens on a failed half-open probe).
func (b *ModelCircuitBreaker) RecordFailure(provider, model string, err error) {
	if b == nil || err == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := breakerKey(provider, model)
	e := b.entries[k]
	if e == nil {
		e = &breakerEntry{}
		b.entries[k] = e
	}
	now := b.now()
	e.consecutiveErrors++
	e.lastError = err.Error()
	e.lastFailureAt = now
	if e.halfOpenInFlight || e.consecutiveErrors >= b.threshold {
		e.openUntil = now.Add(b.cooldown)
		e.halfOpenInFlight = false
	}
}

// Snapshot returns sorted health entries for all tracked endpoints.
func (b *ModelCircuitBreaker) Snapshot() []ModelEndpointHealth {
	if b == nil {
		return []ModelEndpointHealth{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	out := make([]ModelEndpointHealth, 0, len(b.entries))
	for k, e := range b.entries {
		prov, mod, _ := strings.Cut(k, ":")
		state := CircuitClosed
		var rem int64
		if !e.openUntil.IsZero() {
			if now.Before(e.openUntil) {
				state = CircuitOpen
				rem = int64(e.openUntil.Sub(now).Seconds())
				if rem < 1 {
					rem = 1
				}
			} else {
				state = CircuitHalfOpen
			}
		}
		var ts *time.Time
		if !e.lastFailureAt.IsZero() {
			cp := e.lastFailureAt
			ts = &cp
		}
		out = append(out, ModelEndpointHealth{
			Provider:          prov,
			Model:             mod,
			State:             state,
			ConsecutiveErrors: e.consecutiveErrors,
			LastError:         e.lastError,
			CooldownRemaining: rem,
			LastFailureAt:     ts,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// ParseFallbackChain parses ONTO_LLM_FALLBACK_CHAIN ("openai:gpt-4o-mini,anthropic:claude-sonnet-5-5").
// Explicitly rejects "replay" / "deterministic_planner" so live mode never silently degrades to scripts.
func ParseFallbackChain(raw string) []spec.AgentModelFallback {
	var out []spec.AgentModelFallback
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		prov, model, ok := strings.Cut(entry, ":")
		if !ok {
			prov = entry
			model = ""
		}
		prov = strings.ToLower(strings.TrimSpace(prov))
		model = strings.TrimSpace(model)
		if prov == "" && model == "" {
			continue
		}
		if prov == "replay" || prov == "deterministic_planner" || prov == "planner" {
			continue
		}
		out = append(out, spec.AgentModelFallback{Provider: prov, Name: model})
	}
	return out
}

// classifyFailoverReason categorizes a provider error and reports whether failover should be attempted.
// Transient errors (5xx, 429, timeouts, network errors, circuit open) trigger failover;
// client input errors (400/422) or explicit context cancellations do not.
func classifyFailoverReason(err error) (retryable bool, reason string) {
	if err == nil {
		return false, ""
	}
	if errors.Is(err, context.Canceled) {
		return false, "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true, "timeout"
	}
	var ae *anthropic.Error
	if errors.As(err, &ae) {
		switch {
		case ae.StatusCode == http.StatusTooManyRequests:
			return true, "rate_limited_429"
		case ae.StatusCode >= 500:
			return true, fmt.Sprintf("http_%d", ae.StatusCode)
		case ae.StatusCode == http.StatusUnauthorized || ae.StatusCode == http.StatusForbidden:
			return true, fmt.Sprintf("auth_%d", ae.StatusCode)
		case ae.StatusCode >= 400 && ae.StatusCode < 500:
			return false, fmt.Sprintf("client_%d", ae.StatusCode)
		}
	}
	var oe *openai.Error
	if errors.As(err, &oe) {
		switch {
		case oe.StatusCode == http.StatusTooManyRequests:
			return true, "rate_limited_429"
		case oe.StatusCode >= 500:
			return true, fmt.Sprintf("http_%d", oe.StatusCode)
		case oe.StatusCode == http.StatusUnauthorized || oe.StatusCode == http.StatusForbidden:
			return true, fmt.Sprintf("auth_%d", oe.StatusCode)
		case oe.StatusCode >= 400 && oe.StatusCode < 500:
			return false, fmt.Sprintf("client_%d", oe.StatusCode)
		}
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "429") || strings.Contains(msg, "rate limit"):
		return true, "rate_limited_429"
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return true, "timeout"
	case strings.Contains(msg, "500") || strings.Contains(msg, "502") || strings.Contains(msg, "503") || strings.Contains(msg, "504"):
		return true, "http_5xx"
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "eof") || strings.Contains(msg, "reset by peer"):
		return true, "network_error"
	case strings.Contains(msg, "egress denied"):
		return false, "egress_denied"
	}
	return true, "provider_error"
}

type modelCandidate struct {
	provider Provider
	model    string
}

func (r *ProviderRouter) resolveNamedProvider(providerName, modelName string) (Provider, string, bool) {
	pName := strings.ToLower(strings.TrimSpace(providerName))
	mName := strings.TrimSpace(modelName)
	if r.ExtraProviders != nil {
		if extra, ok := r.ExtraProviders[pName]; ok && extra != nil {
			if mName == "" {
				mName = extra.DefaultModel()
			}
			return extra, mName, true
		}
	}
	switch pName {
	case "anthropic":
		if r.Anthropic == nil {
			return nil, "", false
		}
		if mName == "" {
			mName = r.Anthropic.DefaultModel()
		}
		return r.Anthropic, mName, true
	case "openai", "intranet", "vllm", "deepseek", "qwen", "gemini":
		if r.OpenAI == nil {
			return nil, "", false
		}
		if mName == "" {
			mName = r.OpenAI.DefaultModel()
		}
		return r.OpenAI, mName, true
	case "":
		if strings.HasPrefix(strings.ToLower(mName), "claude") && r.Anthropic != nil {
			return r.Anthropic, mName, true
		}
		if r.OpenAI != nil && mName != "" {
			return r.OpenAI, mName, true
		}
		if r.Anthropic != nil && mName != "" {
			return r.Anthropic, mName, true
		}
	}
	return nil, "", false
}

// Candidates builds the deduplicated ordered failover chain starting from primary (prov, model),
// followed by AgentType fallbacks and deployment ONTO_LLM_FALLBACK_CHAIN.
// Never appends DeterministicPlannerProvider or replay when primary is a live provider.
func (r *ProviderRouter) Candidates(primary Provider, primaryModel string, agentFallbacks []spec.AgentModelFallback) []modelCandidate {
	if primary == nil {
		return nil
	}
	out := []modelCandidate{{provider: primary, model: primaryModel}}
	if primary.Name() == "deterministic_planner" {
		return out
	}
	seen := map[string]bool{breakerKey(primary.Name(), primaryModel): true}
	appendFB := func(list []spec.AgentModelFallback) {
		for _, fb := range list {
			p, m, ok := r.resolveNamedProvider(fb.Provider, fb.Name)
			if !ok || p == nil || p.Name() == "deterministic_planner" {
				continue
			}
			k := breakerKey(p.Name(), m)
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, modelCandidate{provider: p, model: m})
		}
	}
	appendFB(agentFallbacks)
	appendFB(r.FallbackChain)
	if envChain := ParseFallbackChain(os.Getenv("ONTO_LLM_FALLBACK_CHAIN")); len(envChain) > 0 {
		appendFB(envChain)
	}
	return out
}

// StreamWithFailover invokes the primary provider/model and automatically fails over across
// configured backup providers/models using per-(provider, model) circuit breakers.
func (r *ProviderRouter) StreamWithFailover(
	ctx context.Context,
	primary Provider,
	primaryModel string,
	agentFallbacks []spec.AgentModelFallback,
	req ProviderRequest,
	onDelta func(ProviderDelta),
	onFailover func(fromProvider, fromModel, toProvider, toModel, reason string),
) (*ProviderResponse, error) {
	candidates := r.Candidates(primary, primaryModel, agentFallbacks)
	if len(candidates) == 0 {
		return nil, errors.New("no LLM provider available")
	}
	breaker := r.Breaker
	if breaker == nil {
		breaker = NewModelCircuitBreaker(defaultBreakerThreshold, defaultBreakerCooldown)
		r.Breaker = breaker
	}

	var lastErr error
	var primaryLabel string
	var failoverReason string
	attempts := 0

	for idx, cand := range candidates {
		allowed, state := breaker.Allow(cand.provider.Name(), cand.model)
		if !allowed {
			// If this is the last candidate and every earlier candidate was skipped or failed,
			// surface a clear circuit-open error rather than silently returning nil.
			lastErr = fmt.Errorf("circuit breaker %s for %s:%s", state, cand.provider.Name(), cand.model)
			if primaryLabel == "" {
				primaryLabel = cand.provider.Name() + ":" + cand.model
				failoverReason = "circuit_open"
			}
			if idx+1 < len(candidates) {
				next := candidates[idx+1]
				metrics.CountAgentModelFailover(cand.provider.Name(), cand.model, next.provider.Name(), next.model, "circuit_open")
				if onFailover != nil {
					onFailover(cand.provider.Name(), cand.model, next.provider.Name(), next.model, "circuit_open")
				}
			}
			continue
		}

		attempts++
		callReq := req
		callReq.Model = cand.model
		callReq.Thinking = cand.provider.Name() == "anthropic"

		resp, err := cand.provider.Stream(ctx, callReq, onDelta)
		if err == nil {
			breaker.RecordSuccess(cand.provider.Name(), cand.model)
			if resp.Provider == "" {
				resp.Provider = cand.provider.Name()
			}
			if resp.Model == "" {
				resp.Model = cand.model
			}
			if primaryLabel != "" && primaryLabel != resp.Provider+":"+resp.Model {
				resp.FailoverFrom = primaryLabel
				resp.FailoverReason = failoverReason
				resp.FailoverAttempts = attempts
			}
			return resp, nil
		}

		lastErr = err
		retryable, reason := classifyFailoverReason(err)
		if retryable {
			breaker.RecordFailure(cand.provider.Name(), cand.model, err)
		}
		if !retryable || idx+1 >= len(candidates) {
			return nil, err
		}
		if primaryLabel == "" {
			primaryLabel = cand.provider.Name() + ":" + cand.model
			failoverReason = reason
		}
		next := candidates[idx+1]
		metrics.CountAgentModelFailover(cand.provider.Name(), cand.model, next.provider.Name(), next.model, reason)
		if onFailover != nil {
			onFailover(cand.provider.Name(), cand.model, next.provider.Name(), next.model, reason)
		}
	}

	if lastErr == nil {
		lastErr = errors.New("all candidate models exhausted")
	}
	return nil, lastErr
}

// HealthSnapshot returns current breaker state and configured fallback chain for observability.
func (r *ProviderRouter) HealthSnapshot() map[string]any {
	var chain []spec.AgentModelFallback
	chain = append(chain, r.FallbackChain...)
	if envChain := ParseFallbackChain(os.Getenv("ONTO_LLM_FALLBACK_CHAIN")); len(envChain) > 0 {
		chain = append(chain, envChain...)
	}
	if chain == nil {
		chain = []spec.AgentModelFallback{}
	}
	endpoints := []ModelEndpointHealth{}
	if r.Breaker != nil {
		endpoints = r.Breaker.Snapshot()
	}
	return map[string]any{
		"fallbackChain": chain,
		"endpoints":     endpoints,
	}
}
