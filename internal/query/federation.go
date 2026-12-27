package query

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// TargetBranchHeader optionally overrides which branch a cross-ontology read queries on imported
// upstream ontologies during draft integration testing (format: "ontA=branchA,ontB=branchB" or a
// single branch name). When unset, cross-ontology reads always target the upstream's active main.
const TargetBranchHeader = "X-Onto-Target-Branch"

type targetBranchCtxKey struct{}

// WithTargetBranches binds optional cross-ontology target branch overrides onto ctx.
func WithTargetBranches(ctx context.Context, raw string) context.Context {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ctx
	}
	return context.WithValue(ctx, targetBranchCtxKey{}, raw)
}

func targetBranchFor(ctx context.Context, targetOnt string) string {
	raw, _ := ctx.Value(targetBranchCtxKey{}).(string)
	if raw == "" {
		return tenant.DefaultBranch
	}
	if !strings.Contains(raw, "=") {
		return tenant.NormalizeBranch(raw)
	}
	for _, part := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.TrimSpace(k) == targetOnt {
			return tenant.NormalizeBranch(v)
		}
	}
	return tenant.DefaultBranch
}

// crossOntologyTargetCtx builds the execution context for reading targetOnt within the SAME
// organization (never crossing tenant boundaries), clearing source-ontology CoW scenario overlay
// and targeting targetOnt's active main (or explicit X-Onto-Target-Branch override).
func (s *Service) crossOntologyTargetCtx(ctx context.Context, targetOnt string) context.Context {
	if reg, ok := s.Ontologies.(*omsclient.Registry); ok {
		reg.Allow(targetOnt)
	}
	tctx := omsclient.WithOntology(ctx, targetOnt)
	tctx = objstore.WithScenarioOverlay(tctx, nil)
	tctx = tenant.WithBranch(tctx, targetBranchFor(ctx, targetOnt))
	return s.withBranchMain(tctx)
}

func isVisibilityDeniedOrMissing(err error) bool {
	if err == nil {
		return false
	}
	ae := apperr.As(err)
	return ae.HTTPStatus == http.StatusNotFound || ae.HTTPStatus == http.StatusForbidden
}

// crossOntologyLinks resolves a single-object cross-ontology foreign-key navigation (FD002)
// enforcing dual-side security intersection (source already verified via s.Get; target verified
// via s.Get under targetOnt's Compass + OpenFGA + RestrictedView + Markings + Redaction + ReadAudit).
func (s *Service) crossOntologyLinks(
	ctx context.Context,
	c Caller,
	srcOnt *spec.CompiledOntology,
	srcView *ObjectView,
	nav *spec.Navigation,
) (*Page, error) {
	empty := &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}
	if srcView == nil || nav == nil || nav.Link == nil || nav.Link.ForeignKey == nil {
		return empty, nil
	}
	fkProp := nav.Link.ForeignKey.Property
	// Never traverse or infer through a foreign key property redacted from the caller on the source object.
	if slices.Contains(srcView.Redacted, fkProp) {
		return empty, nil
	}
	rawVal, ok := srcView.Properties[fkProp]
	if !ok || rawVal == nil {
		return empty, nil
	}
	targetPK := strings.TrimSpace(objstore.PKString(rawVal))
	if targetPK == "" {
		return empty, nil
	}

	targetCtx := s.crossOntologyTargetCtx(ctx, nav.TargetOntology)
	targetView, _, err := s.Get(targetCtx, c, nil, nav.Target, targetPK)
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, nil
		}
		return nil, err
	}
	if targetView == nil {
		return empty, nil
	}
	targetView.Ontology = nav.TargetOntology
	return &Page{
		Data:            []ObjectView{*targetView},
		OntologyVersion: srcOnt.Version,
		Visibility:      VisibilityPerObject,
	}, nil
}

