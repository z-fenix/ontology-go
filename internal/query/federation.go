package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// TargetBranchHeader optionally overrides which branch a cross-ontology read queries on imported
// or downstream federated ontologies during draft integration testing (format: "ontA=branchA,ontB=branchB"
// or a single branch name). When unset, cross-ontology reads always target active main.
const TargetBranchHeader = "X-Onto-Target-Branch"

// MaxFederatedVirtualKeys bounds batched primary-key intersection when either side of a
// cross-ontology traversal or polymorphic interface query is backed by a VIRTUAL connector table.
const MaxFederatedVirtualKeys = 5000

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

func targetBranchOverrides(ctx context.Context) map[string]string {
	raw, _ := ctx.Value(targetBranchCtxKey{}).(string)
	if raw == "" || !strings.Contains(raw, "=") {
		return nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		k = strings.TrimSpace(k)
		if ok && k != "" {
			out[k] = tenant.NormalizeBranch(v)
		}
	}
	return out
}

// FederatedSetStore is the SQL-native cross-ontology extension implemented by *objstore.Store.
type FederatedSetStore interface {
	FederatedSearchAround(ctx context.Context, q objstore.FederatedSearchAroundQuery) ([]*objstore.Object, *objstore.Position, error)
	FederatedSearchAroundAggregate(ctx context.Context, q objstore.FederatedSearchAroundAggQuery) ([]objstore.AggRow, bool, error)
	FederatedInterfaceSearch(ctx context.Context, q objstore.FederatedInterfaceSearchQuery) ([]objstore.FederatedObject, *objstore.Position, error)
	FederatedInterfaceAggregate(ctx context.Context, q objstore.FederatedInterfaceAggQuery) ([]objstore.AggRow, bool, error)
}

// FederationConsumerRef mirrors one same-organization downstream dependency row in oms.ontology_import_ref.
type FederationConsumerRef struct {
	ConsumerOntology string
	ConsumerVersion  int64
	ProviderOntology string
	Alias            string
	MinVersion       int64
	ReverseLinks     []spec.ReverseFederationLink
	InterfaceImpls   map[string][]string
}

// FederationResolver discovers same-organization downstream consumers of a provider ontology.
type FederationResolver interface {
	ListDownstreamConsumers(ctx context.Context, providerOntology string) ([]FederationConsumerRef, error)
}

// BranchAccessChecker verifies that a caller has permission to read a non-main draft branch of targetOnt.
type BranchAccessChecker interface {
	CheckBranchReadAccess(ctx context.Context, c Caller, targetOnt, branch string) error
}

// PGFederationResolver reads same-organization dependency rows from oms.ontology_import_ref
// under strict PostgreSQL 19 tenant RLS, and verifies oms.branch draft access.
type PGFederationResolver struct {
	Pool *pgxpool.Pool
}

// NewPGFederationResolver builds a PostgreSQL-backed FederationResolver and BranchAccessChecker.
func NewPGFederationResolver(pool *pgxpool.Pool) *PGFederationResolver {
	if pool == nil {
		return nil
	}
	return &PGFederationResolver{Pool: pool}
}

func (p *PGFederationResolver) ListDownstreamConsumers(ctx context.Context, providerOntology string) ([]FederationConsumerRef, error) {
	if p == nil || p.Pool == nil {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var out []FederationConsumerRef
	err := tenant.WithTxOptions(ctx, p.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT consumer_ontology, consumer_version, provider_ontology, alias, min_version, referenced_assets
FROM oms.ontology_import_ref
WHERE org_id = $1 AND provider_ontology = $2
ORDER BY consumer_ontology`, orgID, providerOntology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r FederationConsumerRef
			var rawAssets []byte
			if err := rows.Scan(&r.ConsumerOntology, &r.ConsumerVersion, &r.ProviderOntology, &r.Alias, &r.MinVersion, &rawAssets); err != nil {
				return err
			}
			var assets struct {
				ReverseLinks             []spec.ReverseFederationLink `json:"reverseLinks"`
				InterfaceImplementations map[string][]string          `json:"interfaceImplementations"`
			}
			_ = json.Unmarshal(rawAssets, &assets)
			r.ReverseLinks = assets.ReverseLinks
			r.InterfaceImpls = assets.InterfaceImplementations
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGFederationResolver) CheckBranchReadAccess(ctx context.Context, c Caller, targetOnt, branch string) error {
	if p == nil || p.Pool == nil {
		return nil
	}
	branch = tenant.NormalizeBranch(branch)
	if branch == tenant.DefaultBranch {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	var createdBy, status string
	err := tenant.WithTxOptions(ctx, p.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT created_by, status
FROM oms.branch
WHERE org_id = $1 AND ontology = $2 AND name = $3`, orgID, targetOnt, branch).Scan(&createdBy, &status)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "BRANCH_NOT_FOUND",
				"draft branch %q not found on ontology %q", branch, targetOnt)
		}
		return err
	}
	if callerCanReadDraftBranch(c, createdBy) {
		return nil
	}
	return apperr.New(http.StatusForbidden, "TARGET_BRANCH_FORBIDDEN",
		"caller %q does not have read permission on draft branch %q of ontology %q", c.ID, branch, targetOnt)
}

func callerCanReadDraftBranch(c Caller, createdBy string) bool {
	if strings.EqualFold(c.Kind, "SERVICE") {
		return true
	}
	if slices.Contains(c.Groups, "sys_admin") || slices.Contains(c.Groups, "platform_admin") ||
		slices.Contains(c.Groups, "ontology_admin") || slices.Contains(c.Groups, "ontology_editor") ||
		slices.Contains(c.Groups, "studio_contributor") ||
		slices.Contains(c.Roles, "sys_admin") || slices.Contains(c.Roles, "platform_admin") ||
		slices.Contains(c.Roles, "ontology_admin") || slices.Contains(c.Roles, "ontology_editor") ||
		slices.Contains(c.Roles, "studio_contributor") {
		return true
	}
	person, ok := c.person()
	return ok && createdBy != "" && person == createdBy
}

// crossOntologyTargetCtx builds the execution context for reading targetOnt within the SAME
// organization (never crossing tenant boundaries), binding targetOnt's linked cross-ontology
// child scenario overlay if active (never inheriting the source ontology's own overlay) and
// targeting targetOnt's active main (or explicit X-Onto-Target-Branch override).
func (s *Service) crossOntologyTargetCtx(ctx context.Context, targetOnt string) context.Context {
	if reg, ok := s.Ontologies.(*omsclient.Registry); ok {
		reg.Allow(targetOnt)
	}
	tctx := omsclient.WithOntology(ctx, targetOnt)
	var tgtOverlay *objstore.ScenarioOverlay
	if fedOverlays := objstore.FederatedScenarioOverlaysFromContext(ctx); len(fedOverlays) > 0 {
		tgtOverlay = fedOverlays[targetOnt]
	}
	tctx = objstore.WithScenarioOverlay(tctx, tgtOverlay)
	tctx = objstore.WithMainCompiled(tctx, nil)
	tctx = tenant.WithBranch(tctx, targetBranchFor(ctx, targetOnt))
	return s.withBranchMain(tctx)
}

func (s *Service) checkTargetBranchAccess(ctx context.Context, c Caller, targetOnt string) error {
	branch := targetBranchFor(ctx, targetOnt)
	if branch == tenant.DefaultBranch {
		return nil
	}
	if s.BranchAccess != nil {
		return s.BranchAccess.CheckBranchReadAccess(ctx, c, targetOnt, branch)
	}
	if pg, ok := s.Federation.(BranchAccessChecker); ok {
		return pg.CheckBranchReadAccess(ctx, c, targetOnt, branch)
	}
	return nil
}

func isVisibilityDeniedOrMissing(err error) bool {
	if err == nil {
		return false
	}
	ae := apperr.As(err)
	return ae.HTTPStatus == http.StatusNotFound || ae.HTTPStatus == http.StatusForbidden
}

