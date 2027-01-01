package objstore

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type fedOntsCtxKey struct{}
type fedMainOntsCtxKey struct{}
type fedOverlaysCtxKey struct{}

// WithFederatedOntologies attaches live same-organization compiled ontologies onto ctx so
// SQL builders can compile direct cross-ontology derived joins and federated queries inside
// a single read-only PostgreSQL transaction.
func WithFederatedOntologies(ctx context.Context, onts map[string]*spec.CompiledOntology) context.Context {
	if len(onts) == 0 {
		return ctx
	}
	cp := maps.Clone(onts)
	return context.WithValue(ctx, fedOntsCtxKey{}, cp)
}

// FederatedOntologiesFromContext returns any federated compiled ontologies attached to ctx.
func FederatedOntologiesFromContext(ctx context.Context) map[string]*spec.CompiledOntology {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(fedOntsCtxKey{}).(map[string]*spec.CompiledOntology)
	return v
}

// WithFederatedMainOntologies attaches active main-branch schemas for federated ontologies
// when X-Onto-Target-Branch targets draft branches requiring zero-DDL branch projection.
func WithFederatedMainOntologies(ctx context.Context, onts map[string]*spec.CompiledOntology) context.Context {
	if len(onts) == 0 {
		return ctx
	}
	cp := maps.Clone(onts)
	return context.WithValue(ctx, fedMainOntsCtxKey{}, cp)
}

// FederatedMainOntologiesFromContext returns active main-branch schemas for federated ontologies.
func FederatedMainOntologiesFromContext(ctx context.Context) map[string]*spec.CompiledOntology {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(fedMainOntsCtxKey{}).(map[string]*spec.CompiledOntology)
	return v
}

// WithFederatedScenarioOverlays attaches linked cross-ontology child scenario overlays onto ctx
// so cross-ontology derived joins and federated reads fuse target-side simulated edits inside SQL.
func WithFederatedScenarioOverlays(ctx context.Context, overlays map[string]*ScenarioOverlay) context.Context {
	if len(overlays) == 0 {
		return ctx
	}
	cp := maps.Clone(overlays)
	return context.WithValue(ctx, fedOverlaysCtxKey{}, cp)
}

// FederatedScenarioOverlaysFromContext returns linked cross-ontology child scenario overlays on ctx.
func FederatedScenarioOverlaysFromContext(ctx context.Context) map[string]*ScenarioOverlay {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(fedOverlaysCtxKey{}).(map[string]*ScenarioOverlay)
	return v
}

// FederatedVisKey builds the canonical VisMap key for an ObjectType in another ontology.
func FederatedVisKey(ontName, objType string) string {
	return ontName + "." + objType
}

func (m *tableMeta) effectiveVisKey() string {
	if m.visKey != "" {
		return m.visKey
	}
	return m.ot.APIName
}

func (m *tableMeta) effectiveOnt(fallback *spec.CompiledOntology) *spec.CompiledOntology {
	if m.ont != nil {
		return m.ont
	}
	return fallback
}

func metaForOntology(ont *spec.CompiledOntology, ontName, typ string, visKey string, ov *ScenarioOverlay) (*tableMeta, error) {
	if ont == nil {
		return nil, fmt.Errorf("%w: ontology %q not loaded", ErrUnknownType, ontName)
	}
	m, err := meta(ont, typ)
	if err != nil {
		return nil, err
	}
	m.ont = ont
	m.ontName = ontName
	m.visKey = visKey
	m.overlay = ov
	return m, nil
}