// tryCrossOntologySearchAround intercepts an ObjectSetSearch whose top-level SearchAround
// (or Filter wrapping SearchAround) traverses a cross-ontology link (FD002), evaluating the
// source ObjectSet under caller permissions first and then querying the target ontology under
// the same caller's target permissions (dual-side intersection).
func (s *Service) tryCrossOntologySearchAround(
	ctx context.Context,
	c Caller,
	srcOnt *spec.CompiledOntology,
	expanded *objstore.ObjectSetDef,
	req ObjectSetSearchRequest,
) (*Page, bool, error) {
	if expanded == nil {
		return nil, false, nil
	}
	var sa *objstore.SearchAroundObjectSet
	var outerWhere *objstore.Where
	switch {
	case expanded.SearchAround != nil:
		sa = expanded.SearchAround
	case expanded.Filter != nil && expanded.Filter.From.SearchAround != nil:
		sa = expanded.Filter.From.SearchAround
		outerWhere = expanded.Filter.Where
	default:
		return nil, false, nil
	}

	fromPlan, err := objstore.InspectObjectSet(srcOnt, &sa.From, nil)
	if err != nil || fromPlan == nil || fromPlan.Target.Kind != objstore.SetTargetObject {
		return nil, false, nil
	}
	nav, ok := srcOnt.Navigate(fromPlan.Target.Name, sa.Link)
	if !ok || nav == nil || nav.Link == nil || !nav.Link.IsCrossOntology() || nav.Link.ForeignKey == nil {
		return nil, false, nil
	}

	fkProp := nav.Link.ForeignKey.Property
	// 1. Evaluate source ObjectSet under caller c's full source-ontology governance (paginated up to MaxScan).
	seenPKs := map[string]bool{}
	var targetPKVals []any
	token := ""
	collected := 0
	for collected < MaxScan {
		srcPage, serr := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
			ObjectSet:       sa.From,
			PageSize:        MaxPageSize,
			PageToken:       token,
			OntologyVersion: req.OntologyVersion,
		})
		if serr != nil {
			if isVisibilityDeniedOrMissing(serr) {
				return &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}, true, nil
			}
			return nil, true, serr
		}
		for _, row := range srcPage.Data {
			collected++
			if slices.Contains(row.Redacted, fkProp) {
				continue
			}
			val := row.Properties[fkProp]
			if val == nil {
				continue
			}
			pkStr := strings.TrimSpace(objstore.PKString(val))
			if pkStr == "" || seenPKs[pkStr] {
				continue
			}
			seenPKs[pkStr] = true
			targetPKVals = append(targetPKVals, val)
		}
		if srcPage.NextPageToken == "" || len(srcPage.Data) == 0 {
			break
		}
		token = srcPage.NextPageToken
	}

	if len(targetPKVals) == 0 {
		return &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}, true, nil
	}

	// 2. Resolve target ontology and evaluate target objects under caller c's full target governance.
	targetCtx := s.crossOntologyTargetCtx(ctx, nav.TargetOntology)
	targetOnt, err := s.ontology(targetCtx, nil)
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}, true, nil
		}
		return nil, true, err
	}
	targetOT := targetOnt.ObjectTypes[nav.Target]
	if targetOT == nil {
		return &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}, true, nil
	}

	inWhere := objstore.Where{In: &objstore.InCmp{Field: targetOT.PrimaryKey, Values: targetPKVals}}
	var combinedWhere *objstore.Where
	if outerWhere != nil {
		combinedWhere = &objstore.Where{And: []objstore.Where{inWhere, *outerWhere}}
	} else {
		combinedWhere = &inWhere
	}
	targetSet := objstore.ObjectSetDef{
		Filter: &objstore.FilterObjectSet{
			From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: targetOT.APIName}},
			Where: combinedWhere,
		},
	}
	page, err := s.ObjectSetSearch(targetCtx, c, ObjectSetSearchRequest{
		ObjectSet: targetSet,
		OrderBy:   req.OrderBy,
		PageSize:  req.PageSize,
		PageToken: req.PageToken,
	})
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}, true, nil
		}
		return nil, true, err
	}
	for i := range page.Data {
		page.Data[i].Ontology = nav.TargetOntology
	}
	return page, true, nil
}