// extractConsumerFederationRef dynamically derives reverse links and interface implementations from
// a live compiled consumer ontology targeting providerOnt (used for draft branches and legacy rows).
func extractConsumerFederationRef(providerOnt string, consOnt *spec.CompiledOntology) (FederationConsumerRef, bool) {
	if consOnt == nil {
		return FederationConsumerRef{}, false
	}
	var imp *spec.OntologyImport
	for i := range consOnt.Imports {
		if consOnt.Imports[i].Ontology == providerOnt {
			imp = &consOnt.Imports[i]
			break
		}
	}
	if imp == nil {
		return FederationConsumerRef{}, false
	}
	prefix := imp.Alias + "."
	ifImpls := map[string][]string{}
	for _, ot := range consOnt.ObjectTypes {
		if ot == nil {
			continue
		}
		for _, impl := range ot.Implements {
			if strings.HasPrefix(impl, prefix) {
				bareIf := strings.TrimPrefix(impl, prefix)
				ifImpls[bareIf] = append(ifImpls[bareIf], ot.APIName)
			}
		}
	}
	for k := range ifImpls {
		sort.Strings(ifImpls[k])
	}
	var revLinks []spec.ReverseFederationLink
	for _, lt := range consOnt.LinkTypes {
		if lt == nil || lt.TargetOntology != providerOnt {
			continue
		}
		fkProp := ""
		if lt.ForeignKey != nil {
			fkProp = lt.ForeignKey.Property
		}
		card := lt.To.Cardinality
		if card == "" {
			card = spec.CardMany
		}
		revNav := strings.TrimSpace(lt.To.APIName)
		if revNav == "" {
			revNav = "external_" + lt.APIName
		}
		revLinks = append(revLinks, spec.ReverseFederationLink{
			LinkType:           lt.APIName,
			ConsumerOntology:   consOnt.APIName,
			ConsumerObjectType: lt.From.ObjectType,
			ConsumerNavName:    lt.From.APIName,
			FKProperty:         fkProp,
			ProviderObjectType: lt.To.ObjectType,
			ReverseNavName:     revNav,
			Cardinality:        card,
		})
	}
	sort.Slice(revLinks, func(i, j int) bool { return revLinks[i].LinkType < revLinks[j].LinkType })
	return FederationConsumerRef{
		ConsumerOntology: consOnt.APIName,
		ConsumerVersion:  consOnt.Version,
		ProviderOntology: providerOnt,
		Alias:            imp.Alias,
		MinVersion:       imp.MinVersion,
		ReverseLinks:     revLinks,
		InterfaceImpls:   ifImpls,
	}, true
}

func (s *Service) listDownstreamConsumers(ctx context.Context, c Caller, providerOnt string) ([]FederationConsumerRef, error) {
	byConsumer := map[string]FederationConsumerRef{}
	if s.Federation != nil {
		rows, err := s.Federation.ListDownstreamConsumers(ctx, providerOnt)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			// Normalize ConsumerOntology on reverse links and hydrate if row came from pre-2.0 metadata.
			for i := range r.ReverseLinks {
				if r.ReverseLinks[i].ConsumerOntology == "" {
					r.ReverseLinks[i].ConsumerOntology = r.ConsumerOntology
				}
			}
			byConsumer[r.ConsumerOntology] = r
		}
	}
	// If X-Onto-Target-Branch overrides any consumer ontology, inspect that draft branch live
	// (after verifying draft branch read permission).
	overrides := targetBranchOverrides(ctx)
	for consName, br := range overrides {
		if consName == providerOnt || br == tenant.DefaultBranch {
			continue
		}
		if err := s.checkTargetBranchAccess(ctx, c, consName); err != nil {
			return nil, err
		}
		cctx := s.crossOntologyTargetCtx(ctx, consName)
		consOnt, err := s.ontology(cctx, nil)
		if err != nil || consOnt == nil {
			continue
		}
		if ref, ok := extractConsumerFederationRef(providerOnt, consOnt); ok {
			byConsumer[consName] = ref
		}
	}
	// Hydrate any consumer whose persisted row has empty ReverseLinks/InterfaceImpls or non-main branch override.
	names := make([]string, 0, len(byConsumer))
	for name := range byConsumer {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]FederationConsumerRef, 0, len(names))
	for _, name := range names {
		ref := byConsumer[name]
		if targetBranchFor(ctx, name) != tenant.DefaultBranch {
			if err := s.checkTargetBranchAccess(ctx, c, name); err != nil {
				return nil, err
			}
			cctx := s.crossOntologyTargetCtx(ctx, name)
			if consOnt, err := s.ontology(cctx, nil); err == nil && consOnt != nil {
				if dyn, ok := extractConsumerFederationRef(providerOnt, consOnt); ok {
					ref = dyn
				}
			}
		} else if len(ref.ReverseLinks) == 0 && len(ref.InterfaceImpls) == 0 {
			cctx := s.crossOntologyTargetCtx(ctx, name)
			if consOnt, err := s.ontology(cctx, nil); err == nil && consOnt != nil {
				if dyn, ok := extractConsumerFederationRef(providerOnt, consOnt); ok {
					ref = dyn
				}
			}
		}
		out = append(out, ref)
	}
	return out, nil
}

// ---------- Cross-Ontology Derived Context, Visibility, Field Guard & Redaction ----------

// attachFederatedContext loads live imported upstream ontologies referenced by ont (checking
// draft branch access and Compass governance) and binds them onto ctx for SQL derived joins.
func (s *Service) attachFederatedContext(ctx context.Context, c Caller, ont *spec.CompiledOntology) (context.Context, map[string]*spec.CompiledOntology, map[string]bool, error) {
	if ont == nil || len(ont.Imports) == 0 {
		return ctx, nil, nil, nil
	}
	fedOnts := map[string]*spec.CompiledOntology{}
	fedMainOnts := map[string]*spec.CompiledOntology{}
	denied := map[string]bool{}
	for _, imp := range ont.Imports {
		if err := s.checkTargetBranchAccess(ctx, c, imp.Ontology); err != nil {
			return ctx, nil, nil, err
		}
		tctx := s.crossOntologyTargetCtx(ctx, imp.Ontology)
		upOnt, err := s.ontology(tctx, nil)
		if err != nil || upOnt == nil {
			denied[imp.Ontology] = true
			continue
		}
		if cerr := s.checkOntologyCompass(tctx, c, upOnt); cerr != nil {
			denied[imp.Ontology] = true
			continue
		}
		fedOnts[imp.Ontology] = upOnt
		if mainUp := objstore.MainCompiledFromContext(tctx); mainUp != nil {
			fedMainOnts[imp.Ontology] = mainUp
		}
	}
	if len(fedOnts) > 0 {
		ctx = objstore.WithFederatedOntologies(ctx, fedOnts)
	}
	if len(fedMainOnts) > 0 {
		ctx = objstore.WithFederatedMainOntologies(ctx, fedMainOnts)
	}
	return ctx, fedOnts, denied, nil
}

// resolveCrossOntologyDerivedVis populates VisMap["<targetOnt>.<targetType>"] with the caller's
// visibility over every upstream ObjectType referenced by derived properties on types.
func (s *Service) resolveCrossOntologyDerivedVis(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	types []string,
	base objstore.VisMap,
) (objstore.VisMap, error) {
	if ont == nil || len(ont.Imports) == 0 {
		return base, nil
	}
	fedOnts := objstore.FederatedOntologiesFromContext(ctx)
	need := map[string]struct{ ont, typ string }{}
	for _, t := range types {
		ot := ont.ObjectTypes[t]
		if ot == nil {
			continue
		}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || !p.IsDerived() {
				continue
			}
			for _, cr := range ont.CrossOntologyDerivedSources(t, pn) {
				vk := objstore.FederatedVisKey(cr.TargetOntology, cr.TargetType)
				need[vk] = struct{ ont, typ string }{cr.TargetOntology, cr.TargetType}
			}
		}
	}
	if len(need) == 0 {
		return base, nil
	}
	out := maps.Clone(base)
	if out == nil {
		out = objstore.VisMap{}
	}
	for vk, target := range need {
		upOnt := fedOnts[target.ont]
		if upOnt == nil {
			out[vk] = objstore.TypeAccess{PKs: []string{}}
			continue
		}
		upOT := upOnt.ObjectTypes[target.typ]
		if upOT == nil || !authz.ObjectTypePermittedByMarkings(upOT, c.Markings) {
			out[vk] = objstore.TypeAccess{PKs: []string{}}
			continue
		}
		tctx := s.crossOntologyTargetCtx(ctx, target.ont)
		vis := s.sqlVisibilityFor(tctx, c, upOnt, upOT)
		access, ok := vis.toTypeAccess()
		if !ok {
			pks, err := s.listVisiblePKsPerObject(tctx, c, upOnt, upOT)
			if err != nil {
				return nil, err
			}
			access = objstore.TypeAccess{PKs: pks}
		}
		out[vk] = mergeTypeAccess(access, out[vk])
	}
	return out, nil
}

