package query

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxDerivedFunctionBatchSize caps rows sent per single batch invocation to a hosted runtime (OT044).
	MaxDerivedFunctionBatchSize = 200
	// DerivedFunctionCacheTTL bounds in-process caching of function-derived values for the same caller.
	DerivedFunctionCacheTTL = 15 * time.Second
	// DerivedFunctionCacheMaxEntries bounds memory usage of the in-process derived-value cache.
	DerivedFunctionCacheMaxEntries = 8192

	// ComputeErrorFunctionUnavailable is surfaced in ObjectView.__computeErrors when a derived function fails.
	ComputeErrorFunctionUnavailable = "FUNCTION_UNAVAILABLE"
)

type derivedFnCacheEntry struct {
	value     any
	expiresAt time.Time
}

type derivedFnCache struct {
	mu      sync.Mutex
	entries map[string]derivedFnCacheEntry
}

func (c *derivedFnCache) get(key string, now time.Time) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if now.After(e.expiresAt) {
		delete(c.entries, key)
		return nil, false
	}
	return e.value, true
}

func (c *derivedFnCache) put(key string, val any, now time.Time) {
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]derivedFnCacheEntry, 128)
	}
	if len(c.entries) >= DerivedFunctionCacheMaxEntries {
		for k, e := range c.entries {
			if now.After(e.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= DerivedFunctionCacheMaxEntries {
			c.entries = make(map[string]derivedFnCacheEntry, 128)
		}
	}
	c.entries[key] = derivedFnCacheEntry{value: val, expiresAt: now.Add(DerivedFunctionCacheTTL)}
}

func (s *Service) resolveDerivedRuntime(ctx context.Context, ont *spec.CompiledOntology, runtimeName string, c Caller) *action.RemoteRuntime {
	var rt *action.RemoteRuntime
	if s.RuntimeSelector != nil {
		rt = s.RuntimeSelector(ctx, action.RuntimeRouteContext{
			Ontology:         ont.APIName,
			RuntimeName:      runtimeName,
			Branch:           tenant.BranchFrom(ctx),
			ActorID:          c.ID,
			Groups:           c.Groups,
			RequestedVersion: tenant.FunctionVersionFrom(ctx),
		})
	}
	if rt == nil && s.RuntimeResolver != nil {
		rt = s.RuntimeResolver(ont.APIName, runtimeName)
	}
	if rt == nil && s.Runtimes != nil {
		rt = s.Runtimes[runtimeName]
	}
	return rt
}

// derivedFnCacheKey identifies a value by all that the function computes it from. That includes the caller: the
// function learns who asks and may answer accordingly.
func derivedFnCacheKey(ctx context.Context, ont *spec.CompiledOntology, c action.QueryActor, scenarioID, fnRef, objectType, property string, row map[string]any) string {
	raw, err := json.Marshal([]any{ont.APIName, ont.Version, tenant.OrgFrom(ctx), tenant.BranchFrom(ctx), tenant.FunctionVersionFrom(ctx),
		scenarioID, c, fnRef, objectType, property, row})
	if err != nil {
		return "" // not cached
	}
	sum := sha256.Sum256(raw)
	return string(sum[:])
}

// evaluateFunctionDerivedViews computes all non-redacted derived.function properties across
// the already visibility-filtered, redacted, and Cipher-masked page of ObjectViews.
// Rows are evaluated in batches of <= 200, and a caller gets the same value for 15s while the row stays the same. On timeout or
// runtime failure, the main object row stays intact with prop=nil and __computeErrors[prop]=FUNCTION_UNAVAILABLE.
func (s *Service) evaluateFunctionDerivedViews(ctx context.Context, c Caller, ont *spec.CompiledOntology, views []ObjectView) {
	if len(views) == 0 || ont == nil {
		return
	}

	type propTaskKey struct {
		objectType string
		propName   string
	}
	type rowTarget struct {
		viewIdx  int
		row      map[string]any // as the function gets it
		cacheKey string
	}

	actor := action.QueryActor{
		ID:         c.ID,
		OrgID:      c.OrgID,
		Kind:       c.Kind,
		OnBehalfOf: c.OnBehalfOf,
		Groups:     c.Groups,
		Roles:      c.Roles,
		Clearance:  c.Clearance,
		Markings:   c.Markings,
	}
	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}
	now := time.Now()

	grouped := map[propTaskKey][]rowTarget{}
	var orderedKeys []propTaskKey

	for idx := range views {
		v := &views[idx]
		ot := ont.ObjectTypes[v.Type]
		if ot == nil {
			continue
		}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if !p.IsFunctionDerived() {
				continue
			}
			// Security-trimmed: if this property itself was redacted by clearance or CBAC markings, skip compute.
			if slices.Contains(v.Redacted, pn) {
				continue
			}
			inputs := make(map[string]any, len(p.Derived.Function.InputProperties))
			inputRedacted := false
			for _, inp := range p.Derived.Function.InputProperties {
				if slices.Contains(v.Redacted, inp) {
					inputRedacted = true
					break
				}
				if val, ok := v.Properties[inp]; ok {
					inputs[inp] = val
				}
			}
			if inputRedacted {
				if v.Properties == nil {
					v.Properties = map[string]any{}
				}
				v.Properties[pn] = nil
				v.Redacted = append(v.Redacted, pn)
				slices.Sort(v.Redacted)
				continue
			}
			row := map[string]any{"pk": v.PK, "version": v.Version, "properties": inputs}
			ck := derivedFnCacheKey(ctx, ont, actor, scenarioID, p.Derived.Function.Ref, ot.APIName, pn, row)
			if cached, hit := s.derivedFnCache.get(ck, now); hit {
				if v.Properties == nil {
					v.Properties = map[string]any{}
				}
				v.Properties[pn] = cached
				continue
			}
			tk := propTaskKey{objectType: ot.APIName, propName: pn}
			if _, exists := grouped[tk]; !exists {
				orderedKeys = append(orderedKeys, tk)
			}
			grouped[tk] = append(grouped[tk], rowTarget{viewIdx: idx, row: row, cacheKey: ck})
		}
	}

	if len(orderedKeys) == 0 {
		return
	}

	markUnavailable := func(targets []rowTarget, propName string) {
		for _, tgt := range targets {
			v := &views[tgt.viewIdx]
			if v.Properties == nil {
				v.Properties = map[string]any{}
			}
			v.Properties[propName] = nil
			if v.ComputeErrors == nil {
				v.ComputeErrors = map[string]string{}
			}
			v.ComputeErrors[propName] = ComputeErrorFunctionUnavailable
		}
	}

	for _, tk := range orderedKeys {
		targets := grouped[tk]
		ot := ont.ObjectTypes[tk.objectType]
		prop := ot.Properties[tk.propName]
		df := prop.Derived.Function
		ft := ont.FunctionTypes[df.Ref]
		if ft == nil || ft.IsLLM() || ft.Function.Runtime == "" || ft.Function.Ref == "" {
			markUnavailable(targets, tk.propName)
			continue
		}
		rt := s.resolveDerivedRuntime(ctx, ont, ft.Function.Runtime, c)
		if rt == nil {
			markUnavailable(targets, tk.propName)
			continue
		}

		for start := 0; start < len(targets); start += MaxDerivedFunctionBatchSize {
			end := min(start+MaxDerivedFunctionBatchSize, len(targets))
			chunk := targets[start:end]

			batchRows := make([]map[string]any, 0, len(chunk))
			for _, tgt := range chunk {
				batchRows = append(batchRows, tgt.row)
			}

			fnCtx, cancel := context.WithTimeout(ctx, time.Duration(df.EffectiveTimeoutMs())*time.Millisecond)
			rawOut, err := rt.CallQuery(fnCtx, ont, ft.Function.Ref, action.QueryInvokeInput{
				Ontology:   ont.APIName,
				ScenarioID: scenarioID,
				Actor:      actor,
				Params: map[string]any{
					"objectType": tk.objectType,
					"property":   tk.propName,
					"rows":       batchRows,
				},
				AllowedWebhooks: ft.AllowedWebhooks(),
			})
			cancel()
			if err != nil {
				markUnavailable(chunk, tk.propName)
				continue
			}

			valuesByPK, errorsByPK, ok := parseDerivedFunctionBatchOutput(rawOut)
			if !ok {
				markUnavailable(chunk, tk.propName)
				continue
			}

			cacheTime := time.Now()
			for _, tgt := range chunk {
				v := &views[tgt.viewIdx]
				if v.Properties == nil {
					v.Properties = map[string]any{}
				}
				if rowErr := errorsByPK[v.PK]; rowErr != "" {
					v.Properties[tk.propName] = nil
					if v.ComputeErrors == nil {
						v.ComputeErrors = map[string]string{}
					}
					v.ComputeErrors[tk.propName] = ComputeErrorFunctionUnavailable
					continue
				}
				val, present := valuesByPK[v.PK]
				if !present {
					v.Properties[tk.propName] = nil
					if v.ComputeErrors == nil {
						v.ComputeErrors = map[string]string{}
					}
					v.ComputeErrors[tk.propName] = ComputeErrorFunctionUnavailable
					continue
				}
				v.Properties[tk.propName] = val
				s.derivedFnCache.put(tgt.cacheKey, val, cacheTime)
			}
		}
	}
}