func metaFromImported(imp *spec.ImportedObjectType) (*tableMeta, error) {
	if imp == nil {
		return nil, fmt.Errorf("%w: missing imported object type snapshot", ErrUnknownType)
	}
	tbl := imp.TableName
	if tbl == "" {
		tbl = spec.ObjectTableName(imp.Ontology, imp.APIName)
	}
	ot := &spec.ObjectType{
		APIName:       imp.APIName,
		DisplayName:   imp.DisplayName,
		PrimaryKey:    imp.PrimaryKey,
		TitleProperty: imp.TitleProperty,
		TableName:     tbl,
		Markings:      append([]string(nil), imp.Markings...),
		TenantScope:   imp.TenantScope,
		Properties:    imp.Properties,
		PropertyOrder: imp.PropertyOrder,
	}
	if imp.IsVirtualTable {
		ot.Datasource = &spec.Datasource{Mode: spec.DatasourceModeVirtual}
	}
	cols, err := storedColumns(ot)
	if err != nil {
		return nil, err
	}
	m := &tableMeta{
		ot:      ot,
		ontName: imp.Ontology,
		visKey:  FederatedVisKey(imp.Ontology, imp.APIName),
		ident:   tableIdent(tbl),
		cols:    cols,
		byProp:  make(map[string]column, len(cols)),
	}
	for _, c := range cols {
		m.byProp[c.prop.APIName] = c
	}
	return m, nil
}

func (b *builder) resolveFederatedMeta(targetOnt, targetType string) (*tableMeta, error) {
	if upOnt := b.fedOnts[targetOnt]; upOnt != nil {
		return metaForOntology(upOnt, targetOnt, targetType, FederatedVisKey(targetOnt, targetType), b.fedOverlays[targetOnt])
	}
	if b.ont != nil && b.ont.ImportedObjectTypes != nil {
		if imp := b.ont.ImportedObjectTypes[targetOnt+"."+targetType]; imp != nil {
			m, err := metaFromImported(imp)
			if err != nil {
				return nil, err
			}
			m.overlay = b.fedOverlays[targetOnt]
			return m, nil
		}
	}
	return nil, fmt.Errorf("%w: federated object type %s.%s not available", ErrUnknownType, targetOnt, targetType)
}

// relationFromForMeta builds the FROM relation SQL for a tableMeta belonging to a federated ontology
// (applying that ontology's own branch projection and optional overlay, never leaking another ontology's overlay).
func (b *builder) relationFromForMeta(m *tableMeta) (string, error) {
	if m.ot.IsVirtualTable() {
		return "", fmt.Errorf("%w: %s.%s is a virtual table", ErrUnsupported, m.ontName, m.ot.APIName)
	}
	origOnt := b.ont
	origMain := b.mainOnt
	origOv := b.overlay
	if m.ont != nil {
		b.ont = m.ont
	}
	if m.ontName != "" && m.ontName != origOnt.APIName {
		b.mainOnt = b.fedMainOnts[m.ontName]
		b.overlay = m.overlay
	} else if m.overlay != nil {
		b.overlay = m.overlay
	}
	defer func() {
		b.ont = origOnt
		b.mainOnt = origMain
		b.overlay = origOv
	}()
	if !m.ot.IsVirtual() {
		if b.overlay != nil && len(b.overlay.Objects[m.ot.APIName]) > 0 {
			return b.overlayRelationSQL(m)
		}
		if b.needsBranchProjection(m) {
			mainOT, materialized := b.mainObjectType(m.ot)
			if !materialized {
				return b.emptyObjectRelationSQL(m)
			}
			return b.projectedBaseRelationSQL(m, mainOT)
		}
		return m.ident, nil
	}
	if m.ot.Virtual.Kind == spec.VirtualActionLog {
		orgID := b.orgID
		if orgID == "" {
			orgID = tenant.DefaultOrgID
		}
		orgArg := b.raw(orgID, "::text")
		ontArg := b.raw(m.ontName, "::text")
		actArg := b.raw(m.ot.Virtual.ActionType, "::text")
		r := b.alias()
		return fmt.Sprintf(`(SELECT %[1]s.org_id AS "_org_id", %[1]s.action_rid AS "_pk", %[1]s.action_rid AS "_rid", 1::bigint AS "_version", '{}'::text[] AS "_markings", '{}'::jsonb AS "_edited_props", false AS "_deleted", `+
			`%[1]s.action_rid AS "action_rid", %[1]s.action_type AS "action_type", %[1]s.actor_id AS "actor_id", %[1]s.actor_kind AS "actor_kind", `+
			`%[1]s.on_behalf_of AS "on_behalf_of", %[1]s.status AS "status", %[1]s.ontology_ver AS "ontology_version", `+
			`%[1]s.created_at AS "created_at", %[1]s.committed_at AS "committed_at", %[1]s.parameters AS "parameters" `+
			`FROM edits.action_run %[1]s WHERE %[1]s.org_id = %[2]s AND %[1]s.ontology = %[3]s AND %[1]s.action_type = %[4]s)`,
			ident(r), orgArg, ontArg, actArg), nil
	}
	return "", fmt.Errorf("%w: unsupported virtual object kind %q", ErrUnknownType, m.ot.Virtual.Kind)
}