// checkCrossOntologyDerivedFields enforces upstream Compass, Markings, Cipher, and Sensitivity
// clearance checks whenever a query filters, sorts, or aggregates on a cross-ontology derived property.
func (s *Service) checkCrossOntologyDerivedFields(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	fields []objstore.QueryField,
	extra objstore.VisMap,
) (objstore.VisMap, error) {
	if ont == nil || len(ont.Imports) == 0 {
		return extra, nil
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	users, usersOK := callerUsers(ctx, c)
	_, hasSetStore := s.Store.(SetStore)
	fedOnts := objstore.FederatedOntologiesFromContext(ctx)

	for _, f := range fields {
		crefs := ont.CrossOntologyDerivedSources(f.Type, f.Field)
		for _, cr := range crefs {
			upOnt := fedOnts[cr.TargetOntology]
			if upOnt == nil {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"querying cross-ontology derived property %s.%s requires access to upstream ontology %q",
					f.Type, f.Field, cr.TargetOntology)
			}
			upOT := upOnt.ObjectTypes[cr.TargetType]
			if upOT == nil {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"upstream target %s.%s for derived property %s.%s is unavailable",
					cr.TargetOntology, cr.TargetType, f.Type, f.Field)
			}
			if !authz.ObjectTypePermittedByMarkings(upOT, c.Markings) {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"querying cross-ontology derived property %s.%s requires markings %v",
					f.Type, f.Field, upOT.Markings)
			}
			if cr.TargetField == "" {
				continue
			}
			upProp := upOT.Properties[cr.TargetField]
			if upProp == nil {
				continue
			}
			if upProp.Cipher != nil {
				return nil, apperr.New(http.StatusBadRequest, "CIPHER_FIELD_NOT_QUERYABLE",
					"cross-ontology derived property %s.%s references cipher-encrypted property %s.%s.%s",
					f.Type, f.Field, cr.TargetOntology, cr.TargetType, cr.TargetField)
			}
			if !authz.PropertyPermittedByMarkings(upProp, c.Markings) {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"querying cross-ontology derived property %s.%s requires markings %v",
					f.Type, f.Field, upProp.Markings)
			}
			if !authz.NeedsRedaction(upProp, level) {
				continue
			}
			if upProp.VisibleToRelation == "" || upOT.Authz == nil || !usersOK || s.Visible == nil {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"filtering, sorting or aggregating on cross-ontology derived property %s.%s (%s.%s.%s: %s) requires a higher clearance",
					f.Type, f.Field, cr.TargetOntology, cr.TargetType, cr.TargetField, upProp.Sensitivity)
			}
			tctx := s.crossOntologyTargetCtx(ctx, cr.TargetOntology)
			var fieldScope *objstore.RowScope
			var fieldPKs []string
			if s.FGAModel != nil && hasSetStore {
				sr := &authz.ScopeResolver{Model: s.FGAModel, Visible: s.Visible, Direct: s.DirectTuples}
				if pred, ok, err := sr.Resolve(tctx, upOnt, upOT, upProp.VisibleToRelation, users); err == nil && ok {
					fieldScope = &pred
				}
			}
			if fieldScope == nil {
				set, err := s.Visible.For(tctx, users, upProp.VisibleToRelation, upOT.Authz.FGAType)
				if err != nil || !set.Complete {
					return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
						"filtering, sorting or aggregating on cross-ontology derived property %s.%s requires a higher clearance",
						f.Type, f.Field)
				}
				fieldPKs = set.IDs
			}
			if extra == nil {
				extra = objstore.VisMap{}
			}
			vk := objstore.FederatedVisKey(cr.TargetOntology, cr.TargetType)
			extra[vk] = mergeTypeAccess(extra[vk], objstore.TypeAccess{PKs: fieldPKs, Scope: fieldScope})
		}
	}
	return extra, nil
}

// redactCrossOntologyDerivedViews ensures that whenever a cross-ontology derived property reads an
// upstream column that triggers static sensitivity redaction, CBAC Markings denial, Cipher encryption,
// Compass denial, or cell-level dynamic ABAC maskingPolicy on the referenced upstream row, its value
// is strictly set to nil and the property name is recorded in ObjectView.Redacted (__redacted).
func (s *Service) redactCrossOntologyDerivedViews(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	objs []*objstore.Object,
	views []ObjectView,
) error {
	if ont == nil || len(ont.Imports) == 0 || len(objs) == 0 {
		return nil
	}
	fedOnts := objstore.FederatedOntologiesFromContext(ctx)
	if len(fedOnts) == 0 {
		var err error
		ctx, fedOnts, _, err = s.attachFederatedContext(ctx, c, ont)
		if err != nil {
			return err
		}
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	users, usersOK := callerUsers(ctx, c)
	actor := c.ActorContext()

	type upRefKey struct {
		ont string
		typ string
	}
	// Preload referenced upstream objects needed for cell-level maskingPolicy or visibleToRelation checks.
	needPKs := map[upRefKey]map[string]bool{}
	needRel := map[struct{ ont, typ, rel string }]map[string]bool{}

	for i, o := range objs {
		if i >= len(views) {
			break
		}
		ot := ont.ObjectTypes[o.Ref.Type]
		if ot == nil {
			continue
		}
		for _, pn := range ot.PropertyOrder {
			dp := ot.Properties[pn]
			if dp == nil || !dp.IsDerived() || slices.Contains(views[i].Redacted, pn) {
				continue
			}
			crefs := ont.CrossOntologyDerivedSources(ot.APIName, pn)
			for _, cr := range crefs {
				upOnt := fedOnts[cr.TargetOntology]
				if upOnt == nil {
					continue
				}
				upOT := upOnt.ObjectTypes[cr.TargetType]
				if upOT == nil || cr.TargetField == "" {
					continue
				}
				upProp := upOT.Properties[cr.TargetField]
				if upProp == nil {
					continue
				}
				if cr.LocalType == ot.APIName && cr.LocalFKField != "" {
					rawFK := o.Props[cr.LocalFKField]
					pkStr := strings.TrimSpace(objstore.PKString(rawFK))
					if pkStr != "" {
						if upProp.MaskingPolicy != nil {
							k := upRefKey{cr.TargetOntology, cr.TargetType}
							if needPKs[k] == nil {
								needPKs[k] = map[string]bool{}
							}
							needPKs[k][pkStr] = true
						}
						if authz.NeedsRedaction(upProp, level) && upProp.VisibleToRelation != "" && upOT.Authz != nil && usersOK {
							rk := struct{ ont, typ, rel string }{cr.TargetOntology, cr.TargetType, upProp.VisibleToRelation}
							if needRel[rk] == nil {
								needRel[rk] = map[string]bool{}
							}
							needRel[rk][pkStr] = true
						}
					}
				}
			}
		}
	}

	fetchedUp := map[upRefKey]map[string]*objstore.Object{}
	for k, pkSet := range needPKs {
		upOnt := fedOnts[k.ont]
		if upOnt == nil {
			continue
		}
		upOT := upOnt.ObjectTypes[k.typ]
		if upOT == nil {
			continue
		}
		pks := make([]string, 0, len(pkSet))
		for pk := range pkSet {
			pks = append(pks, pk)
		}
		tctx := s.crossOntologyTargetCtx(ctx, k.ont)
		found, err := s.getObjects(tctx, upOnt, upOT, pks, nil)
		if err != nil {
			continue
		}
		byPK := make(map[string]*objstore.Object, len(found))
		for ref, uo := range found {
			ok, verr := s.visibleObject(tctx, c, upOT, uo)
			if verr == nil && ok {
				byPK[ref.PK] = uo
			}
		}
		fetchedUp[k] = byPK
	}

	unlockedRel := map[struct{ ont, typ, rel string }]map[string]bool{}
	for rk, pkSet := range needRel {
		upOnt := fedOnts[rk.ont]
		if upOnt == nil || upOnt.ObjectTypes[rk.typ] == nil || upOnt.ObjectTypes[rk.typ].Authz == nil {
			continue
		}
		pks := make([]string, 0, len(pkSet))
		for pk := range pkSet {
			pks = append(pks, pk)
		}
		tctx := s.crossOntologyTargetCtx(ctx, rk.ont)
		allowed, err := authz.BatchAllowed(tctx, s.Authz, s.Visible, users, rk.rel, upOnt.ObjectTypes[rk.typ].Authz.FGAType, pks)
		if err == nil {
			unlockedRel[rk] = allowed
		}
	}

	for i, o := range objs {
		if i >= len(views) {
			break
		}
		ot := ont.ObjectTypes[o.Ref.Type]
		if ot == nil {
			continue
		}
		redSet := make(map[string]bool, len(views[i].Redacted))
		for _, r := range views[i].Redacted {
			redSet[r] = true
		}
		added := false
		for _, pn := range ot.PropertyOrder {
			dp := ot.Properties[pn]
			if dp == nil || !dp.IsDerived() || redSet[pn] {
				continue
			}
			crefs := ont.CrossOntologyDerivedSources(ot.APIName, pn)
			if len(crefs) == 0 {
				continue
			}
			redact := false
			for _, cr := range crefs {
				upOnt := fedOnts[cr.TargetOntology]
				if upOnt == nil {
					redact = true
					break
				}
				upOT := upOnt.ObjectTypes[cr.TargetType]
				if upOT == nil || !authz.ObjectTypePermittedByMarkings(upOT, c.Markings) {
					redact = true
					break
				}
				if cr.TargetField == "" {
					continue
				}
				upProp := upOT.Properties[cr.TargetField]
				if upProp == nil || upProp.Cipher != nil || !authz.PropertyPermittedByMarkings(upProp, c.Markings) {
					redact = true
					break
				}
				fkPK := ""
				if cr.LocalType == ot.APIName && cr.LocalFKField != "" {
					fkPK = strings.TrimSpace(objstore.PKString(o.Props[cr.LocalFKField]))
				}
				if authz.NeedsRedaction(upProp, level) {
					unlocked := false
					if upProp.VisibleToRelation != "" && fkPK != "" {
						rk := struct{ ont, typ, rel string }{cr.TargetOntology, cr.TargetType, upProp.VisibleToRelation}
						unlocked = unlockedRel[rk][fkPK]
					}
					if !unlocked {
						redact = true
						break
					}
				}
				if upProp.MaskingPolicy != nil {
					if fkPK != "" {
						if upObj := fetchedUp[upRefKey{cr.TargetOntology, cr.TargetType}][fkPK]; upObj != nil {
							unmasked, _, _, merr := authz.MatchPropertyMasking(upOT, upProp, actor, upObj.Props)
							if merr != nil || !unmasked {
								redact = true
								break
							}
						}
					} else {
						// Multi-hop local -> cross-ontology aggregate referencing a masked upstream column:
						// fail closed if any masking policy requires cell-level evaluation beyond direct FK.
						unmasked, _, _, merr := authz.MatchPropertyMasking(upOT, upProp, actor, nil)
						if merr != nil || !unmasked {
							redact = true
							break
						}
					}
				}
			}
			if redact {
				views[i].Properties[pn] = nil
				views[i].Redacted = append(views[i].Redacted, pn)
				redSet[pn] = true
				added = true
			}
		}
		if added && len(views[i].Redacted) > 1 {
			sort.Strings(views[i].Redacted)
		}
	}
	return nil
}

// ---------- Forward & Reverse Single-Object Cross-Ontology Links ----------

// crossOntologyLinks resolves a single-object forward cross-ontology foreign-key navigation (FD002)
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
	// Never traverse or infer through a foreign key property redacted or cell-masked on the source object.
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

	if err := s.checkTargetBranchAccess(ctx, c, nav.TargetOntology); err != nil {
		return nil, err
	}
	targetCtx := s.crossOntologyTargetCtx(ctx, nav.TargetOntology)
	targetOnt, err := s.ontology(targetCtx, nil)
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, nil
		}
		return nil, err
	}
	if err := s.checkOntologyCompass(targetCtx, c, targetOnt); err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, nil
		}
		return nil, err
	}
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