func parseDerivedFunctionBatchOutput(raw any) (values map[string]any, rowErrors map[string]string, ok bool) {
	values = map[string]any{}
	rowErrors = map[string]string{}
	switch x := raw.(type) {
	case map[string]any:
		if rawErrs, hasErrs := x["errors"].(map[string]any); hasErrs {
			for k, v := range rawErrs {
				if v != nil {
					rowErrors[k] = fmt.Sprint(v)
				}
			}
		}
		if nested, hasValues := x["values"].(map[string]any); hasValues {
			for k, v := range nested {
				values[k] = v
			}
			return values, rowErrors, true
		}
		if resultsArr, hasResults := x["results"].([]any); hasResults {
			return parseDerivedFunctionBatchSlice(resultsArr, values, rowErrors)
		}
		// Plain map keyed directly by PK: {"WO-1": 0.92, "WO-2": 0.15}
		for k, v := range x {
			if k == "errors" {
				continue
			}
			values[k] = v
		}
		return values, rowErrors, true
	case []any:
		return parseDerivedFunctionBatchSlice(x, values, rowErrors)
	default:
		return nil, nil, false
	}
}

func parseDerivedFunctionBatchSlice(arr []any, values map[string]any, rowErrors map[string]string) (map[string]any, map[string]string, bool) {
	for _, item := range arr {
		m, isMap := item.(map[string]any)
		if !isMap {
			return nil, nil, false
		}
		pk, _ := m["pk"].(string)
		if pk == "" {
			continue
		}
		if errMsg, hasErr := m["error"].(string); hasErr && strings.TrimSpace(errMsg) != "" {
			rowErrors[pk] = errMsg
			continue
		}
		values[pk] = m["value"]
	}
	return values, rowErrors, true
}
