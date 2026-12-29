package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// PropInPred matches rows where stored scalar Property equals any of Values.
type PropInPred = objstore.PropInScope

// PKInPred matches rows where _pk equals any of PKs.
type PKInPred = objstore.PKInScope

// ParentPred matches rows whose single-valued FKProperty points to a live ParentType row matching Pred.
type ParentPred = objstore.ParentScope

// ScopePred is a database-agnostic relational predicate produced by two-phase OpenFGA scope
// compilation, aliased directly to objstore.RowScope so SQL compilation requires zero copying.
type ScopePred = objstore.RowScope

func predAll() ScopePred  { return ScopePred{All: true} }
func predNone() ScopePred { return ScopePred{None: true} }

func simplifyOr(parts []ScopePred) ScopePred {
	var keep []ScopePred
	for _, p := range parts {
		if p.All {
			return predAll()
		}
		if p.None {
			continue
		}
		keep = append(keep, p)
	}
	if len(keep) == 0 {
		return predNone()
	}
	if len(keep) == 1 {
		return keep[0]
	}
	return ScopePred{Or: keep}
}

func simplifyAnd(parts []ScopePred) ScopePred {
	var keep []ScopePred
	for _, p := range parts {
		if p.None {
			return predNone()
		}
		if p.All {
			continue
		}
		keep = append(keep, p)
	}
	if len(keep) == 0 {
		return predAll()
	}
	if len(keep) == 1 {
		return keep[0]
	}
	return ScopePred{And: keep}
}

// DirectTupleReader reads direct tuples (user, relation, objectType:*) stored in OpenFGA, so
// manual single-object grants are unioned with fga-sync derived property rules.
type DirectTupleReader interface {
	ReadDirectObjects(ctx context.Context, user, relation, objectType string) (ids []string, complete bool, err error)
}