func (s *Service) resolveReverseLink(
	ctx context.Context,
	c Caller,
	providerOnt, providerType, nav string,
) (*spec.ReverseFederationLink, bool, error) {
	consumers, err := s.listDownstreamConsumers(ctx, c, providerOnt)
	if err != nil {
		return nil, true, err
	}
	if len(consumers) == 0 {
		return nil, false, nil
	}
	qualConsumer, bareNav, hasDot := strings.Cut(nav, ".")
	var matches []spec.ReverseFederationLink
	for _, cons := range consumers {
		for _, rl := range cons.ReverseLinks {
			if rl.ProviderObjectType != providerType {
				continue
			}
			if rl.ConsumerOntology == "" {
				rl.ConsumerOntology = cons.ConsumerOntology
			}
			if hasDot {
				if rl.ConsumerOntology == qualConsumer && rl.ReverseNavName == bareNav {
					matches = append(matches, rl)
				}
			} else if rl.ReverseNavName == nav {
				matches = append(matches, rl)
			}
		}
	}
	if len(matches) == 0 {
		return nil, false, nil
	}
	if len(matches) > 1 {
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = m.ConsumerOntology + "." + m.ReverseNavName
		}
		return nil, true, apperr.Conflict("AMBIGUOUS_FEDERATED_LINK",
			"reverse link %q on %s.%s matches multiple downstream ontologies (%s); qualify as <ontology>.<link>",
			nav, providerOnt, providerType, strings.Join(names, ", "))
	}
	return &matches[0], true, nil
}

// reverseCrossOntologyLinks resolves a single-object reverse cross-ontology navigation from an
// upstream exported object to authorized downstream objects holding a foreign key to it.
func (s *Service) reverseCrossOntologyLinks(
	ctx context.Context,
	c Caller,
	srcOnt *spec.CompiledOntology,
	srcView *ObjectView,
	srcType, nav string,
	limit int,
) (*Page, bool, error) {
	rl, matched, err := s.resolveReverseLink(ctx, c, srcOnt.APIName, srcType, nav)
	if err != nil {
		return nil, matched, err
	}
	if !matched || rl == nil {
		return nil, false, nil
	}
	empty := &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}
	if srcView == nil || strings.TrimSpace(srcView.PK) == "" {
		return empty, true, nil
	}
	if err := s.checkTargetBranchAccess(ctx, c, rl.ConsumerOntology); err != nil {
		return nil, true, err
	}
	targetCtx := s.crossOntologyTargetCtx(ctx, rl.ConsumerOntology)
	targetOnt, err := s.ontology(targetCtx, nil)
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	if err := s.checkOntologyCompass(targetCtx, c, targetOnt); err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	targetOT := targetOnt.ObjectTypes[rl.ConsumerObjectType]
	if targetOT == nil || targetOT.Properties[rl.FKProperty] == nil {
		return empty, true, nil
	}
	fkVal := typedPKForProperty(targetOT.Properties[rl.FKProperty], srcView.PK)
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	page, err := s.Search(targetCtx, c, rl.ConsumerObjectType, SearchRequest{
		Where:    &objstore.Where{Eq: &objstore.Cmp{Field: rl.FKProperty, Value: fkVal}},
		PageSize: limit,
	})
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	for i := range page.Data {
		page.Data[i].Ontology = rl.ConsumerOntology
	}
	return page, true, nil
}

func typedPKForProperty(p *spec.Property, pk string) any {
	if p == nil {
		return pk
	}
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		var n int64
		if _, err := fmt.Sscan(pk, &n); err == nil {
			return n
		}
	}
	return pk
}

// ---------- Forward & Reverse Cross-Ontology SearchAround (Single-Tx SQL + Virtual Fallback) ----------

type resolvedFedSearchAround struct {
	reverse    bool
	srcType    string
	tgtOntName string
	tgtType    string
	fkProp     string
	sa         *objstore.SearchAroundObjectSet
	outerWhere *objstore.Where
}

func (s *Service) detectCrossOntologySearchAround(
	ctx context.Context,
	c Caller,
	srcOnt *spec.CompiledOntology,
	expanded *objstore.ObjectSetDef,
) (*resolvedFedSearchAround, bool, error) {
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
	fromType := fromPlan.Target.Name

	// 1. Forward cross-ontology link declared on srcOnt.
	if nav, ok := srcOnt.Navigate(fromType, sa.Link); ok && nav != nil && nav.Link != nil {
		if !nav.Link.IsCrossOntology() || nav.Link.ForeignKey == nil {
			return nil, false, nil
		}
		return &resolvedFedSearchAround{
			reverse:    false,
			srcType:    fromType,
			tgtOntName: nav.TargetOntology,
			tgtType:    nav.Target,
			fkProp:     nav.Link.ForeignKey.Property,
			sa:         sa,
			outerWhere: outerWhere,
		}, true, nil
	}

	// 2. Reverse cross-ontology link registered in oms.ontology_import_ref.
	rl, matched, err := s.resolveReverseLink(ctx, c, srcOnt.APIName, fromType, sa.Link)
	if err != nil {
		return nil, matched, err
	}
	if !matched || rl == nil {
		return nil, false, nil
	}
	return &resolvedFedSearchAround{
		reverse:    true,
		srcType:    fromType,
		tgtOntName: rl.ConsumerOntology,
		tgtType:    rl.ConsumerObjectType,
		fkProp:     rl.FKProperty,
		sa:         sa,
		outerWhere: outerWhere,
	}, true, nil
}