// ---------- Direct Same-DB Cross-Ontology SearchAround (Forward & Reverse) ----------

// FederatedSearchAroundQuery compiles a single-transaction cross-ontology searchAround over two
// materialized ontologies in the same PostgreSQL database with dual-side visibility, RestrictedView,
// CBAC Markings, and cell-level maskingPolicy intersection.
type FederatedSearchAroundQuery struct {
	SrcOnt     *spec.CompiledOntology
	SrcMainOnt *spec.CompiledOntology
	SrcOverlay *ScenarioOverlay
	SrcSet     *ObjectSetDef
	SrcType    string
	SrcVis     VisMap

	TgtOnt     *spec.CompiledOntology
	TgtMainOnt *spec.CompiledOntology
	TgtOverlay *ScenarioOverlay
	TgtType    string
	TgtVis     VisMap

	// Reverse is false for downstream -> upstream (FK on SrcType) and true for upstream -> downstream (FK on TgtType).
	Reverse    bool
	FKProperty string

	OuterWhere *Where
	OrderBy    []OrderBy
	After      *Position
	Limit      int
}

// FederatedSearchAroundAggQuery aggregates the target objects reached by a cross-ontology searchAround
// inside a single read-only PostgreSQL transaction.
type FederatedSearchAroundAggQuery struct {
	FederatedSearchAroundQuery
	GroupBy        []string
	GroupByBuckets []GroupBucket
	Metrics        []Metric
}

// buildFederatedSearchAroundWhere compiles the correlated EXISTS predicate matching target alias tgtAlias
// against visible source objects in q.SrcOnt.
func buildFederatedSearchAroundExists(b *builder, q FederatedSearchAroundQuery, tgtMeta *tableMeta, tgtAlias string) (string, error) {
	// Save target-side builder context and compile SrcSet under q.SrcOnt.
	origOnt := b.ont
	origMain := b.mainOnt
	origVis := b.vis
	origOv := b.overlay
	b.ont = q.SrcOnt
	b.mainOnt = q.SrcMainOnt
	b.vis = q.SrcVis
	b.overlay = q.SrcOverlay

	srcSQL, srcTarget, err := compileSetKeysSQL(b, q.SrcSet, 0, func(string) {})
	if err != nil {
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
		return "", err
	}
	if srcTarget.Kind != SetTargetObject || srcTarget.Name != q.SrcType {
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
		return "", fmt.Errorf("%w: federated searchAround source expected %s, got %s(%s)", ErrInvalidQuery, q.SrcType, srcTarget.Kind, srcTarget.Name)
	}
	srcMeta, err := meta(q.SrcOnt, q.SrcType)
	if err != nil {
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
		return "", err
	}
	srcRel, err := b.relationFrom(srcMeta)
	if err != nil {
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
		return "", err
	}
	setAlias := b.alias()
	srcAlias := b.alias()
	srcAcc, err := b.accessCond(srcMeta, srcAlias)
	if err != nil {
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
		return "", err
	}

	var joinCond string
	if !q.Reverse {
		// Forward: FK is on srcMeta (downstream), points to tgtAlias._pk (upstream).
		fc, ok := srcMeta.byProp[q.FKProperty]
		if !ok {
			b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
			return "", fmt.Errorf("%w: foreign key %s.%s is not stored", ErrInvalidQuery, q.SrcType, q.FKProperty)
		}
		fkExpr, merr := b.maskedColSQL(srcMeta, srcAlias, fc.prop, ident(srcAlias, fc.name))
		if merr != nil {
			b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
			return "", merr
		}
		joinCond = fmt.Sprintf("(%s)::text = %s", fkExpr, ident(tgtAlias, "_pk"))
	} else {
		// Reverse: FK is on tgtMeta (downstream), points to srcAlias._pk (upstream).
		// Switch temporarily back to target context to compile tgtMeta's maskedColSQL cleanly.
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
		fc, ok := tgtMeta.byProp[q.FKProperty]
		if !ok {
			return "", fmt.Errorf("%w: foreign key %s.%s is not stored", ErrInvalidQuery, q.TgtType, q.FKProperty)
		}
		fkExpr, merr := b.maskedColSQL(tgtMeta, tgtAlias, fc.prop, ident(tgtAlias, fc.name))
		if merr != nil {
			return "", merr
		}
		joinCond = fmt.Sprintf("(%s)::text = %s", fkExpr, ident(srcAlias, "_pk"))
		b.ont, b.mainOnt, b.vis, b.overlay = q.SrcOnt, q.SrcMainOnt, q.SrcVis, q.SrcOverlay
	}

	srcTypeArg := b.raw(q.SrcType, "::text")
	b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv

	existsSQL := fmt.Sprintf(
		`EXISTS (SELECT 1 FROM %s %s JOIN %s %s ON %s = %s."_pk" WHERE %s."_type" = %s AND NOT %s AND (%s) AND %s)`,
		srcSQL, ident(setAlias),
		srcRel, ident(srcAlias),
		ident(srcAlias, "_pk"), ident(setAlias),
		ident(setAlias), srcTypeArg,
		ident(srcAlias, "_deleted"),
		srcAcc,
		joinCond,
	)
	return existsSQL, nil
}