// ReadDirectObjects calls OpenFGA POST /stores/{store_id}/read for direct tuples (user, relation, objectType:*).
func (f *OpenFGA) ReadDirectObjects(ctx context.Context, user, relation, objectType string) ([]string, bool, error) {
	reqBody, err := json.Marshal(map[string]any{
		"tuple_key": map[string]string{
			"user":     user,
			"relation": relation,
			"object":   objectType + ":",
		},
		"page_size":   100,
		"consistency": consistency(ctx),
	})
	if err != nil {
		return nil, false, err
	}
	storeID, _ := f.storeAndModelFor(ctx)
	url := fmt.Sprintf("%s/stores/%s/read", strings.TrimRight(f.APIURL, "/"), storeID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	f.setAuth(req)
	client := f.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, false, fmt.Errorf("%w: openfga read %s: %s", ErrUnavailable, resp.Status, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Tuples []struct {
			Key tupleKey `json:"key"`
		} `json:"tuples"`
		ContinuationToken string `json:"continuation_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, false, fmt.Errorf("%w: decode read: %v", ErrUnavailable, err)
	}
	if out.ContinuationToken != "" {
		return nil, false, nil
	}
	objs := make([]string, 0, len(out.Tuples))
	for _, t := range out.Tuples {
		objs = append(objs, t.Key.Object)
	}
	return stripType(objs, objectType), true, nil
}

// LoadModel fetches and parses the authorization model configured on f (or the store's latest model
// when f.ModelID is empty, without permanently pinning f.ModelID so model updates remain live).
func (f *OpenFGA) LoadModel(ctx context.Context) (*Model, error) {
	storeID, modelID := f.storeAndModelFor(ctx)
	adm := &Admin{APIURL: f.APIURL, Token: f.Token, HTTP: f.HTTP}
	if modelID != "" {
		var resp struct {
			AuthorizationModel json.RawMessage `json:"authorization_model"`
		}
		if err := adm.do(ctx, http.MethodGet, "/stores/"+storeID+"/authorization-models/"+modelID, nil, &resp); err != nil {
			return nil, err
		}
		return ParseModel(resp.AuthorizationModel)
	}
	_, raw, err := adm.LatestModel(ctx, storeID)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("openfga store %s has no authorization model", storeID)
	}
	return ParseModel(raw)
}

// ScopeResolver compiles OpenFGA relations into SQL-ready ScopePred trees using upper-level scope
// queries on VisibleSets.
type ScopeResolver struct {
	Model   *Model
	Visible *VisibleSets
	// Direct optionally reads manual single-object grants for `this` user relations.
	Direct DirectTupleReader
}

const maxScopeParentDepth = 3

var reSinglePropTemplate = regexp.MustCompile(`^([^{}]*)\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}([^{}]*)$`)

type parsedTupleTemplate struct {
	targetType string
	prefix     string
	prop       string
	suffix     string
}

func parseSinglePropTuple(ot *spec.ObjectType, target string) (parsedTupleTemplate, bool) {
	tType, rest, ok := strings.Cut(target, ":")
	if !ok || tType == "" || strings.Contains(tType, "{{") {
		return parsedTupleTemplate{}, false
	}
	m := reSinglePropTemplate.FindStringSubmatch(rest)
	if m == nil {
		return parsedTupleTemplate{}, false
	}
	p := ot.Properties[m[2]]
	if p == nil || p.IsDerived() || !p.Type.Base.IsScalar() {
		return parsedTupleTemplate{}, false
	}
	return parsedTupleTemplate{targetType: tType, prefix: m[1], prop: m[2], suffix: m[3]}, true
}

// usersetNode mirrors OpenFGA's JSON userset rewrite tree.
type usersetNode struct {
	This            json.RawMessage `json:"this,omitempty"`
	ComputedUserset *struct {
		Relation string `json:"relation"`
	} `json:"computedUserset,omitempty"`
	TupleToUserset *struct {
		Tupleset struct {
			Relation string `json:"relation"`
		} `json:"tupleset"`
		ComputedUserset struct {
			Relation string `json:"relation"`
		} `json:"computedUserset"`
	} `json:"tupleToUserset,omitempty"`
	Union *struct {
		Child []usersetNode `json:"child"`
	} `json:"union,omitempty"`
	Intersection *struct {
		Child []usersetNode `json:"child"`
	} `json:"intersection,omitempty"`
	Difference *struct {
		Base     usersetNode `json:"base"`
		Subtract usersetNode `json:"subtract"`
	} `json:"difference,omitempty"`
}

// Resolve builds a ScopePred matching every object of ot on which ALL principals in users
// (e.g. ["user:alice"], or ["user:agent", "user:alice"]) hold relation.
// ok is false when the OpenFGA relation cannot be statically reduced or an upper scope list is
// incomplete; callers then fall back to 1-phase ListObjects or per-object checks.
func (r *ScopeResolver) Resolve(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, relation string, users []string) (ScopePred, bool, error) {
	if ot == nil || ot.Authz == nil {
		return predAll(), true, nil
	}
	if r == nil || r.Model == nil || r.Visible == nil {
		return ScopePred{}, false, nil
	}
	if len(users) == 0 {
		return predNone(), true, nil
	}
	byFGAType := map[string]*spec.ObjectType{}
	for _, t := range ont.ObjectTypes {
		if !t.IsVirtual() && t.Authz != nil && t.Authz.FGAType != "" {
			// If two ObjectTypes share one FGAType, parent resolution would be ambiguous.
			if _, dup := byFGAType[t.Authz.FGAType]; dup {
				byFGAType[t.Authz.FGAType] = nil
			} else {
				byFGAType[t.Authz.FGAType] = t
			}
		}
	}
	parts := make([]ScopePred, 0, len(users))
	for _, u := range users {
		p, ok, err := r.resolveOne(ctx, ont, byFGAType, ot, relation, u, map[string]bool{}, 0)
		if err != nil || !ok {
			return ScopePred{}, false, err
		}
		if p.None {
			return predNone(), true, nil
		}
		parts = append(parts, p)
	}
	return simplifyAnd(parts), true, nil
}

func (r *ScopeResolver) resolveOne(ctx context.Context, ont *spec.CompiledOntology, byFGAType map[string]*spec.ObjectType,
	ot *spec.ObjectType, relation, user string, visiting map[string]bool, depth int) (ScopePred, bool, error) {
	if ot == nil || ot.Authz == nil || depth > maxScopeParentDepth {
		return ScopePred{}, false, nil
	}
	fgaType := ot.Authz.FGAType
	visitKey := ot.APIName + "#" + relation
	if visiting[visitKey] {
		return ScopePred{}, false, nil
	}
	visiting[visitKey] = true
	defer delete(visiting, visitKey)

	td := r.Model.typeDef(fgaType)
	if td == nil {
		return ScopePred{}, false, nil
	}
	raw, exists := td.Relations[relation]
	if !exists || bytes.Contains(raw, []byte(`"condition"`)) {
		return ScopePred{}, false, nil
	}
	// Reject relations whose metadata carries conditional or public wildcard direct grants.
	if td.Metadata != nil {
		if rm, hasMeta := td.Metadata.Relations[relation]; hasMeta {
			rawMeta, _ := json.Marshal(rm)
			if bytes.Contains(rawMeta, []byte(`"wildcard"`)) || bytes.Contains(rawMeta, []byte(`"condition"`)) {
				return ScopePred{}, false, nil
			}
		}
	}

	var node usersetNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return ScopePred{}, false, nil
	}
	return r.evalNode(ctx, ont, byFGAType, ot, relation, user, node, visiting, depth)
}

func (r *ScopeResolver) evalNode(ctx context.Context, ont *spec.CompiledOntology, byFGAType map[string]*spec.ObjectType,
	ot *spec.ObjectType, relation, user string, node usersetNode, visiting map[string]bool, depth int) (ScopePred, bool, error) {
	switch {
	case len(node.This) > 0:
		return r.evalThis(ctx, ot, relation, user)

	case node.ComputedUserset != nil:
		return r.resolveOne(ctx, ont, byFGAType, ot, node.ComputedUserset.Relation, user, visiting, depth)

	case node.TupleToUserset != nil:
		tuplesetRel := node.TupleToUserset.Tupleset.Relation
		compRel := node.TupleToUserset.ComputedUserset.Relation
		return r.evalTupleToUserset(ctx, ont, byFGAType, ot, tuplesetRel, compRel, user, visiting, depth)

	case node.Union != nil:
		parts := make([]ScopePred, 0, len(node.Union.Child))
		for _, ch := range node.Union.Child {
			p, ok, err := r.evalNode(ctx, ont, byFGAType, ot, relation, user, ch, visiting, depth)
			if err != nil || !ok {
				return ScopePred{}, false, err
			}
			parts = append(parts, p)
		}
		return simplifyOr(parts), true, nil

	case node.Intersection != nil:
		parts := make([]ScopePred, 0, len(node.Intersection.Child))
		for _, ch := range node.Intersection.Child {
			p, ok, err := r.evalNode(ctx, ont, byFGAType, ot, relation, user, ch, visiting, depth)
			if err != nil || !ok {
				return ScopePred{}, false, err
			}
			parts = append(parts, p)
		}
		return simplifyAnd(parts), true, nil

	case node.Difference != nil:
		base, ok, err := r.evalNode(ctx, ont, byFGAType, ot, relation, user, node.Difference.Base, visiting, depth)
		if err != nil || !ok {
			return ScopePred{}, false, err
		}
		sub, ok, err := r.evalNode(ctx, ont, byFGAType, ot, relation, user, node.Difference.Subtract, visiting, depth)
		if err != nil || !ok {
			return ScopePred{}, false, err
		}
		if base.None || sub.All {
			return predNone(), true, nil
		}
		if sub.None {
			return base, true, nil
		}
		return simplifyAnd([]ScopePred{base, {Not: &sub}}), true, nil
	}
	return ScopePred{}, false, nil
}

func (r *ScopeResolver) evalThis(ctx context.Context, ot *spec.ObjectType, relation, user string) (ScopePred, bool, error) {
	fgaType := ot.Authz.FGAType
	allowed := r.Model.directTypes(fgaType, relation)
	for _, dt := range allowed {
		// Direct userset grants on the leaf object (e.g. group#member) cannot be enumerated via a
		// single-user /read tuple scan; only "user" direct grants are safe here.
		if dt != "user" {
			return ScopePred{}, false, nil
		}
	}
	userID, ok := actorID(ctx, user) // properties hold the actor's ID
	if !ok || userID == "" {
		return ScopePred{}, false, nil
	}

	var branches []ScopePred
	for _, t := range ot.Authz.Tuples {
		if t.Relation != relation {
			continue
		}
		tpl, ok := parseSinglePropTuple(ot, t.Target)
		if !ok || tpl.targetType != "user" {
			return ScopePred{}, false, nil
		}
		if strings.HasPrefix(userID, tpl.prefix) && strings.HasSuffix(userID, tpl.suffix) {
			val := userID[len(tpl.prefix) : len(userID)-len(tpl.suffix)]
			branches = append(branches, ScopePred{PropIn: &PropInPred{Property: tpl.prop, Values: []string{val}}})
		}
	}
	if r.Direct != nil && contains(allowed, "user") {
		ids, complete, err := r.Direct.ReadDirectObjects(ctx, user, relation, fgaType)
		if err != nil || !complete {
			return ScopePred{}, false, err
		}
		if ids = objectPKs(ctx, ids); len(ids) > 0 {
			branches = append(branches, ScopePred{PKIn: &PKInPred{PKs: ids}})
		}
	}
	return simplifyOr(branches), true, nil
}

func (r *ScopeResolver) evalTupleToUserset(ctx context.Context, ont *spec.CompiledOntology, byFGAType map[string]*spec.ObjectType,
	ot *spec.ObjectType, tuplesetRel, compRel, user string, visiting map[string]bool, depth int) (ScopePred, bool, error) {
	fgaType := ot.Authz.FGAType
	allowed := r.Model.directTypes(fgaType, tuplesetRel)
	if len(allowed) == 0 {
		return ScopePred{}, false, nil
	}

	var matching []parsedTupleTemplate
	coveredTypes := map[string]bool{}
	for _, t := range ot.Authz.Tuples {
		if t.Relation != tuplesetRel {
			continue
		}
		tpl, ok := parseSinglePropTuple(ot, t.Target)
		if !ok {
			return ScopePred{}, false, nil
		}
		matching = append(matching, tpl)
		coveredTypes[tpl.targetType] = true
	}
	if len(matching) == 0 {
		return ScopePred{}, false, nil
	}
	// Every allowed direct user type on tuplesetRel must come from ot.Authz.Tuples so no un-modeled
	// manual tupleset edge can be missed.
	for _, dt := range allowed {
		if !coveredTypes[dt] {
			return ScopePred{}, false, nil
		}
	}

	var branches []ScopePred
	for _, tpl := range matching {
		if parentOT, isObj := byFGAType[tpl.targetType]; isObj {
			if parentOT == nil || tpl.prefix != "" || tpl.suffix != "" {
				return ScopePred{}, false, nil
			}
			parentPred, ok, err := r.resolveOne(ctx, ont, byFGAType, parentOT, compRel, user, visiting, depth+1)
			if err != nil || !ok {
				return ScopePred{}, false, err
			}
			if parentPred.None {
				continue
			}
			branches = append(branches, ScopePred{Parent: &ParentPred{
				FKProperty: tpl.prop,
				ParentType: parentOT.APIName,
				Pred:       parentPred,
			}})
			continue
		}

		// Upper-level external scope type (e.g. "base"): list visible scope IDs via VisibleSets cache.
		vis, err := r.Visible.ForScopes(ctx, []string{user}, compRel, tpl.targetType)
		if err != nil || !vis.Complete {
			return ScopePred{}, false, err
		}
		var vals []string
		for _, id := range vis.IDs {
			if strings.HasPrefix(id, tpl.prefix) && strings.HasSuffix(id, tpl.suffix) && len(id) >= len(tpl.prefix)+len(tpl.suffix) {
				vals = append(vals, id[len(tpl.prefix):len(id)-len(tpl.suffix)])
			}
		}
		if len(vals) == 0 {
			continue
		}
		branches = append(branches, ScopePred{PropIn: &PropInPred{Property: tpl.prop, Values: vals}})
	}
	return simplifyOr(branches), true, nil
}

// BatchAllowed evaluates whether ALL principals in users hold relation on each pk of fgaType.
// It uses sets.For first when available (zero per-row RPCs on cache hit) and falls back to bounded
// concurrent az.Check calls over unique PKs.
func BatchAllowed(ctx context.Context, az Authorizer, sets *VisibleSets, users []string, relation, fgaType string, pks []string) (map[string]bool, error) {
	out := make(map[string]bool, len(pks))
	if len(pks) == 0 || len(users) == 0 {
		return out, nil
	}
	if sets != nil {
		if vis, err := sets.For(ctx, users, relation, fgaType); err == nil && vis.Complete {
			for _, pk := range pks {
				if vis.Has(pk) {
					out[pk] = true
				}
			}
			return out, nil
		}
	}
	if az == nil {
		return out, nil
	}

	uniq := make([]string, 0, len(pks))
	seen := make(map[string]bool, len(pks))
	for _, pk := range pks {
		if !seen[pk] {
			seen[pk] = true
			uniq = append(uniq, pk)
		}
	}

	const workers = 16
	sem := make(chan struct{}, workers)
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup

	for _, pk := range uniq {
		pk := pk
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			mu.Lock()
			failed := firstErr != nil
			mu.Unlock()
			if failed {
				return
			}

			obj := ObjectName(ctx, fgaType, pk)
			allowed := true
			for _, u := range users {
				ok, err := az.Check(ctx, u, relation, obj)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				if !ok {
					allowed = false
					break
				}
			}
			if allowed {
				mu.Lock()
				out[pk] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}