// tryCrossOntologySearchAround intercepts an ObjectSetSearch whose top-level SearchAround
// (or Filter wrapping SearchAround) traverses a forward or reverse cross-ontology link.
// Materialized same-DB pairs execute in a single read-only PostgreSQL transaction with dual-side
// security trimming; virtual connector tables fall back to batched PK intersection (cap 5,000 -> 422).
func (s *Service) tryCrossOntologySearchAround(
	ctx context.Context,
	c Caller,
	srcOnt *spec.CompiledOntology,
	expanded *objstore.ObjectSetDef,
	req ObjectSetSearchRequest,
) (*Page, bool, error) {
	specSA, handled, err := s.detectCrossOntologySearchAround(ctx, c, srcOnt, expanded)
	if !handled || err != nil {
		return nil, handled, err
	}
	empty := &Page{Data: []ObjectView{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}

	if err := s.checkTargetBranchAccess(ctx, c, specSA.tgtOntName); err != nil {
		return nil, true, err
	}
	targetCtx := s.crossOntologyTargetCtx(ctx, specSA.tgtOntName)
	targetOnt, err := s.ontology(targetCtx, nil)
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	if err := s.checkOntologyCompass(targetCtx, c, targetOnt); err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	srcOT := srcOnt.ObjectTypes[specSA.srcType]
	tgtOT := targetOnt.ObjectTypes[specSA.tgtType]
	if srcOT == nil || tgtOT == nil {
		return empty, true, nil
	}
	if !authz.ObjectTypePermittedByMarkings(srcOT, c.Markings) || !authz.ObjectTypePermittedByMarkings(tgtOT, c.Markings) {
		return empty, true, nil
	}

	// Enforce target outerWhere + orderBy field permissions.
	var sortFields []string
	for _, ob := range req.OrderBy {
		sortFields = append(sortFields, ob.Field)
	}
	tgtFields, err := objstore.QueryFields(targetOnt, tgtOT.APIName, specSA.outerWhere, sortFields)
	if err != nil {
		return nil, true, queryErr(err)
	}
	// If reverse, the FK lives on tgtOT; enforce its clearance/markings/visibleToRelation too.
	if specSA.reverse {
		tgtFields = append(tgtFields, objstore.QueryField{Type: tgtOT.APIName, Field: specSA.fkProp})
	}
	targetCtx, _, _, err = s.attachFederatedContext(targetCtx, c, targetOnt)
	if err != nil {
		return nil, true, err
	}
	tgtExtraVis, err := s.checkFieldsWithScope(targetCtx, c, targetOnt, tgtFields)
	if err != nil {
		if specSA.reverse && isVisibilityDeniedOrMissing(err) {
			// Check whether the denial came purely from the hidden reverse FK property.
			if _, fkErr := s.checkFieldsWithScope(targetCtx, c, targetOnt, []objstore.QueryField{{Type: tgtOT.APIName, Field: specSA.fkProp}}); fkErr != nil {
				return empty, true, nil
			}
		}
		return nil, true, err
	}

	// Direct same-DB single-transaction SQL path when both sides are materialized.
	if fs, ok := s.Store.(FederatedSetStore); ok && !srcOT.IsVirtualTable() && !tgtOT.IsVirtualTable() {
		srcPlan, perr := objstore.InspectObjectSet(srcOnt, &specSA.sa.From, nil)
		if perr != nil {
			return nil, true, queryErr(perr)
		}
		srcFields := append([]objstore.QueryField(nil), srcPlan.Fields...)
		if !specSA.reverse {
			srcFields = append(srcFields, objstore.QueryField{Type: srcOT.APIName, Field: specSA.fkProp})
		}
		srcExtraVis, serr := s.checkFieldsWithScope(ctx, c, srcOnt, srcFields)
		if serr != nil {
			if !specSA.reverse && isVisibilityDeniedOrMissing(serr) {
				if _, fkErr := s.checkFieldsWithScope(ctx, c, srcOnt, []objstore.QueryField{{Type: srcOT.APIName, Field: specSA.fkProp}}); fkErr != nil {
					return empty, true, nil
				}
			}
			return nil, true, serr
		}
		srcVis, _, serr := s.resolveTypesVisMap(ctx, c, srcOnt, srcPlan.Types, srcExtraVis)
		if serr != nil {
			return nil, true, serr
		}
		tgtVis, _, terr := s.resolveTypesVisMapForWhere(targetCtx, c, targetOnt, []string{tgtOT.APIName}, specSA.outerWhere, tgtExtraVis)
		if terr != nil {
			return nil, true, terr
		}
		size := req.PageSize
		if size <= 0 {
			size = 100
		}
		if size > MaxPageSize {
			size = MaxPageSize
		}
		hash := objectSetHash(expanded, req.OrderBy)
		after, derr := s.pageTokens().decode(req.PageToken, srcOnt.Version, hash)
		if derr != nil {
			return nil, true, derr
		}
		objs, next, qerr := fs.FederatedSearchAround(targetCtx, objstore.FederatedSearchAroundQuery{
			SrcOnt:     srcOnt,
			SrcMainOnt: objstore.MainCompiledFromContext(ctx),
			SrcOverlay: objstore.ScenarioOverlayFromContext(ctx),
			SrcSet:     &specSA.sa.From,
			SrcType:    srcOT.APIName,
			SrcVis:     srcVis,
			TgtOnt:     targetOnt,
			TgtMainOnt: objstore.MainCompiledFromContext(targetCtx),
			TgtOverlay: objstore.ScenarioOverlayFromContext(targetCtx),
			TgtType:    tgtOT.APIName,
			TgtVis:     tgtVis,
			Reverse:    specSA.reverse,
			FKProperty: specSA.fkProp,
			OuterWhere: specSA.outerWhere,
			OrderBy:    req.OrderBy,
			After:      after,
			Limit:      size,
		})
		if qerr != nil {
			return nil, true, queryErr(qerr)
		}
		vs, verr := s.views(targetCtx, c, targetOnt, objs)
		if verr != nil {
			return nil, true, verr
		}
		for i := range vs {
			vs[i].Ontology = targetOnt.APIName
		}
		page := &Page{Data: vs, OntologyVersion: srcOnt.Version, Visibility: VisibilityPushdown}
		if next != nil {
			page.NextPageToken = s.pageTokens().encode(next, srcOnt.Version, hash)
		}
		return page, true, nil
	}

	// Fallback path: virtual external connector table (cap 5,000 -> 422 FEDERATION_VIRTUAL_LIMIT_EXCEEDED)
	// or non-SQL test stores.
	eitherVirtual := srcOT.IsVirtualTable() || tgtOT.IsVirtualTable()
	keyLimit := MaxScan
	if eitherVirtual {
		keyLimit = MaxFederatedVirtualKeys
	}
	seenKeys := map[string]bool{}
	var joinVals []any
	token := ""
	collected := 0
	for {
		srcPage, serr := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
			ObjectSet:       specSA.sa.From,
			PageSize:        MaxPageSize,
			PageToken:       token,
			OntologyVersion: req.OntologyVersion,
		})
		if serr != nil {
			if isVisibilityDeniedOrMissing(serr) {
				return empty, true, nil
			}
			return nil, true, serr
		}
		for _, row := range srcPage.Data {
			collected++
			if eitherVirtual && collected > keyLimit {
				return nil, true, apperr.New(http.StatusUnprocessableEntity, "FEDERATION_VIRTUAL_LIMIT_EXCEEDED",
					"cross-ontology virtual table federation exceeded %d keys; narrow the source filter", MaxFederatedVirtualKeys)
			}
			var keyStr string
			var keyVal any
			if !specSA.reverse {
				if slices.Contains(row.Redacted, specSA.fkProp) {
					continue
				}
				val := row.Properties[specSA.fkProp]
				if val == nil {
					continue
				}
				keyStr = strings.TrimSpace(objstore.PKString(val))
				keyVal = val
			} else {
				keyStr = strings.TrimSpace(row.PK)
				keyVal = typedPKForProperty(tgtOT.Properties[specSA.fkProp], keyStr)
			}
			if keyStr == "" || seenKeys[keyStr] {
				continue
			}
			seenKeys[keyStr] = true
			if eitherVirtual && len(joinVals) >= keyLimit {
				return nil, true, apperr.New(http.StatusUnprocessableEntity, "FEDERATION_VIRTUAL_LIMIT_EXCEEDED",
					"cross-ontology virtual table federation exceeded %d keys; narrow the source filter", MaxFederatedVirtualKeys)
			}
			joinVals = append(joinVals, keyVal)
		}
		if srcPage.NextPageToken == "" || len(srcPage.Data) == 0 {
			break
		}
		if !eitherVirtual && collected >= MaxScan {
			break
		}
		token = srcPage.NextPageToken
	}

	if len(joinVals) == 0 {
		return empty, true, nil
	}

	matchField := tgtOT.PrimaryKey
	if specSA.reverse {
		matchField = specSA.fkProp
	}
	inWhere := objstore.Where{In: &objstore.InCmp{Field: matchField, Values: joinVals}}
	var combinedWhere *objstore.Where
	if specSA.outerWhere != nil {
		combinedWhere = &objstore.Where{And: []objstore.Where{inWhere, *specSA.outerWhere}}
	} else {
		combinedWhere = &inWhere
	}
	targetSet := objstore.ObjectSetDef{
		Filter: &objstore.FilterObjectSet{
			From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: tgtOT.APIName}},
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
			return empty, true, nil
		}
		return nil, true, err
	}
	for i := range page.Data {
		page.Data[i].Ontology = targetOnt.APIName
	}
	return page, true, nil
}

