package omsclient

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/acme/ontology/internal/spec"
)

type ontologyCtxKey struct{}

// WithOntology returns a context targeting apiName for multi-ontology Registry lookups.
func WithOntology(ctx context.Context, apiName string) context.Context {
	if apiName == "" {
		return ctx
	}
	return context.WithValue(ctx, ontologyCtxKey{}, apiName)
}

// OntologyFromContext returns the ontology apiName attached by WithOntology, or "".
func OntologyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ontologyCtxKey{}).(string)
	return v
}

// ParseOntologyList parses ONTO_ONTOLOGIES (comma-separated apiNames, or "*" for any ontology).
// When raw is empty, it falls back to single singleDefault.
func ParseOntologyList(raw, singleDefault string) (allowed []string, allowAny bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if singleDefault != "" {
			return []string{singleDefault}, false
		}
		return nil, false
	}
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if name == "*" {
			return nil, true
		}
		if !seen[name] {
			seen[name] = true
			allowed = append(allowed, name)
		}
	}
	return allowed, false
}

// Registry manages one *Cache per ontology apiName so a single query-service, action-service,
// or graphql-gateway process can serve multiple published ontologies concurrently.
type Registry struct {
	defaultOntology string
	allowAny        bool
	allowed         map[string]bool
	maxItems        int
	newLoader       func(ontology string) Loader
	onNewCache      func(ontology string, c *Cache)

	mu     sync.RWMutex
	caches map[string]*Cache
}

// NewRegistry creates a multi-ontology cache registry. When allowAny is true, any non-empty
// ontology name requested in context is loaded lazily from newLoader; otherwise only names in
// allowed (plus defaultOntology when non-empty) are accepted.
func NewRegistry(defaultOntology string, allowed []string, allowAny bool, maxItems int,
	newLoader func(ontology string) Loader, onNewCache func(ontology string, c *Cache)) *Registry {
	allowMap := map[string]bool{}
	for _, a := range allowed {
		if a = strings.TrimSpace(a); a != "" {
			allowMap[a] = true
			if defaultOntology == "" {
				defaultOntology = a
			}
		}
	}
	if defaultOntology != "" && !allowAny && len(allowMap) == 0 {
		allowMap[defaultOntology] = true
	}
	return &Registry{
		defaultOntology: defaultOntology,
		allowAny:        allowAny,
		allowed:         allowMap,
		maxItems:        maxItems,
		newLoader:       newLoader,
		onNewCache:      onNewCache,
		caches:          map[string]*Cache{},
	}
}

// Serves reports whether the registry serves the named ontology.
func (r *Registry) Serves(ontology string) bool {
	if ontology == "" {
		return false
	}
	if r.allowAny {
		return true
	}
	r.mu.RLock()
	ok := r.allowed[ontology]
	r.mu.RUnlock()
	return ok
}

// Allow dynamically permits an additional compiler-validated upstream ontology (e.g. a
// cross-ontology import target declared by an already-served ontology) to be loaded lazily.
func (r *Registry) Allow(ontology string) {
	ontology = strings.TrimSpace(ontology)
	if ontology == "" || r.allowAny {
		return
	}
	r.mu.Lock()
	if r.allowed == nil {
		r.allowed = map[string]bool{}
	}
	r.allowed[ontology] = true
	r.mu.Unlock()
}

// DefaultOntology returns the fallback ontology name when none is attached to context.
func (r *Registry) DefaultOntology() string { return r.defaultOntology }

// AllowedMap returns a shallow copy of the explicit allowlist (nil when allowAny is true).
func (r *Registry) AllowedMap() map[string]bool {
	if r.allowAny {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]bool, len(r.allowed))
	for k, v := range r.allowed {
		out[k] = v
	}
	return out
}

// AllowAny reports whether the registry accepts any published ontology dynamically.
func (r *Registry) AllowAny() bool { return r.allowAny }

// OnVersionChange forwards a multiplexed oms_version notification to the ontology's cache if loaded.
func (r *Registry) OnVersionChange(ontology string, version int64) {
	r.mu.RLock()
	c := r.caches[ontology]
	r.mu.RUnlock()
	if c != nil {
		c.OnVersionChange(version)
	}
}

// CacheFor returns (creating if needed) the *Cache for ontology.
func (r *Registry) CacheFor(ontology string) (*Cache, error) {
	if ontology == "" {
		ontology = r.defaultOntology
	}
	if !r.Serves(ontology) {
		return nil, fmt.Errorf("ontology %q is not served by this registry", ontology)
	}
	r.mu.RLock()
	c, ok := r.caches[ontology]
	r.mu.RUnlock()
	if ok {
		return c, nil
	}

	r.mu.Lock()
	if c, ok = r.caches[ontology]; ok {
		r.mu.Unlock()
		return c, nil
	}
	if r.allowAny && len(r.caches) >= 256 {
		r.mu.Unlock()
		return nil, fmt.Errorf("ontology registry cache limit reached")
	}
	c = New(r.newLoader(ontology), r.maxItems)
	r.caches[ontology] = c
	r.mu.Unlock()

	if r.onNewCache != nil {
		r.onNewCache(ontology, c)
	}
	return c, nil
}

// Active resolves the active compiled ontology for the ontology in ctx (or DefaultOntology).
func (r *Registry) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	c, err := r.CacheFor(OntologyFromContext(ctx))
	if err != nil {
		return nil, err
	}
	return c.Active(ctx)
}

// Get resolves a specific version of the ontology in ctx (or DefaultOntology).
func (r *Registry) Get(ctx context.Context, version int64) (*spec.CompiledOntology, error) {
	c, err := r.CacheFor(OntologyFromContext(ctx))
	if err != nil {
		return nil, err
	}
	return c.Get(ctx, version)
}