// CompileFederatedSearchAroundSQL compiles the single-transaction SQL for cross-ontology searchAround.
func CompileFederatedSearchAroundSQL(ctx context.Context, q FederatedSearchAroundQuery) (string, []any, int, error) {
	limit := searchLimit(q.Limit)
	sql, args, err := compileFederatedSearchAroundSQL(ctx, q, q.After.Ranges(false, nil)[0], limit+1)
	return sql, args, limit, err
}

func compileFederatedSearchAroundSQL(ctx context.Context, q FederatedSearchAroundQuery, r KeyRange, rows int) (string, []any, error) {
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return "", nil, err
	}
	tctx := WithMainCompiled(ctx, q.TgtMainOnt)
	b := newBuilder(tctx, q.TgtOnt, q.TgtVis)
	b.overlay = q.TgtOverlay // only apply target ontology's own linked cross-ontology scenario overlay (nil when unlinked)
	tgtMeta, err := meta(q.TgtOnt, q.TgtType)
	if err != nil {
		return "", nil, err
	}
	tgtRel, err := b.relationFrom(tgtMeta)
	if err != nil {
		return "", nil, err
	}
	tgtAlias := b.alias()
	tgtAcc, err := b.accessCond(tgtMeta, tgtAlias)
	if err != nil {
		return "", nil, err
	}
	outerCond, err := b.cond(tgtMeta, tgtAlias, q.OuterWhere, 0)
	if err != nil {
		return "", nil, err
	}
	existsCond, err := buildFederatedSearchAroundExists(b, q, tgtMeta, tgtAlias)
	if err != nil {
		return "", nil, err
	}
	keys, err := b.sortKeys(tgtMeta, tgtAlias, q.OrderBy)
	if err != nil {
		return "", nil, err
	}
	typArg := b.raw(q.TgtType, "::text")
	pk := ident(tgtAlias, "_pk")
	conds := []string{
		"NOT " + ident(tgtAlias, "_deleted"),
		"(" + tgtAcc + ")",
		"(" + outerCond + ")",
		existsCond,
		b.rangeCond(keys, "", pk, q.After, r),
	}
	sql := fmt.Sprintf(`SELECT %s AS "_type", %s%s FROM %s %s%s WHERE %s ORDER BY %s LIMIT %d`,
		typArg, pk, keyTexts(keys), tgtRel, ident(tgtAlias), b.linkedJoinsSQL(),
		strings.Join(conds, " AND "), orderSQL(keys, "", pk), rows)
	return sql, b.args, nil
}