// tryCrossOntologyObjectSetAggregate intercepts ObjectSetAggregate over a forward or reverse cross-ontology searchAround.
func (s *Service) tryCrossOntologyObjectSetAggregate(
	ctx context.Context,
	c Caller,
	srcOnt *spec.CompiledOntology,
	expanded *objstore.ObjectSetDef,
	req ObjectSetAggregateRequest,
) (*AggregateResult, bool, error) {
	specSA, handled, err := s.detectCrossOntologySearchAround(ctx, c, srcOnt, expanded)
	if !handled || err != nil {
		return nil, handled, err
	}
	empty := &AggregateResult{Groups: []objstore.AggRow{}, OntologyVersion: srcOnt.Version, Visibility: VisibilityPerObject}
	if err := s.checkTargetBranchAccess(ctx, c, specSA.tgtOntName); err != nil {
		return nil, true, err
	}
	targetCtx := s.crossOntologyTargetCtx(ctx, specSA.tgtOntName)
	targetOnt, err := s.ontology(targetCtx, nil)
	if err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	if err := s.checkOntologyCompass(targetCtx, c, targetOnt); err != nil {
		if isVisibilityDeniedOrMissing(err) {
			return empty, true, nil
		}
		return nil, true, err
	}
	srcOT := srcOnt.ObjectTypes[specSA.srcType]
	tgtOT := targetOnt.ObjectTypes[specSA.tgtType]
	if srcOT == nil || tgtOT == nil {
		return empty, true, nil
	}
	if !authz.ObjectTypePermittedByMarkings(srcOT, c.Markings) || !authz.ObjectTypePermittedByMarkings(tgtOT, c.Markings) {
		return empty, true, nil
	}
	extraFields := objstore.GroupFields(req.GroupBy, req.GroupByBuckets)
	for _, m := range req.Metrics {
		if m.Field != "" {
			extraFields = append(extraFields, m.Field)
		}
	}
	tgtFields, err := objstore.QueryFields(targetOnt, tgtOT.APIName, specSA.outerWhere, extraFields)
	if err != nil {
		return nil, true, queryErr(err)
	}
	if specSA.reverse {
		tgtFields = append(tgtFields, objstore.QueryField{Type: tgtOT.APIName, Field: specSA.fkProp})
	}
	targetCtx, _, _, err = s.attachFederatedContext(targetCtx, c, targetOnt)
	if err != nil {
		return nil, true, err
	}
	tgtExtraVis, err := s.checkFieldsWithScope(targetCtx, c, targetOnt, tgtFields)
	if err != nil {
		if specSA.reverse && isVisibilityDeniedOrMissing(err) {
			if _, fkErr := s.checkFieldsWithScope(targetCtx, c, targetOnt, []objstore.QueryField{{Type: tgtOT.APIName, Field: specSA.fkProp}}); fkErr != nil {
				return empty, true, nil
			}
		}
		return nil, true, err
	}

	fs, ok := s.Store.(FederatedSetStore)
	if !ok || srcOT.IsVirtualTable() || tgtOT.IsVirtualTable() {
		return nil, true, apperr.New(http.StatusUnprocessableEntity, "FEDERATION_VIRTUAL_LIMIT_EXCEEDED",
			"cross-ontology objectSet aggregate requires materialized tables")
	}
	srcPlan, perr := objstore.InspectObjectSet(srcOnt, &specSA.sa.From, nil)
	if perr != nil {
		return nil, true, queryErr(perr)
	}
	srcFields := append([]objstore.QueryField(nil), srcPlan.Fields...)
	if !specSA.reverse {
		srcFields = append(srcFields, objstore.QueryField{Type: srcOT.APIName, Field: specSA.fkProp})
	}
	srcExtraVis, serr := s.checkFieldsWithScope(ctx, c, srcOnt, srcFields)
	if serr != nil {
		if !specSA.reverse && isVisibilityDeniedOrMissing(serr) {
			if _, fkErr := s.checkFieldsWithScope(ctx, c, srcOnt, []objstore.QueryField{{Type: srcOT.APIName, Field: specSA.fkProp}}); fkErr != nil {
				return empty, true, nil
			}
		}
		return nil, true, serr
	}
	srcVis, _, serr := s.resolveTypesVisMap(ctx, c, srcOnt, srcPlan.Types, srcExtraVis)
	if serr != nil {
		return nil, true, serr
	}
	tgtVis, vis, terr := s.resolveTypesVisMapForWhere(targetCtx, c, targetOnt, []string{tgtOT.APIName}, specSA.outerWhere, tgtExtraVis)
	if terr != nil {
		return nil, true, terr
	}
	rows, truncated, qerr := fs.FederatedSearchAroundAggregate(targetCtx, objstore.FederatedSearchAroundAggQuery{
		FederatedSearchAroundQuery: objstore.FederatedSearchAroundQuery{
			SrcOnt:     srcOnt,
			SrcMainOnt: objstore.MainCompiledFromContext(ctx),
			SrcOverlay: objstore.ScenarioOverlayFromContext(ctx),
			SrcSet:     &specSA.sa.From,
			SrcType:    srcOT.APIName,
			SrcVis:     srcVis,
			TgtOnt:     targetOnt,
			TgtMainOnt: objstore.MainCompiledFromContext(targetCtx),
			TgtOverlay: objstore.ScenarioOverlayFromContext(targetCtx),
			TgtType:    tgtOT.APIName,
			TgtVis:     tgtVis,
			Reverse:    specSA.reverse,
			FKProperty: specSA.fkProp,
			OuterWhere: specSA.outerWhere,
			Limit:      req.Limit,
		},
		GroupBy:        req.GroupBy,
		GroupByBuckets: req.GroupByBuckets,
		Metrics:        req.Metrics,
	})
	if qerr != nil {
		return nil, true, queryErr(qerr)
	}
	if rows == nil {
		rows = []objstore.AggRow{}
	}
	return &AggregateResult{Groups: rows, Truncated: truncated, OntologyVersion: srcOnt.Version, Visibility: vis}, true, nil
}

// ---------- Cross-Ontology Polymorphic InterfaceSearch & InterfaceAggregate ----------

type fedIfaceMember struct {
	ontName string
	ont     *spec.CompiledOntology
	mainOnt *spec.CompiledOntology
	ctx     context.Context
	otName  string
	ot      *spec.ObjectType
	overlay *objstore.ScenarioOverlay
}

func (s *Service) discoverFederatedInterfaceMembers(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	iface string,
) (*spec.InterfaceType, []fedIfaceMember, bool, error) {
	it := ont.InterfaceTypes[iface]
	if it == nil {
		return nil, nil, false, apperr.New(http.StatusNotFound, "INTERFACE_TYPE_NOT_FOUND", "interface type %q not found", iface)
	}

	seen := map[string]bool{}
	var members []fedIfaceMember
	sawAnySchemaImpl := false

	addMember := func(ontName string, mOnt *spec.CompiledOntology, mCtx context.Context, otName string, ov *objstore.ScenarioOverlay) {
		key := ontName + "/" + otName
		if seen[key] {
			return
		}
		ot := mOnt.ObjectTypes[otName]
		if ot == nil {
			return
		}
		sawAnySchemaImpl = true
		if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
			return
		}
		seen[key] = true
		members = append(members, fedIfaceMember{
			ontName: ontName,
			ont:     mOnt,
			mainOnt: objstore.MainCompiledFromContext(mCtx),
			ctx:     mCtx,
			otName:  otName,
			ot:      ot,
			overlay: ov,
		})
	}

	// 1. Local implementing types in ont.
	for _, t := range implementingTypes(ont, iface) {
		addMember(ont.APIName, ont, ctx, t, objstore.ScenarioOverlayFromContext(ctx))
	}

	// Determine the canonical provider ontology & bare interface name.
	providerOnt := ont.APIName
	bareIface := iface
	if alias, rest, hasDot := strings.Cut(iface, "."); hasDot {
		for _, imp := range ont.Imports {
			if imp.Alias == alias {
				providerOnt = imp.Ontology
				bareIface = rest
				break
			}
		}
		// Include provider ontology's own local implementing types if caller can read providerOnt.
		if providerOnt != ont.APIName {
			if err := s.checkTargetBranchAccess(ctx, c, providerOnt); err != nil {
				return nil, nil, false, err
			}
			pctx := s.crossOntologyTargetCtx(ctx, providerOnt)
			if pOnt, perr := s.ontology(pctx, nil); perr == nil && pOnt != nil {
				if s.checkOntologyCompass(pctx, c, pOnt) == nil {
					for _, t := range implementingTypes(pOnt, bareIface) {
						addMember(providerOnt, pOnt, pctx, t, objstore.ScenarioOverlayFromContext(pctx))
					}
				} else {
					if len(implementingTypes(pOnt, bareIface)) > 0 {
						sawAnySchemaImpl = true
					}
				}
			}
		}
	}

	// 2. Discover same-organization downstream consumers implementing providerOnt's exported bareIface.
	allowDownstream := providerOnt != ont.APIName || (ont.Exports != nil && slices.Contains(ont.Exports.InterfaceTypes, bareIface))
	if allowDownstream {
		consumers, err := s.listDownstreamConsumers(ctx, c, providerOnt)
		if err != nil {
			return nil, nil, false, err
		}
		for _, cons := range consumers {
			if cons.ConsumerOntology == ont.APIName {
				continue
			}
			implTypes := cons.InterfaceImpls[bareIface]
			if len(implTypes) == 0 {
				continue
			}
			sawAnySchemaImpl = true
			if err := s.checkTargetBranchAccess(ctx, c, cons.ConsumerOntology); err != nil {
				return nil, nil, false, err
			}
			cctx := s.crossOntologyTargetCtx(ctx, cons.ConsumerOntology)
			consOnt, cerr := s.ontology(cctx, nil)
			if cerr != nil || consOnt == nil {
				continue
			}
			if s.checkOntologyCompass(cctx, c, consOnt) != nil {
				continue
			}
			qname := cons.Alias + "." + bareIface
			for _, t := range implementingTypes(consOnt, qname) {
				addMember(cons.ConsumerOntology, consOnt, cctx, t, objstore.ScenarioOverlayFromContext(cctx))
			}
		}
	}

	sort.Slice(members, func(i, j int) bool {
		if members[i].ontName != members[j].ontName {
			return members[i].ontName < members[j].ontName
		}
		return members[i].otName < members[j].otName
	})
	return it, members, sawAnySchemaImpl, nil
}

func (s *Service) federatedInterfaceSearch(ctx context.Context, c Caller, ont *spec.CompiledOntology, iface string, req SearchRequest) (*Page, error) {
	it, members, sawAny, err := s.discoverFederatedInterfaceMembers(ctx, c, ont, iface)
	if err != nil {
		return nil, err
	}
	if !sawAny {
		return nil, apperr.New(http.StatusUnprocessableEntity, "INTERFACE_NOT_IMPLEMENTED",
			"interface %q has no implementing object type across local or federated ontologies", iface)
	}
	if err := checkInterfaceWhere(ont, it, req.Where, req.OrderBy); err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityScatter}, nil
	}

	var sortFields []string
	for _, ob := range req.OrderBy {
		sortFields = append(sortFields, ob.Field)
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}

	hasVirtual := false
	for _, mem := range members {
		if mem.ot.IsVirtualTable() {
			hasVirtual = true
			break
		}
	}

	// Single-transaction cross-ontology UNION ALL SQL when all participating types are materialized.
	if fs, ok := s.Store.(FederatedSetStore); ok && !hasVirtual {
		sqlMembers := make([]objstore.FederatedInterfaceMember, 0, len(members))
		memberByKey := make(map[string]fedIfaceMember, len(members))
		for _, mem := range members {
			mctx, _, _, ferr := s.attachFederatedContext(mem.ctx, c, mem.ont)
			if ferr != nil {
				return nil, ferr
			}
			mem.ctx = mctx
			extraVis, cerr := s.checkFieldsWithScope(mctx, c, mem.ont, interfaceQueryFields(mem.ont, []string{mem.otName}, req.Where, sortFields))
			if cerr != nil {
				return nil, cerr
			}
			visMap, _, verr := s.resolveTypesVisMapForWhere(mctx, c, mem.ont, []string{mem.otName}, req.Where, extraVis)
			if verr != nil {
				return nil, verr
			}
			sqlMembers = append(sqlMembers, objstore.FederatedInterfaceMember{
				OntologyName: mem.ontName,
				Ontology:     mem.ont,
				MainOntology: mem.mainOnt,
				ObjectType:   mem.otName,
				Overlay:      mem.overlay,
				Vis:          visMap,
			})
			memberByKey[mem.ontName+"/"+mem.otName] = mem
		}

		hash := queryHash("@fed:"+iface, req)
		after, terr := s.pageTokens().decode(req.PageToken, ont.Version, hash)
		if terr != nil {
			return nil, terr
		}
		fobjs, next, qerr := fs.FederatedInterfaceSearch(ctx, objstore.FederatedInterfaceSearchQuery{
			Interface: it,
			Members:   sqlMembers,
			Where:     req.Where,
			OrderBy:   req.OrderBy,
			After:     after,
			Limit:     size,
		})
		if qerr != nil {
			return nil, queryErr(qerr)
		}
		// Hydrate views per owning ontology while preserving global sort order.
		grouped := map[string][]*objstore.Object{}
		for _, fo := range fobjs {
			key := fo.Ontology + "/" + fo.Object.Ref.Type
			grouped[key] = append(grouped[key], fo.Object)
		}
		viewByRef := map[string]ObjectView{}
		for key, list := range grouped {
			mem := memberByKey[key]
			vs, verr := s.views(mem.ctx, c, mem.ont, list)
			if verr != nil {
				return nil, verr
			}
			for _, v := range vs {
				v.Ontology = mem.ontName
				viewByRef[key+"/"+v.PK] = v
			}
		}
		ordered := make([]ObjectView, 0, len(fobjs))
		for _, fo := range fobjs {
			if v, ok := viewByRef[fo.Ontology+"/"+fo.Object.Ref.Type+"/"+fo.Object.Ref.PK]; ok {
				ordered = append(ordered, v)
			}
		}
		page := &Page{Data: ordered, OntologyVersion: ont.Version, Visibility: VisibilityScatter}
		if next != nil {
			page.NextPageToken = s.pageTokens().encode(next, ont.Version, hash)
		}
		return page, nil
	}

	// Virtual table safe fallback (cap 5,000 -> 422 FEDERATION_VIRTUAL_LIMIT_EXCEEDED) or non-SQL test stores.
	tok, err := decodeScatterToken(req.PageToken)
	if err != nil {
		return nil, err
	}
	if tok.Idx >= len(members) {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "pageToken no longer matches this interface's implementing types")
	}
	page := &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityScatter}
	idx, inner := tok.Idx, tok.Inner
	virtualCount := 0
	for idx < len(members) && len(page.Data) < size {
		mem := members[idx]
		innerReq := req
		innerReq.IncludeFederated = false
		innerReq.PageToken = inner
		innerReq.PageSize = size - len(page.Data)
		if mem.ot.IsVirtualTable() {
			// Probe cap when scanning virtual tables across ontologies.
			if innerReq.PageSize > MaxFederatedVirtualKeys-virtualCount {
				innerReq.PageSize = MaxFederatedVirtualKeys - virtualCount
			}
		}
		typePage, serr := s.Search(mem.ctx, c, mem.otName, innerReq)
		if serr != nil {
			return nil, serr
		}
		if mem.ot.IsVirtualTable() {
			virtualCount += len(typePage.Data)
			if virtualCount > MaxFederatedVirtualKeys || (virtualCount == MaxFederatedVirtualKeys && typePage.NextPageToken != "") {
				return nil, apperr.New(http.StatusUnprocessableEntity, "FEDERATION_VIRTUAL_LIMIT_EXCEEDED",
					"cross-ontology virtual table interface search exceeded %d rows; narrow the filter", MaxFederatedVirtualKeys)
			}
		}
		for i := range typePage.Data {
			typePage.Data[i].Ontology = mem.ontName
		}
		page.Data = append(page.Data, typePage.Data...)
		if typePage.ScanLimited {
			page.ScanLimited = true
		}
		if typePage.NextPageToken != "" {
			page.NextPageToken = encodeScatterToken(idx, typePage.NextPageToken)
			return page, nil
		}
		idx++
		inner = ""
	}
	if idx < len(members) {
		page.NextPageToken = encodeScatterToken(idx, "")
	}
	return page, nil
}