// FederatedSearchAround executes a single-transaction cross-ontology searchAround (forward or reverse)
// and hydrates target objects in q.TgtOnt.
func (s *Store) FederatedSearchAround(ctx context.Context, q FederatedSearchAroundQuery) ([]*Object, *Position, error) {
	limit := searchLimit(q.Limit)
	var refs []ObjectRef
	var last *Position
	err := s.withQueryDB(ctx, func(db DB) error {
		var err error
		if q.SrcVis, err = visByKeys(ctx, db, q.SrcOnt, q.SrcVis); err != nil {
			return err
		}
		if q.TgtVis, err = visByKeys(ctx, db, q.TgtOnt, q.TgtVis); err != nil {
			return err
		}
		for _, r := range q.After.Ranges(false, nil) {
			sql, args, err := compileFederatedSearchAroundSQL(ctx, q, r, limit+1-len(refs))
			if err != nil {
				return err
			}
			rows, err := db.Query(ctx, sql, args...)
			if err != nil {
				return err
			}
			var ref ObjectRef
			values := make([]*string, len(q.OrderBy))
			dest := []any{&ref.Type, &ref.PK}
			for i := range values {
				dest = append(dest, &values[i])
			}
			if _, err := pgx.ForEachRow(rows, dest, func() error {
				if refs = append(refs, ref); len(refs) == limit {
					last = &Position{Keys: slices.Clone(values), Type: ref.Type, PK: ref.PK}
				}
				return nil
			}); err != nil {
				return err
			}
			if len(refs) > limit {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("federated searchAround: %w", err)
	}
	if len(refs) > limit {
		refs = refs[:limit]
	} else {
		last = nil
	}
	tctx := WithScenarioOverlay(WithMainCompiled(ctx, q.TgtMainOnt), q.TgtOverlay)
	objs, err := s.hydrate(tctx, q.TgtOnt, refs, q.TgtVis)
	return objs, last, err
}

// FederatedSearchAroundAggregate executes a single-transaction aggregation over targets reached
// by a cross-ontology searchAround (forward or reverse).
func (s *Store) FederatedSearchAroundAggregate(ctx context.Context, q FederatedSearchAroundAggQuery) ([]AggRow, bool, error) {
	res, more, err := s.aggregate(ctx, func(db DB) (string, []any, []groupCol, []metricCol, int, error) {
		var err error
		if q.SrcVis, err = visByKeys(ctx, db, q.SrcOnt, q.SrcVis); err != nil {
			return "", nil, nil, nil, 0, err
		}
		if q.TgtVis, err = visByKeys(ctx, db, q.TgtOnt, q.TgtVis); err != nil {
			return "", nil, nil, nil, 0, err
		}
		limit := q.Limit
		if limit <= 0 {
			if hasGeohashBucket(q.GroupByBuckets) {
				limit = MaxGeohashBuckets
			} else {
				limit = DefaultAggLimit
			}
		}
		if limit > MaxAggLimit {
			limit = MaxAggLimit
		}
		tctx := WithMainCompiled(ctx, q.TgtMainOnt)
		b := newBuilder(tctx, q.TgtOnt, q.TgtVis)
		b.overlay = q.TgtOverlay
		tgtMeta, err := meta(q.TgtOnt, q.TgtType)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		tgtRel, err := b.relationFrom(tgtMeta)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		tgtAlias := b.alias()
		tgtAcc, err := b.accessCond(tgtMeta, tgtAlias)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		outerCond, err := b.cond(tgtMeta, tgtAlias, q.OuterWhere, 0)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		existsCond, err := buildFederatedSearchAroundExists(b, q.FederatedSearchAroundQuery, tgtMeta, tgtAlias)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		sel, groups, metrics, err := buildMetricSelect(b, func(field string) (string, *spec.Property, error) {
			return b.propOrLinkedExpr(tgtMeta, tgtAlias, field)
		}, q.GroupBy, q.GroupByBuckets, q.Metrics)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		conds := []string{
			"NOT " + ident(tgtAlias, "_deleted"),
			"(" + tgtAcc + ")",
			"(" + outerCond + ")",
			existsCond,
		}
		conds = append(conds, geohashNonNullConds(groups)...)
		clause := ""
		if len(groups) > 0 {
			pos := make([]string, len(groups))
			for i := range groups {
				pos[i] = fmt.Sprint(i + 1)
			}
			clause = " GROUP BY " + strings.Join(pos, ", ") + " ORDER BY " + strings.Join(pos, ", ")
		}
		sql := fmt.Sprintf(`SELECT %s FROM %s %s%s%s WHERE %s%s LIMIT %d`,
			strings.Join(sel, ", "), tgtRel, ident(tgtAlias), b.linkedJoinsSQL(), b.lateralJoinsSQL(),
			strings.Join(conds, " AND "), clause, limit+1)
		return sql, b.args, groups, metrics, limit, nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("federated searchAround aggregate: %w", err)
	}
	return res, more, nil
}

// ---------- Direct Same-DB Cross-Ontology Polymorphic InterfaceSearch & InterfaceAggregate ----------

// FederatedInterfaceMember identifies one concrete (Ontology, ObjectType) participating in a
// cross-ontology polymorphic interface query (includeFederated: true).
type FederatedInterfaceMember struct {
	OntologyName string
	Ontology     *spec.CompiledOntology
	MainOntology *spec.CompiledOntology
	ObjectType   string
	Overlay      *ScenarioOverlay
	Vis          VisMap
}

// FederatedObject pairs a hydrated Object with its owning ontology apiName.
type FederatedObject struct {
	Ontology string
	Object   *Object
}

// FederatedInterfaceSearchQuery runs a single-transaction cross-ontology UNION ALL search across
// concrete types in one or more same-organization ontologies implementing Interface.
type FederatedInterfaceSearchQuery struct {
	Interface *spec.InterfaceType
	Members   []FederatedInterfaceMember
	Where     *Where
	OrderBy   []OrderBy
	After     *Position
	Limit     int
}

// FederatedInterfaceAggQuery runs a single-transaction cross-ontology UNION ALL aggregation across
// concrete types implementing Interface.
type FederatedInterfaceAggQuery struct {
	Interface      *spec.InterfaceType
	Members        []FederatedInterfaceMember
	Where          *Where
	GroupBy        []string
	GroupByBuckets []GroupBucket
	Metrics        []Metric
	Limit          int
}

func federatedMemberTag(ontName, objType string) string {
	return ontName + "/" + objType
}

func splitFederatedMemberTag(tag string) (ontName, objType string) {
	if a, b, ok := strings.Cut(tag, "/"); ok {
		return a, b
	}
	return "", tag
}

func buildFederatedInterfaceUnionSQL(b *builder, it *spec.InterfaceType, members []FederatedInterfaceMember, w *Where) (string, error) {
	if it == nil || len(members) == 0 {
		return "", fmt.Errorf("%w: federated interface query has no participating types", ErrInvalidQuery)
	}
	origOnt, origMain, origVis, origOv := b.ont, b.mainOnt, b.vis, b.overlay
	defer func() {
		b.ont, b.mainOnt, b.vis, b.overlay = origOnt, origMain, origVis, origOv
	}()

	branches := make([]string, 0, len(members))
	for _, mem := range members {
		b.ont = mem.Ontology
		b.mainOnt = mem.MainOntology
		b.vis = mem.Vis
		b.overlay = mem.Overlay

		m, err := metaForOntology(mem.Ontology, mem.OntologyName, mem.ObjectType, mem.ObjectType, mem.Overlay)
		if err != nil {
			return "", err
		}
		rel, err := b.relationFrom(m)
		if err != nil {
			return "", err
		}
		a := b.alias()
		acc, err := b.accessCond(m, a)
		if err != nil {
			return "", err
		}
		wc, err := b.cond(m, a, w, 0)
		if err != nil {
			return "", err
		}
		cols := []string{
			b.raw(federatedMemberTag(mem.OntologyName, mem.ObjectType), "::text") + ` AS "_type"`,
			ident(a, "_pk") + ` AS "_pk"`,
		}
		for _, pn := range it.PropertyOrder {
			ip := it.Properties[pn]
			pgTyp, err := PGType(ip.Type)
			if err != nil {
				return "", err
			}
			expr, _, err := b.propExpr(m, a, pn)
			if err != nil {
				return "", err
			}
			cols = append(cols, fmt.Sprintf("(%s)::%s AS %s", expr, pgTyp, ident(ColumnName(ip))))
		}
		branches = append(branches, fmt.Sprintf(`SELECT %s FROM %s %s WHERE NOT %s AND (%s) AND (%s)`,
			strings.Join(cols, ", "), rel, ident(a), ident(a, "_deleted"), acc, wc))
	}
	return "(" + strings.Join(branches, " UNION ALL ") + ")", nil
}

// CompileFederatedInterfaceSearchSQL compiles a cross-ontology polymorphic UNION ALL search SQL.
func CompileFederatedInterfaceSearchSQL(ctx context.Context, q FederatedInterfaceSearchQuery) (string, []any, int, error) {
	limit := searchLimit(q.Limit)
	sql, args, err := compileFederatedInterfaceSearchSQL(ctx, q, q.After.Ranges(true, nil)[0], limit+1)
	return sql, args, limit, err
}

func compileFederatedInterfaceSearchSQL(ctx context.Context, q FederatedInterfaceSearchQuery, r KeyRange, rows int) (string, []any, error) {
	if q.Interface == nil || len(q.Members) == 0 {
		return "", nil, fmt.Errorf("%w: interface and members are required", ErrInvalidQuery)
	}
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return "", nil, err
	}
	b := newBuilder(ctx, q.Members[0].Ontology, nil)
	unionSQL, err := buildFederatedInterfaceUnionSQL(b, q.Interface, q.Members, q.Where)
	if err != nil {
		return "", nil, err
	}
	keys, err := interfaceSortKeys(q.Interface, "u", q.OrderBy)
	if err != nil {
		return "", nil, err
	}
	typ, pk := ident("u", "_type"), ident("u", "_pk")
	sql := fmt.Sprintf(`SELECT %s, %s%s FROM %s %s WHERE %s ORDER BY %s LIMIT %d`, typ, pk, keyTexts(keys),
		unionSQL, ident("u"), b.rangeCond(keys, typ, pk, q.After, r), orderSQL(keys, typ, pk), rows)
	return sql, b.args, nil
}

// FederatedInterfaceSearch executes a single-transaction cross-ontology UNION ALL interface search
// and hydrates full objects per owning ontology.
func (s *Store) FederatedInterfaceSearch(ctx context.Context, q FederatedInterfaceSearchQuery) ([]FederatedObject, *Position, error) {
	limit := searchLimit(q.Limit)
	type tagRef struct {
		tag string
		pk  string
	}
	var refs []tagRef
	var last *Position

	memberByTag := make(map[string]FederatedInterfaceMember, len(q.Members))
	err := s.withQueryDB(ctx, func(db DB) error {
		for i := range q.Members {
			v, err := visByKeys(ctx, db, q.Members[i].Ontology, q.Members[i].Vis)
			if err != nil {
				return err
			}
			q.Members[i].Vis = v
			memberByTag[federatedMemberTag(q.Members[i].OntologyName, q.Members[i].ObjectType)] = q.Members[i]
		}
		for _, r := range q.After.Ranges(true, nil) {
			sql, args, err := compileFederatedInterfaceSearchSQL(ctx, q, r, limit+1-len(refs))
			if err != nil {
				return err
			}
			rows, err := db.Query(ctx, sql, args...)
			if err != nil {
				return err
			}
			var tr tagRef
			values := make([]*string, len(q.OrderBy))
			dest := []any{&tr.tag, &tr.pk}
			for i := range values {
				dest = append(dest, &values[i])
			}
			if _, err := pgx.ForEachRow(rows, dest, func() error {
				if refs = append(refs, tr); len(refs) == limit {
					last = &Position{Keys: slices.Clone(values), Type: tr.tag, PK: tr.pk}
				}
				return nil
			}); err != nil {
				return err
			}
			if len(refs) > limit {
				break
			}
		}
		if len(refs) > limit {
			refs = refs[:limit]
		} else {
			last = nil
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("federated interface search %s: %w", q.Interface.APIName, err)
	}
	if len(refs) == 0 {
		return []FederatedObject{}, nil, nil
	}

	// Hydrate each owning ontology's matched refs in one read transaction.
	byTag := map[string][]ObjectRef{}
	for _, r := range refs {
		_, otName := splitFederatedMemberTag(r.tag)
		byTag[r.tag] = append(byTag[r.tag], ObjectRef{Type: otName, PK: r.pk})
	}
	hydrated := make(map[tagRef]*Object, len(refs))
	err = s.withReadDB(ctx, func(db DB) error {
		for _, tag := range sortedKeys(byTag) {
			mem := memberByTag[tag]
			mctx := WithScenarioOverlay(WithMainCompiled(ctx, mem.MainOntology), mem.Overlay)
			found, gerr := getManyScoped(mctx, db, mem.Ontology, byTag[tag], mem.Vis)
			if gerr != nil {
				return gerr
			}
			for _, ref := range byTag[tag] {
				if o, ok := found[ref]; ok {
					hydrated[tagRef{tag: tag, pk: ref.PK}] = o
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("federated interface hydrate %s: %w", q.Interface.APIName, err)
	}

	out := make([]FederatedObject, 0, len(refs))
	for _, r := range refs {
		if o, ok := hydrated[r]; ok {
			ontName, _ := splitFederatedMemberTag(r.tag)
			out = append(out, FederatedObject{Ontology: ontName, Object: o})
		}
	}
	return out, last, nil
}

// CompileFederatedInterfaceAggregateSQL compiles a single-pass cross-ontology UNION ALL interface aggregation SQL.
func CompileFederatedInterfaceAggregateSQL(ctx context.Context, q FederatedInterfaceAggQuery) (string, []any, []groupCol, []metricCol, int, error) {
	if q.Interface == nil || len(q.Members) == 0 {
		return "", nil, nil, nil, 0, fmt.Errorf("%w: interface and members are required", ErrInvalidQuery)
	}
	limit := q.Limit
	if limit <= 0 {
		if hasGeohashBucket(q.GroupByBuckets) {
			limit = MaxGeohashBuckets
		} else {
			limit = DefaultAggLimit
		}
	}
	if limit > MaxAggLimit {
		limit = MaxAggLimit
	}
	b := newBuilder(ctx, q.Members[0].Ontology, nil)
	unionSQL, err := buildFederatedInterfaceUnionSQL(b, q.Interface, q.Members, q.Where)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	sel, groups, metrics, err := buildMetricSelect(b, func(field string) (string, *spec.Property, error) {
		ip, ok := q.Interface.Properties[field]
		if !ok {
			return "", nil, fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, field, q.Interface.APIName)
		}
		return ident("u", ColumnName(ip)), ip, nil
	}, q.GroupBy, q.GroupByBuckets, q.Metrics)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	whereClause := ""
	if nn := geohashNonNullConds(groups); len(nn) > 0 {
		whereClause = " WHERE " + strings.Join(nn, " AND ")
	}
	clause := ""
	if len(groups) > 0 {
		pos := make([]string, len(groups))
		for i := range groups {
			pos[i] = fmt.Sprint(i + 1)
		}
		clause = " GROUP BY " + strings.Join(pos, ", ") + " ORDER BY " + strings.Join(pos, ", ")
	}
	sql := fmt.Sprintf(`SELECT %s FROM %s %s%s%s%s LIMIT %d`,
		strings.Join(sel, ", "), unionSQL, ident("u"), b.lateralJoinsSQL(), whereClause, clause, limit+1)
	return sql, b.args, groups, metrics, limit, nil
}

// FederatedInterfaceAggregate executes a single-pass cross-ontology UNION ALL interface aggregation.
func (s *Store) FederatedInterfaceAggregate(ctx context.Context, q FederatedInterfaceAggQuery) ([]AggRow, bool, error) {
	res, more, err := s.aggregate(ctx, func(db DB) (string, []any, []groupCol, []metricCol, int, error) {
		for i := range q.Members {
			v, err := visByKeys(ctx, db, q.Members[i].Ontology, q.Members[i].Vis)
			if err != nil {
				return "", nil, nil, nil, 0, err
			}
			q.Members[i].Vis = v
		}
		return CompileFederatedInterfaceAggregateSQL(ctx, q)
	})
	if err != nil {
		return nil, false, fmt.Errorf("federated interface aggregate %s: %w", q.Interface.APIName, err)
	}
	return res, more, nil
}