func (s *Service) federatedInterfaceAggregate(ctx context.Context, c Caller, ont *spec.CompiledOntology, iface string, req AggregateRequest) (*AggregateResult, error) {
	it, members, sawAny, err := s.discoverFederatedInterfaceMembers(ctx, c, ont, iface)
	if err != nil {
		return nil, err
	}
	if !sawAny {
		return nil, apperr.New(http.StatusUnprocessableEntity, "INTERFACE_NOT_IMPLEMENTED",
			"interface %q has no implementing object type across local or federated ontologies", iface)
	}
	if err := checkInterfaceWhere(ont, it, req.Where, nil); err != nil {
		return nil, err
	}
	var extraFields []string
	for _, g := range objstore.GroupFields(req.GroupBy, req.GroupByBuckets) {
		if _, ok := it.Properties[g]; !ok {
			return nil, apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
				"%q is not a property of interface %q; interface aggregations can only group on the interface's own properties", g, it.APIName)
		}
		extraFields = append(extraFields, g)
	}
	for _, m := range req.Metrics {
		if m.Field != "" {
			if _, ok := it.Properties[m.Field]; !ok {
				return nil, apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
					"%q is not a property of interface %q", m.Field, it.APIName)
			}
			extraFields = append(extraFields, m.Field)
		}
	}
	if len(members) == 0 {
		return &AggregateResult{Groups: []objstore.AggRow{}, OntologyVersion: ont.Version, Visibility: VisibilityScatter}, nil
	}

	hasVirtual := false
	for _, mem := range members {
		if mem.ot.IsVirtualTable() {
			hasVirtual = true
			break
		}
	}

	// Single-pass cross-ontology UNION ALL SQL aggregation when all members are materialized.
	if fs, ok := s.Store.(FederatedSetStore); ok && !hasVirtual {
		sqlMembers := make([]objstore.FederatedInterfaceMember, 0, len(members))
		for _, mem := range members {
			mctx, _, _, ferr := s.attachFederatedContext(mem.ctx, c, mem.ont)
			if ferr != nil {
				return nil, ferr
			}
			extraVis, cerr := s.checkFieldsWithScope(mctx, c, mem.ont, interfaceQueryFields(mem.ont, []string{mem.otName}, req.Where, extraFields))
			if cerr != nil {
				return nil, cerr
			}
			visMap, _, verr := s.resolveTypesVisMapForWhere(mctx, c, mem.ont, []string{mem.otName}, req.Where, extraVis)
			if verr != nil {
				return nil, verr
			}
			sqlMembers = append(sqlMembers, objstore.FederatedInterfaceMember{
				OntologyName: mem.ontName,
				Ontology:     mem.ont,
				MainOntology: mem.mainOnt,
				ObjectType:   mem.otName,
				Overlay:      mem.overlay,
				Vis:          visMap,
			})
		}
		rows, truncated, qerr := fs.FederatedInterfaceAggregate(ctx, objstore.FederatedInterfaceAggQuery{
			Interface:      it,
			Members:        sqlMembers,
			Where:          req.Where,
			GroupBy:        req.GroupBy,
			GroupByBuckets: req.GroupByBuckets,
			Metrics:        req.Metrics,
			Limit:          req.Limit,
		})
		if qerr != nil {
			return nil, queryErr(qerr)
		}
		if rows == nil {
			rows = []objstore.AggRow{}
		}
		return &AggregateResult{Groups: rows, Truncated: truncated, OntologyVersion: ont.Version, Visibility: VisibilityScatter}, nil
	}

	// Fallback merger for virtual tables or non-SQL test stores with true weighted avg (sum / count)
	// and virtual table cap (5,000 -> 422 FEDERATION_VIRTUAL_LIMIT_EXCEEDED).
	type groupBucket struct {
		group  map[string]any
		merged map[string]any
		avgSum map[string]float64
		avgCnt map[string]float64
		hasMin map[string]bool
		hasMax map[string]bool
		sawAvg map[string]bool
	}
	var bucketOrder []string
	buckets := map[string]*groupBucket{}
	truncated := false

	// Build internal metric list augmenting each `avg` with exact `__sum_<name>` and `__cnt_<name>`
	// plus `__row_count` when scanning virtual tables so we enforce MaxFederatedVirtualKeys cleanly.
	innerMetrics := append([]objstore.Metric(nil), req.Metrics...)
	avgMeta := map[string]struct{ sumKey, cntKey string }{}
	for _, m := range req.Metrics {
		if strings.EqualFold(m.Op, "avg") && m.Field != "" {
			mn := objstore.MetricName(m)
			sk := "__fed_sum_" + mn
			ck := "__fed_cnt_" + mn
			avgMeta[mn] = struct{ sumKey, cntKey string }{sk, ck}
			innerMetrics = append(innerMetrics,
				objstore.Metric{Op: "sum", Field: m.Field, Name: sk},
				objstore.Metric{Op: "count", Field: m.Field, Name: ck},
			)
		}
	}
	if hasVirtual {
		innerMetrics = append(innerMetrics, objstore.Metric{Op: "count", Name: "__fed_virtual_rows"})
	}

	virtualRowsTotal := 0.0
	for _, mem := range members {
		innerReq := req
		innerReq.IncludeFederated = false
		innerReq.Metrics = innerMetrics
		res, aerr := s.Aggregate(mem.ctx, c, mem.otName, innerReq)
		if aerr != nil {
			return nil, aerr
		}
		truncated = truncated || res.Truncated
		for _, gr := range res.Groups {
			if mem.ot.IsVirtualTable() {
				if rc, ok := toFloat64(gr.Metrics["__fed_virtual_rows"]); ok {
					virtualRowsTotal += rc
					if virtualRowsTotal > MaxFederatedVirtualKeys {
						return nil, apperr.New(http.StatusUnprocessableEntity, "FEDERATION_VIRTUAL_LIMIT_EXCEEDED",
							"cross-ontology virtual table interface aggregation exceeded %d rows; narrow the filter", MaxFederatedVirtualKeys)
					}
				}
			}
			keyBytes, _ := json.Marshal(gr.Group)
			k := string(keyBytes)
			b, exists := buckets[k]
			if !exists {
				b = &groupBucket{
					group:  gr.Group,
					merged: map[string]any{},
					avgSum: map[string]float64{},
					avgCnt: map[string]float64{},
					hasMin: map[string]bool{},
					hasMax: map[string]bool{},
					sawAvg: map[string]bool{},
				}
				buckets[k] = b
				bucketOrder = append(bucketOrder, k)
			}
			for _, m := range req.Metrics {
				name := objstore.MetricName(m)
				v, present := gr.Metrics[name]
				if !present || v == nil {
					continue
				}
				f, _ := toFloat64(v)
				switch strings.ToLower(m.Op) {
				case "count", "sum":
					b.merged[name] = addFloat(b.merged[name], f)
				case "min":
					if !b.hasMin[name] {
						b.merged[name] = f
						b.hasMin[name] = true
					} else {
						b.merged[name] = minFloat(b.merged[name], f)
					}
				case "max":
					if !b.hasMax[name] {
						b.merged[name] = f
						b.hasMax[name] = true
					} else {
						b.merged[name] = maxFloat(b.merged[name], f)
					}
				case "avg":
					b.sawAvg[name] = true
					meta := avgMeta[name]
					sf, _ := toFloat64(gr.Metrics[meta.sumKey])
					cf, _ := toFloat64(gr.Metrics[meta.cntKey])
					b.avgSum[name] += sf
					b.avgCnt[name] += cf
				default:
					b.merged[name] = v
				}
			}
		}
	}

	sort.Strings(bucketOrder)
	groups := make([]objstore.AggRow, 0, len(bucketOrder))
	for _, k := range bucketOrder {
		b := buckets[k]
		for name := range b.sawAvg {
			if b.avgCnt[name] > 0 {
				b.merged[name] = b.avgSum[name] / b.avgCnt[name]
			}
		}
		groups = append(groups, objstore.AggRow{Group: b.group, Metrics: b.merged})
	}
	if len(groups) == 0 && len(req.GroupBy) == 0 && len(req.GroupByBuckets) == 0 {
		groups = []objstore.AggRow{{Metrics: map[string]any{}}}
	}
	return &AggregateResult{Groups: groups, Truncated: truncated, OntologyVersion: ont.Version, Visibility: VisibilityScatter}, nil
}
