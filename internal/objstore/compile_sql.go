package objstore

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func (b *builder) relationFrom(m *tableMeta) (string, error) {
	if m.ontName != "" && (b.ont == nil || m.ontName != b.ont.APIName) {
		return b.relationFromForMeta(m)
	}
	if m.ot.IsVirtualTable() {
		return "", fmt.Errorf("%w: %s is a virtual table, so it cannot be combined with other objects in link filters, derived properties, interfaces or object sets; search it on its own or follow its links",
			ErrUnsupported, m.ot.APIName)
	}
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
		ontArg := b.raw(b.ont.APIName, "::text")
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

func (b *builder) overlayRelationSQL(m *tableMeta) (string, error) {
	mainOT, materialized := b.mainObjectType(m.ot)
	physIdent := m.ident
	if materialized && mainOT != nil && mainOT.TableName != "" {
		physIdent = tableIdent(mainOT.TableName)
	}

	baseAlias := b.alias()
	baseCols := []string{
		ident(baseAlias, "_org_id"),
		ident(baseAlias, "_pk"),
		ident(baseAlias, "_rid"),
		ident(baseAlias, "_version"),
		ident(baseAlias, "_markings"),
		ident(baseAlias, "_edited_props"),
		ident(baseAlias, "_deleted"),
	}
	if materialized {
		for _, c := range m.cols {
			expr, err := b.baselineColumnExpr(baseAlias, mainOT, c)
			if err != nil {
				return "", err
			}
			baseCols = append(baseCols, expr)
		}
	}

	orgID := b.orgID
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}

	// markings is what a simulated object needs of its reader: its own markings and those the same object has outside
	// the scenario by now, deleted or not. For unmaterialized branch-only object types, only scenario markings exist.
	markings := func(own, pk string) string {
		if !materialized {
			return own + ` AS "_markings"`
		}
		baseline := b.alias()
		orgCond := ""
		if m.ot.TenantScope.Effective() != spec.TenantScopeShared {
			orgCond = fmt.Sprintf(` AND %s = %s`, ident(baseline, "_org_id"), b.raw(orgID, "::text"))
		}
		return fmt.Sprintf(`ARRAY(SELECT unnest(%s) UNION SELECT unnest(%s) FROM %s %s WHERE %s = %s%s ORDER BY 1) AS "_markings"`,
			own, ident(baseline, "_markings"), physIdent, ident(baseline), ident(baseline, "_pk"), pk, orgCond)
	}

	// O(1) SQL parameter path backed directly by edits.scenario_object_overlay when ScenarioID is set,
	// avoiding PostgreSQL's 65,535 bind-parameter limit on large scenarios.
	if b.overlay.ScenarioID != "" {
		orgArg := b.raw(orgID, "::text")
		scenArg := b.raw(b.overlay.ScenarioID, "::text")
		typeArg := b.raw(m.ot.APIName, "::text")
		ovAlias := b.alias()
		ovCols := []string{
			ident(ovAlias, "org_id") + ` AS "_org_id"`,
			ident(ovAlias, "object_pk") + ` AS "_pk"`,
			fmt.Sprintf(`('ri.scenario-object.' || %s || '.' || %s) AS "_rid"`, ident(ovAlias, "object_type"), ident(ovAlias, "object_pk")),
			ident(ovAlias, "sim_version") + ` AS "_version"`,
			markings(ident(ovAlias, "markings"), ident(ovAlias, "object_pk")),
			`'{}'::jsonb AS "_edited_props"`,
			`false AS "_deleted"`,
		}
		for _, c := range m.cols {
			expr, err := overlayJSONBColumnExpr(ovAlias, c)
			if err != nil {
				return "", err
			}
			ovCols = append(ovCols, fmt.Sprintf("%s AS %s", expr, ident(c.name)))
		}
		ovBranch := fmt.Sprintf(
			`SELECT %s FROM edits.scenario_object_overlay %s WHERE %s.org_id = %s AND %s.scenario_id = %s AND %s.object_type = %s AND NOT %s.deleted`,
			strings.Join(ovCols, ", "), ident(ovAlias), ident(ovAlias), orgArg, ident(ovAlias), scenArg, ident(ovAlias), typeArg, ident(ovAlias),
		)
		if !materialized {
			return "(" + ovBranch + ")", nil
		}
		exclAlias := b.alias()
		baseOrgFilter := ""
		if m.ot.TenantScope.Effective() != spec.TenantScopeShared {
			baseOrgFilter = fmt.Sprintf(`%s = %s AND `, ident(baseAlias, "_org_id"), orgArg)
		}
		baseBranch := fmt.Sprintf(
			`SELECT %s FROM %s %s WHERE %sNOT EXISTS (SELECT 1 FROM edits.scenario_object_overlay %s WHERE %s.org_id = %s AND %s.scenario_id = %s AND %s.object_type = %s AND %s.object_pk = %s)`,
			strings.Join(baseCols, ", "), physIdent, ident(baseAlias), baseOrgFilter,
			ident(exclAlias), ident(exclAlias), orgArg, ident(exclAlias), scenArg, ident(exclAlias), typeArg, ident(exclAlias), ident(baseAlias, "_pk"),
		)
		return "(" + baseBranch + " UNION ALL " + ovBranch + ")", nil
	}

	// Fallback for in-memory ScenarioOverlay instances without a persisted ScenarioID.
	byPK := b.overlay.Objects[m.ot.APIName]
	pks := sortedKeys(byPK)
	orgArg := b.raw(orgID, "::text")
	var branches []string
	if materialized {
		touchedArg := b.raw(pks, "::text[]")
		baseWhere := fmt.Sprintf(`NOT (%s = ANY(%s))`, ident(baseAlias, "_pk"), touchedArg)
		if m.ot.TenantScope.Effective() != spec.TenantScopeShared {
			baseWhere = fmt.Sprintf(`%s = %s AND %s`, ident(baseAlias, "_org_id"), orgArg, baseWhere)
		}
		branches = append(branches, fmt.Sprintf(`SELECT %s FROM %s %s WHERE %s`,
			strings.Join(baseCols, ", "), physIdent, ident(baseAlias), baseWhere))
	}
	for _, pk := range pks {
		item := byPK[pk]
		if item.Deleted {
			continue
		}
		ovCols := []string{
			orgArg + ` AS "_org_id"`,
			b.raw(item.ObjectPK, "::text") + ` AS "_pk"`,
			b.raw(fmt.Sprintf("ri.scenario-object.%s.%s", item.ObjectType, item.ObjectPK), "::text") + ` AS "_rid"`,
			b.raw(item.SimVersion, "::bigint") + ` AS "_version"`,
			markings(b.raw(nonNilStrings(item.Markings), "::text[]"), b.raw(item.ObjectPK, "::text")),
			`'{}'::jsonb AS "_edited_props"`,
			`false AS "_deleted"`,
		}
		for _, c := range m.cols {
			pgTyp, err := PGType(c.prop.Type)
			if err != nil {
				return "", err
			}
			val := item.FullProps[c.prop.APIName]
			if val == nil {
				ovCols = append(ovCols, fmt.Sprintf("NULL::%s AS %s", pgTyp, ident(c.name)))
				continue
			}
			ph, err := b.bind(c.prop, val)
			if err != nil {
				return "", err
			}
			ovCols = append(ovCols, fmt.Sprintf("(%s)::%s AS %s", ph, pgTyp, ident(c.name)))
		}
		branches = append(branches, "SELECT "+strings.Join(ovCols, ", "))
	}
	if len(branches) == 0 {
		return b.emptyObjectRelationSQL(m)
	}
	return "(" + strings.Join(branches, " UNION ALL ") + ")", nil
}

func overlayJSONBColumnExpr(ovAlias string, c column) (string, error) {
	pgTyp, err := PGType(c.prop.Type)
	if err != nil {
		return "", err
	}
	keyLit := "'" + strings.ReplaceAll(c.prop.APIName, "'", "''") + "'"
	fp := ident(ovAlias, "full_props")
	switch c.prop.Type.Base {
	case spec.TArray, spec.TStruct, spec.TTimeSeries, spec.TMediaReference:
		return fmt.Sprintf("CASE WHEN %s ? %s AND %s -> %s <> 'null'::jsonb THEN %s -> %s ELSE NULL::jsonb END", fp, keyLit, fp, keyLit, fp, keyLit), nil
	case spec.TGeoPoint:
		return fmt.Sprintf(
			"CASE WHEN %[1]s ? %[2]s AND %[1]s -> %[2]s <> 'null'::jsonb THEN "+
				"CASE jsonb_typeof(%[1]s -> %[2]s) "+
				"WHEN 'object' THEN CASE WHEN (%[1]s -> %[2]s) ? 'lat' AND (%[1]s -> %[2]s) ? 'lon' THEN ST_SetSRID(ST_MakePoint((%[1]s -> %[2]s ->> 'lon')::double precision, (%[1]s -> %[2]s ->> 'lat')::double precision), 4326)::geography ELSE ST_SetSRID(ST_GeomFromGeoJSON((%[1]s -> %[2]s)::text), 4326)::geography END "+
				"WHEN 'string' THEN CASE WHEN left(btrim(%[1]s ->> %[2]s), 1) = '{' THEN CASE WHEN ((%[1]s ->> %[2]s)::jsonb) ? 'lat' AND ((%[1]s ->> %[2]s)::jsonb) ? 'lon' THEN ST_SetSRID(ST_MakePoint(((%[1]s ->> %[2]s)::jsonb ->> 'lon')::double precision, ((%[1]s ->> %[2]s)::jsonb ->> 'lat')::double precision), 4326)::geography ELSE ST_SetSRID(ST_GeomFromGeoJSON(%[1]s ->> %[2]s), 4326)::geography END ELSE ST_GeogFromText(%[1]s ->> %[2]s) END "+
				"ELSE NULL::GEOGRAPHY(Point, 4326) END "+
				"ELSE NULL::GEOGRAPHY(Point, 4326) END",
			fp, keyLit,
		), nil
	case spec.TGeoShape:
		return fmt.Sprintf(
			"CASE WHEN %[1]s ? %[2]s AND %[1]s -> %[2]s <> 'null'::jsonb THEN "+
				"CASE jsonb_typeof(%[1]s -> %[2]s) "+
				"WHEN 'object' THEN ST_SetSRID(ST_GeomFromGeoJSON((%[1]s -> %[2]s)::text), 4326) "+
				"WHEN 'string' THEN ST_SetSRID(ST_GeomFromGeoJSON(%[1]s ->> %[2]s), 4326) "+
				"ELSE NULL::GEOMETRY(Geometry, 4326) END "+
				"ELSE NULL::GEOMETRY(Geometry, 4326) END",
			fp, keyLit,
		), nil
	default:
		return fmt.Sprintf("(%s ->> %s)::%s", fp, keyLit, pgTyp), nil
	}
}

func (b *builder) linkRelationFrom(lt *spec.LinkType) string {
	var edgeProps []*spec.Property
	for _, pn := range lt.PropertyOrder {
		if p := lt.Properties[pn]; p != nil && Stored(p) {
			edgeProps = append(edgeProps, p)
		}
	}
	mainLT, materialized := b.mainLinkType(lt)
	tbl := tableIdent(LinkTableName(lt))
	if materialized && mainLT != nil {
		tbl = tableIdent(LinkTableName(mainLT))
	}

	hasOverlay := b.overlay != nil && len(b.overlay.Links[lt.APIName]) > 0
	if !hasOverlay {
		if !b.needsLinkBranchProjection(lt, edgeProps) {
			return tbl
		}
		if !materialized {
			return b.emptyLinkRelationSQL(edgeProps)
		}
		la := b.alias()
		baseCols := []string{ident(la, "_org_id"), ident(la, "from_pk"), ident(la, "to_pk"), ident(la, "_deleted")}
		for _, ep := range edgeProps {
			baseCols = append(baseCols, b.linkEdgeBaseExpr(la, mainLT, ep))
		}
		return fmt.Sprintf("(SELECT %s FROM %s %s)", strings.Join(baseCols, ", "), tbl, ident(la))
	}

	lovs := b.overlay.Links[lt.APIName]
	orgID := b.orgID
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	orgArg := b.raw(orgID, "::text")
	var branches []string
	if materialized {
		la := b.alias()
		excl := make([]string, 0, len(lovs))
		for _, lov := range lovs {
			fArg := b.raw(lov.FromPK, "::text")
			tArg := b.raw(lov.ToPK, "::text")
			excl = append(excl, fmt.Sprintf("(%s = %s AND %s = %s)", ident(la, "from_pk"), fArg, ident(la, "to_pk"), tArg))
		}
		baseCols := []string{ident(la, "_org_id"), ident(la, "from_pk"), ident(la, "to_pk"), ident(la, "_deleted")}
		for _, ep := range edgeProps {
			baseCols = append(baseCols, b.linkEdgeBaseExpr(la, mainLT, ep))
		}
		branches = append(branches, fmt.Sprintf(`SELECT %s FROM %s %s WHERE %s."_org_id" = %s AND NOT (%s)`,
			strings.Join(baseCols, ", "), tbl, ident(la), ident(la), orgArg, strings.Join(excl, " OR ")))
	}
	for _, lov := range lovs {
		if lov.Op == OpLink || lov.Op == OpUpdateLink {
			fArg := b.raw(lov.FromPK, "::text")
			tArg := b.raw(lov.ToPK, "::text")
			rowExprs := []string{
				orgArg + ` AS "_org_id"`,
				fArg + ` AS "from_pk"`,
				tArg + ` AS "to_pk"`,
				`false AS "_deleted"`,
			}
			for _, ep := range edgeProps {
				pgTyp, _ := PGType(ep.Type)
				colIdent := ident(ColumnName(ep))
				if val, ok := lov.Props[ep.APIName]; ok && val != nil {
					if enc, err := encodeValue(ep, val); err == nil {
						rowExprs = append(rowExprs, b.raw(enc, "::"+pgTyp)+" AS "+colIdent)
						continue
					}
				}
				rowExprs = append(rowExprs, "NULL::"+pgTyp+" AS "+colIdent)
			}
			branches = append(branches, "SELECT "+strings.Join(rowExprs, ", "))
		}
	}
	if len(branches) == 0 {
		return b.emptyLinkRelationSQL(edgeProps)
	}
	return "(" + strings.Join(branches, " UNION ALL ") + ")"
}

func (b *builder) selectObjectList(m *tableMeta, alias string) (string, func(func(...any) error) (*Object, error), error) {
	parts := []string{
		ident(alias, "_org_id"),
		ident(alias, "_pk"),
		ident(alias, "_rid"),
		ident(alias, "_version"),
		ident(alias, "_markings"),
		ident(alias, "_edited_props") + "::text",
		ident(alias, "_deleted"),
	}
	props := make([]*spec.Property, 0, len(m.cols)+4)
	for _, c := range m.cols {
		parts = append(parts, exprCastForRead(ident(alias, c.name), c.prop))
		props = append(props, c.prop)
	}
	for _, pname := range m.ot.PropertyOrder {
		p := m.ot.Properties[pname]
		if !p.IsDerived() || p.IsFunctionDerived() {
			continue
		}
		dexpr, err := b.derivedExpr(m, alias, p, 0)
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, exprCastForRead(dexpr, p))
		props = append(props, p)
	}
	scanFn := func(scan func(dest ...any) error) (*Object, error) {
		o := &Object{Props: make(map[string]any, len(props))}
		var rawEdited string
		vals := make([]any, len(props))
		dest := []any{&o.OrgID, &o.Ref.PK, &o.RID, &o.Version, &o.Markings, &rawEdited, &o.Deleted}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := scan(dest...); err != nil {
			return nil, err
		}
		o.EditedProps, o.EditedAt = decodeEditedProps(rawEdited)
		o.Ref.Type = m.ot.APIName
		for i, pr := range props {
			o.Props[pr.APIName] = decodeValue(pr, vals[i])
		}
		return o, nil
	}
	return strings.Join(parts, ", "), scanFn, nil
}

// tenantAndMarkingsCond enforces multi-tenant row isolation (`_org_id`) and dual-mode CBAC Markings (`_markings`).
func (b *builder) tenantAndMarkingsCond(m *tableMeta, alias string) (string, error) {
	if b.enforceMarkings && !satisfiesAllMarkings(b.markings, m.ot.Markings) {
		return "FALSE", nil
	}
	var conds []string
	if b.orgID != "" && !m.ot.IsVirtual() && m.ot.TenantScope.Effective() != spec.TenantScopeShared {
		conds = append(conds, ident(alias, "_org_id")+" = "+b.raw(b.orgID, "::text"))
	}
	if b.enforceMarkings && !m.ot.IsVirtual() {
		conds = append(conds, dualModeMarkingsSQL(ident(alias, "_markings"), b.raw(nonNilStrings(b.markings), "::text[]")))
	}
	if len(conds) == 0 {
		return "TRUE", nil
	}
	return strings.Join(conds, " AND "), nil
}

func (b *builder) visCond(m *tableMeta, alias string) (string, error) {
	if len(b.vis) == 0 {
		return "TRUE", nil
	}
	ta, ok := b.vis[m.effectiveVisKey()]
	if !ok && m.visKey != "" && m.visKey != m.ot.APIName && (b.ont != nil && m.ontName == b.ont.APIName) {
		ta, ok = b.vis[m.ot.APIName]
	}
	if !ok || ta.All {
		return "TRUE", nil
	}
	savedArgs := len(b.args)
	var conds []string
	if ta.PKs != nil {
		if len(ta.PKs) == 0 {
			b.args = b.args[:savedArgs]
			return "FALSE", nil
		}
		conds = append(conds, ident(alias, "_pk")+" = ANY("+b.raw(ta.PKs, "::text[]")+")")
	}
	if ta.Scope != nil {
		sc, err := b.scopeCond(m, alias, *ta.Scope)
		if err != nil {
			return "", err
		}
		if sc == "FALSE" {
			b.args = b.args[:savedArgs]
			return "FALSE", nil
		}
		if sc != "TRUE" {
			conds = append(conds, "("+sc+")") // a scope may be a disjunction
		}
	}
	if len(conds) == 0 {
		return "TRUE", nil
	}
	return strings.Join(conds, " AND "), nil
}

// mandatoryCond is what every caller-facing read of a row must satisfy whatever the caller's OpenFGA
// relations are: tenant, CBAC Markings and the object type's Restricted View.
func (b *builder) mandatoryCond(m *tableMeta, alias string) (string, error) {
	cond, err := b.tenantAndMarkingsCond(m, alias)
	if err != nil || cond == "FALSE" {
		return cond, err
	}
	if b.rvCompiler == nil || m.ot.RestrictedView == nil || len(m.ot.RestrictedView.Rules) == 0 {
		return cond, nil
	}
	savedArgs := len(b.args)
	rv, err := b.rvCompiler(m.ot, func(propName string) (string, *spec.Property, error) {
		return b.propExpr(m, alias, propName)
	}, b.raw)
	if err != nil {
		return "", err
	}
	switch rv {
	case "FALSE":
		b.args = b.args[:savedArgs]
		return "FALSE", nil
	case "", "TRUE":
		return cond, nil
	}
	if cond == "TRUE" {
		return "(" + rv + ")", nil
	}
	return cond + " AND (" + rv + ")", nil
}

// accessCond is mandatoryCond plus the caller's OpenFGA visibility.
func (b *builder) accessCond(m *tableMeta, alias string) (string, error) {
	savedArgs := len(b.args)
	mandatory, err := b.mandatoryCond(m, alias)
	if err != nil {
		return "", err
	}
	if mandatory == "FALSE" {
		b.args = b.args[:savedArgs]
		return "FALSE", nil
	}
	vis, err := b.visCond(m, alias)
	if err != nil {
		return "", err
	}
	switch {
	case vis == "FALSE":
		b.args = b.args[:savedArgs]
		return "FALSE", nil
	case vis == "TRUE":
		return mandatory, nil
	case mandatory == "TRUE":
		return vis, nil
	}
	return mandatory + " AND " + vis, nil
}

// orgCond keeps the rows of m to the caller's organization, as a condition followed by AND. It is empty where every
// organization reads the same rows.
func (b *builder) orgCond(m *tableMeta, alias string) string {
	if b.orgID == "" || m.ot.IsVirtual() || m.ot.TenantScope.Effective() == spec.TenantScopeShared {
		return ""
	}
	return ident(alias, "_org_id") + " = " + b.raw(b.orgID, "::text") + " AND "
}

func (b *builder) scopeCond(m *tableMeta, alias string, sc RowScope) (string, error) {
	switch {
	case sc.All:
		return "TRUE", nil
	case sc.None:
		return "FALSE", nil
	case len(sc.Or) > 0:
		savedArgs := len(b.args)
		parts := make([]string, 0, len(sc.Or))
		for _, ch := range sc.Or {
			s, err := b.scopeCond(m, alias, ch)
			if err != nil {
				return "", err
			}
			if s == "TRUE" {
				b.args = b.args[:savedArgs]
				return "TRUE", nil
			}
			if s != "FALSE" {
				parts = append(parts, "("+s+")")
			}
		}
		if len(parts) == 0 {
			b.args = b.args[:savedArgs]
			return "FALSE", nil
		}
		return strings.Join(parts, " OR "), nil
	case len(sc.And) > 0:
		savedArgs := len(b.args)
		parts := make([]string, 0, len(sc.And))
		for _, ch := range sc.And {
			s, err := b.scopeCond(m, alias, ch)
			if err != nil {
				return "", err
			}
			if s == "FALSE" {
				b.args = b.args[:savedArgs]
				return "FALSE", nil
			}
			if s != "TRUE" {
				parts = append(parts, "("+s+")")
			}
		}
		if len(parts) == 0 {
			b.args = b.args[:savedArgs]
			return "TRUE", nil
		}
		return strings.Join(parts, " AND "), nil
	case sc.Not != nil:
		s, err := b.scopeCond(m, alias, *sc.Not)
		if err != nil {
			return "", err
		}
		return "NOT COALESCE((" + s + "), FALSE)", nil
	case sc.PKIn != nil:
		if len(sc.PKIn.PKs) == 0 {
			return "FALSE", nil
		}
		return ident(alias, "_pk") + " = ANY(" + b.raw(sc.PKIn.PKs, "::text[]") + ")", nil
	case sc.PropIn != nil:
		if len(sc.PropIn.Values) == 0 {
			return "FALSE", nil
		}
		c, ok := m.byProp[sc.PropIn.Property]
		if !ok {
			return "", fmt.Errorf("%w: scope property %s.%s is not stored", ErrInvalidQuery, m.ot.APIName, sc.PropIn.Property)
		}
		col := ident(alias, c.name)
		if c.prop.Type.Base != spec.TString && c.prop.Type.Base != spec.TAttachment {
			col += "::text"
		}
		return col + " = ANY(" + b.raw(sc.PropIn.Values, "::text[]") + ")", nil
	case sc.Parent != nil:
		fc, ok := m.byProp[sc.Parent.FKProperty]
		if !ok {
			return "", fmt.Errorf("%w: scope foreign key %s.%s is not stored", ErrInvalidQuery, m.ot.APIName, sc.Parent.FKProperty)
		}
		var pm *tableMeta
		var err error
		if m.ontName != "" && m.ont != nil && (b.ont == nil || m.ontName != b.ont.APIName) {
			pm, err = metaForOntology(m.ont, m.ontName, sc.Parent.ParentType, FederatedVisKey(m.ontName, sc.Parent.ParentType), nil)
		} else {
			pm, err = meta(m.effectiveOnt(b.ont), sc.Parent.ParentType)
		}
		if err != nil {
			return "", err
		}
		pRel, err := b.relationFrom(pm)
		if err != nil {
			return "", err
		}
		pAlias := b.alias()
		pCond, err := b.scopeCond(pm, pAlias, sc.Parent.Pred)
		if err != nil {
			return "", err
		}
		if pCond == "FALSE" {
			return "FALSE", nil
		}
		return fmt.Sprintf("EXISTS (SELECT 1 FROM %s %s WHERE NOT %s AND %s%s = %s::text AND (%s))",
			pRel, ident(pAlias), ident(pAlias, "_deleted"), b.orgCond(pm, pAlias), ident(pAlias, "_pk"), ident(alias, fc.name), pCond), nil
	}
	return "TRUE", nil
}

// maxDisjointScopes is how many alternatives a permission may be split into.
const maxDisjointScopes = 4

// disjointScopes splits a permission of alternatives into conditions that together accept the same rows, and each of
// them only once. PostgreSQL reads an index without the table for one alternative, but not for several at a time. That
// pays off where an index declared for one of them may hold all the fields of the query; elsewhere, and where the rows
// do not come straight from the table, the permission stays one condition.
func (b *builder) disjointScopes(m *tableMeta, alias string, sc RowScope, table bool) ([]string, error) {
	declared := func(alt RowScope) bool {
		return alt.PropIn != nil && slices.ContainsFunc(m.ot.Indexes, func(ix spec.ObjectIndex) bool {
			return len(ix.Fields) > 0 && ix.Fields[0].Field == alt.PropIn.Property
		})
	}
	if !table || !slices.ContainsFunc(sc.Or, declared) || len(sc.Or) < 2 || len(sc.Or) > maxDisjointScopes {
		cond, err := b.scopeCond(m, alias, sc)
		return []string{cond}, err
	}
	// Those with an index come first: the others also have to exclude what the earlier ones accept, which takes fields
	// that the index may not hold.
	alts := slices.Clone(sc.Or)
	slices.SortStableFunc(alts, func(x, y RowScope) int {
		switch dx, dy := declared(x), declared(y); {
		case dx && !dy:
			return -1
		case dy && !dx:
			return 1
		}
		return 0
	})
	var out, earlier []string
	for _, alt := range alts {
		cond, err := b.scopeCond(m, alias, alt)
		if err != nil {
			return nil, err
		}
		if cond == "TRUE" {
			return []string{"TRUE"}, nil
		}
		if cond != "FALSE" {
			out = append(out, strings.Join(append([]string{"(" + cond + ")"}, earlier...), " AND "))
			earlier = append(earlier, "("+cond+") IS NOT TRUE")
		}
	}
	if len(out) == 0 {
		return []string{"FALSE"}, nil
	}
	return out, nil
}

// usedColumns lists the columns of alias that the expressions refer to, for a subquery that has to provide them.
func usedColumns(m *tableMeta, alias string, exprs []string) string {
	all := strings.Join(exprs, " ")
	var out []string
	for _, name := range append([]string{"_org_id", "_pk", "_rid", "_version", "_markings", "_deleted"}, columnNames(m)...) {
		if col := ident(alias, name); strings.Contains(all, col) {
			out = append(out, col)
		}
	}
	if len(out) == 0 {
		return "TRUE"
	}
	return strings.Join(out, ", ")
}

func columnNames(m *tableMeta) []string {
	out := make([]string, len(m.cols))
	for i, c := range m.cols {
		out[i] = c.name
	}
	return out
}

func linkTableMeta(lt *spec.LinkType) (*tableMeta, error) {
	if lt == nil {
		return nil, fmt.Errorf("%w: link type is nil", ErrInvalidQuery)
	}
	synOT := &spec.ObjectType{
		APIName:       "link:" + lt.APIName,
		Properties:    lt.Properties,
		PropertyOrder: lt.PropertyOrder,
	}
	cols := make([]column, 0, len(lt.PropertyOrder))
	byProp := make(map[string]column, len(lt.PropertyOrder))
	for _, pn := range lt.PropertyOrder {
		p := lt.Properties[pn]
		if p == nil || !Stored(p) {
			continue
		}
		c := column{prop: p, name: ColumnName(p)}
		cols = append(cols, c)
		byProp[p.APIName] = c
	}
	return &tableMeta{
		ot:     synOT,
		ident:  tableIdent(LinkTableName(lt)),
		cols:   cols,
		byProp: byProp,
	}, nil
}

func (b *builder) linkJoinCond(srcMeta *tableMeta, srcAlias string, rl *resolvedLink, tgtMeta *tableMeta, tgtAlias string) (extraFrom, joinWhere string, err error) {
	extraFrom, joinWhere, _, _, err = b.linkJoinCondWithEdge(srcMeta, srcAlias, rl, tgtMeta, tgtAlias, nil)
	return extraFrom, joinWhere, err
}

func (b *builder) linkJoinCondWithEdge(srcMeta *tableMeta, srcAlias string, rl *resolvedLink, tgtMeta *tableMeta, tgtAlias string, edgeWhere *Where) (extraFrom, joinWhere string, edgeMeta *tableMeta, edgeAlias string, err error) {
	if rl.lt.IsVirtual() && rl.lt.Virtual.Kind == spec.VirtualActionLog {
		if edgeWhere != nil {
			return "", "", nil, "", fmt.Errorf("%w: edgeWhere is not supported on virtual action-log link %q", ErrInvalidQuery, rl.lt.APIName)
		}
		j := b.alias()
		ontArg := b.raw(b.ont.APIName, "::text")
		tgtArg := b.raw(rl.lt.Virtual.ObjectType, "::text")
		extraFrom = "edits.object_edit " + ident(j)
		if rl.fromSide {
			// src is <Action>Log, tgt is concrete TargetOT
			joinWhere = fmt.Sprintf("%s.ontology = %s AND %s.action_rid = %s AND %s.object_type = %s AND %s = %s.object_pk",
				ident(j), ontArg, ident(j), ident(srcAlias, "_pk"), ident(j), tgtArg, ident(tgtAlias, "_pk"), ident(j))
		} else {
			// src is concrete TargetOT, tgt is <Action>Log
			joinWhere = fmt.Sprintf("%s.ontology = %s AND %s.object_pk = %s AND %s.object_type = %s AND %s = %s.action_rid",
				ident(j), ontArg, ident(j), ident(srcAlias, "_pk"), ident(j), tgtArg, ident(tgtAlias, "_pk"), ident(j))
		}
		return extraFrom, joinWhere, nil, "", nil
	}
	if rl.lt.ViaObjectType != nil {
		via := rl.lt.ViaObjectType
		midMeta, err := meta(b.ont, via.ObjectType)
		if err != nil {
			return "", "", nil, "", err
		}
		selfProp, otherProp := via.FromProperty, via.ToProperty
		if !rl.fromSide {
			selfProp, otherProp = otherProp, selfProp
		}
		sc, ok := midMeta.byProp[selfProp]
		if !ok {
			return "", "", nil, "", fmt.Errorf("%w: viaObjectType %s.%s is not stored", ErrInvalidQuery, via.ObjectType, selfProp)
		}
		oc, ok := midMeta.byProp[otherProp]
		if !ok {
			return "", "", nil, "", fmt.Errorf("%w: viaObjectType %s.%s is not stored", ErrInvalidQuery, via.ObjectType, otherProp)
		}
		midRel, err := b.relationFrom(midMeta)
		if err != nil {
			return "", "", nil, "", err
		}
		midAlias := b.alias()
		midAcc, err := b.accessCond(midMeta, midAlias)
		if err != nil {
			return "", "", nil, "", err
		}
		extraFrom = fmt.Sprintf("%s %s", midRel, ident(midAlias))
		joinWhere = fmt.Sprintf("NOT %s AND (%s) AND %s::text = %s AND %s = %s::text",
			ident(midAlias, "_deleted"), midAcc,
			ident(midAlias, sc.name), ident(srcAlias, "_pk"),
			ident(tgtAlias, "_pk"), ident(midAlias, oc.name))
		if edgeWhere != nil {
			ewSQL, eerr := b.cond(midMeta, midAlias, edgeWhere, 0)
			if eerr != nil {
				return "", "", nil, "", eerr
			}
			joinWhere += " AND (" + ewSQL + ")"
		}
		return extraFrom, joinWhere, midMeta, midAlias, nil
	}
	if isManyToMany(rl.lt) {
		self, other := "from_pk", "to_pk"
		if !rl.fromSide {
			self, other = other, self
		}
		j := b.alias()
		extraFrom = b.linkRelationFrom(rl.lt) + " " + ident(j)
		joinWhere = fmt.Sprintf("%s = %s AND %s = %s AND NOT %s",
			ident(j, self), ident(srcAlias, "_pk"), ident(tgtAlias, "_pk"), ident(j, other), ident(j, "_deleted"))
		if b.orgID != "" {
			joinWhere = ident(j, "_org_id") + " = " + b.raw(b.orgID, "::text") + " AND " + joinWhere
		}
		lm, lerr := linkTableMeta(rl.lt)
		if lerr != nil {
			return "", "", nil, "", lerr
		}
		if edgeWhere != nil {
			ewSQL, eerr := b.cond(lm, j, edgeWhere, 0)
			if eerr != nil {
				return "", "", nil, "", eerr
			}
			joinWhere += " AND (" + ewSQL + ")"
		}
		return extraFrom, joinWhere, lm, j, nil
	}
	if edgeWhere != nil {
		return "", "", nil, "", fmt.Errorf("%w: edgeWhere is only supported on joinTable or viaObjectType links; %q uses foreignKey and has no edge properties", ErrInvalidQuery, rl.lt.APIName)
	}
	fk := rl.lt.ForeignKey
	if rl.fromSide == fkHolderIsFrom(rl.lt) {
		fc, ok := srcMeta.byProp[fk.Property]
		if !ok {
			return "", "", nil, "", fmt.Errorf("%w: foreign key %s.%s is not stored", ErrInvalidQuery, srcMeta.ot.APIName, fk.Property)
		}
		rawCol := ident(srcAlias, fc.name)
		fkExpr, merr := b.maskedColSQL(srcMeta, srcAlias, fc.prop, rawCol)
		if merr != nil {
			return "", "", nil, "", merr
		}
		if fkExpr == rawCol {
			return "", fmt.Sprintf("%s = %s::text", ident(tgtAlias, "_pk"), rawCol), nil, "", nil
		}
		return "", fmt.Sprintf("%s = (%s)::text", ident(tgtAlias, "_pk"), fkExpr), nil, "", nil
	}
	fc, ok := tgtMeta.byProp[fk.Property]
	if !ok {
		return "", "", nil, "", fmt.Errorf("%w: foreign key %s.%s is not stored", ErrInvalidQuery, tgtMeta.ot.APIName, fk.Property)
	}
	rawCol := ident(tgtAlias, fc.name)
	fkExpr, merr := b.maskedColSQL(tgtMeta, tgtAlias, fc.prop, rawCol)
	if merr != nil {
		return "", "", nil, "", merr
	}
	if fkExpr == rawCol {
		return "", fmt.Sprintf("%s::text = %s", rawCol, ident(srcAlias, "_pk")), nil, "", nil
	}
	return "", fmt.Sprintf("(%s)::text = %s", fkExpr, ident(srcAlias, "_pk")), nil, "", nil
}

func (b *builder) linkExistsSQL(m *tableMeta, alias string, rl *resolvedLink, tm *tableMeta, t string, sub string) (string, error) {
	tRel, err := b.relationFrom(tm)
	if err != nil {
		return "", err
	}
	live := "NOT " + ident(t, "_deleted")
	if rl.lt.IsVirtual() && rl.lt.Virtual.Kind == spec.VirtualActionLog {
		j := b.alias()
		ontArg := b.raw(b.ont.APIName, "::text")
		tgtArg := b.raw(rl.lt.Virtual.ObjectType, "::text")
		if rl.fromSide {
			return fmt.Sprintf("EXISTS (SELECT 1 FROM edits.object_edit %s JOIN %s %s ON %s = %s.object_pk WHERE %s.ontology = %s AND %s.action_rid = %s AND %s.object_type = %s AND %s AND (%s))",
				ident(j), tRel, ident(t), ident(t, "_pk"), ident(j), ident(j), ontArg, ident(j), ident(alias, "_pk"), ident(j), tgtArg, live, sub), nil
		}
		return fmt.Sprintf("EXISTS (SELECT 1 FROM edits.object_edit %s JOIN %s %s ON %s = %s.action_rid WHERE %s.ontology = %s AND %s.object_pk = %s AND %s.object_type = %s AND %s AND (%s))",
			ident(j), tRel, ident(t), ident(t, "_pk"), ident(j), ident(j), ontArg, ident(j), ident(alias, "_pk"), ident(j), tgtArg, live, sub), nil
	}
	if isManyToMany(rl.lt) {
		self, other := "from_pk", "to_pk"
		if !rl.fromSide {
			self, other = other, self
		}
		j := b.alias()
		linkOrgCond := ""
		if b.orgID != "" {
			linkOrgCond = ident(j, "_org_id") + " = " + b.raw(b.orgID, "::text") + " AND "
		}
		return fmt.Sprintf("EXISTS (SELECT 1 FROM %s %s JOIN %s %s ON %s = %s WHERE %s%s = %s AND NOT %s AND %s AND (%s))",
			b.linkRelationFrom(rl.lt), ident(j), tRel, ident(t), ident(t, "_pk"), ident(j, other),
			linkOrgCond, ident(j, self), ident(alias, "_pk"), ident(j, "_deleted"), live, sub), nil
	}
	extraFrom, joinWhere, err := b.linkJoinCond(m, alias, rl, tm, t)
	if err != nil {
		return "", err
	}
	fromClause := fmt.Sprintf("%s %s", tRel, ident(t))
	if extraFrom != "" {
		fromClause = extraFrom + ", " + fromClause
	}
	return fmt.Sprintf("EXISTS (SELECT 1 FROM %s WHERE %s AND %s AND (%s))",
		fromClause, joinWhere, live, sub), nil
}

func (b *builder) derivedExpr(m *tableMeta, alias string, p *spec.Property, depth int) (string, error) {
	if depth > 4 {
		return "", fmt.Errorf("%w: derived property nesting exceeds limit on %s.%s", ErrInvalidQuery, m.ot.APIName, p.APIName)
	}
	d := p.Derived
	if d == nil {
		return "", fmt.Errorf("%w: %s.%s is not a derived property", ErrInvalidQuery, m.ot.APIName, p.APIName)
	}
	switch {
	case d.Select != nil:
		fromClause, whereClause, finalMeta, finalAlias, err := b.derivedHopJoin(m, alias, d.Select.Link)
		if err != nil {
			return "", err
		}
		valSQL, err := b.propExprAtDepth(finalMeta, finalAlias, d.Select.Property, depth+1)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(SELECT %s FROM %s WHERE %s LIMIT 1)", valSQL, fromClause, whereClause), nil

	case d.Aggregate != nil:
		fromClause, whereClause, finalMeta, finalAlias, edgeMeta, edgeAlias, err := b.derivedHopJoinWithEdge(m, alias, d.Aggregate.Link)
		if err != nil {
			return "", err
		}
		if w := d.Aggregate.Where; w != nil {
			var wc *Where
			if len(w.In) > 0 {
				wc = &Where{In: &InCmp{Field: w.Field, Values: w.In}}
			} else {
				wc = &Where{Eq: &Cmp{Field: w.Field, Value: w.Eq}}
			}
			wSQL, err := b.cond(finalMeta, finalAlias, wc, 0)
			if err != nil {
				return "", err
			}
			whereClause += " AND (" + wSQL + ")"
		}
		aggColExpr := func() (string, error) {
			if d.Aggregate.EdgeProperty != "" {
				if edgeMeta == nil || edgeAlias == "" {
					return "", fmt.Errorf("%w: link %q has no edge properties for derived.aggregate.edgeProperty", ErrInvalidQuery, d.Aggregate.Link)
				}
				colSQL, _, err := b.propExpr(edgeMeta, edgeAlias, d.Aggregate.EdgeProperty)
				return colSQL, err
			}
			return b.propExprAtDepth(finalMeta, finalAlias, d.Aggregate.Property, depth+1)
		}
		op := strings.ToLower(d.Aggregate.Op)
		switch op {
		case "count":
			aggArg := "*"
			if d.Aggregate.Property != "" || d.Aggregate.EdgeProperty != "" {
				colSQL, err := aggColExpr()
				if err != nil {
					return "", err
				}
				aggArg = colSQL
			}
			cast := "::bigint"
			if p.Type.Base == spec.TInteger {
				cast = "::integer"
			}
			return fmt.Sprintf("COALESCE((SELECT count(%s) FROM %s WHERE %s), 0)%s", aggArg, fromClause, whereClause, cast), nil
		case "sum", "avg", "min", "max":
			colSQL, err := aggColExpr()
			if err != nil {
				return "", err
			}
			cast := ""
			switch p.Type.Base {
			case spec.TInteger:
				cast = "::integer"
			case spec.TLong:
				cast = "::bigint"
			case spec.TDouble:
				cast = "::double precision"
			case spec.TDecimal:
				cast = "::numeric"
			}
			return fmt.Sprintf("(SELECT (%s(%s))%s FROM %s WHERE %s)", op, colSQL, cast, fromClause, whereClause), nil
		default:
			return "", fmt.Errorf("%w: unsupported derived aggregate op %q", ErrInvalidQuery, op)
		}

	case d.Expr != nil:
		return b.compileDerivedExprSQL(m, alias, p, d.Expr, depth)
	}
	return "", fmt.Errorf("%w: empty derived spec on %s.%s", ErrInvalidQuery, m.ot.APIName, p.APIName)
}

func (b *builder) compileDerivedExprSQL(m *tableMeta, alias string, p *spec.Property, expr *spec.DerivedExpr, depth int) (string, error) {
	op := strings.ToLower(strings.TrimSpace(expr.Op))
	evalArg := func(arg spec.DerivedOperand, litOp string) (string, error) {
		if arg.Property != "" {
			s, err := b.propExprAtDepth(m, alias, arg.Property, depth+1)
			if err != nil {
				return "", err
			}
			return "(" + s + ")", nil
		}
		return b.derivedLiteral(p, litOp, arg.Literal)
	}
	numericCast := func(base spec.BaseType) string {
		switch base {
		case spec.TInteger:
			return "::integer"
		case spec.TLong:
			return "::bigint"
		case spec.TDouble:
			return "::double precision"
		case spec.TDecimal:
			return "::numeric"
		default:
			return ""
		}
	}

	if op == "case" {
		if len(expr.Cases) == 0 {
			return "", fmt.Errorf("%w: case derived expr requires at least one branch", ErrInvalidQuery)
		}
		var sb strings.Builder
		sb.WriteString("(CASE")
		for _, br := range expr.Cases {
			wp := m.ot.Properties[br.When.Property]
			if wp == nil {
				return "", fmt.Errorf("%w: unknown case condition property %s.%s", ErrInvalidQuery, m.ot.APIName, br.When.Property)
			}
			lhs, err := b.propExprAtDepth(m, alias, br.When.Property, depth+1)
			if err != nil {
				return "", err
			}
			cop := strings.ToLower(strings.TrimSpace(br.When.Op))
			if cop == "" {
				cop = "eq"
			}
			var condSQL string
			switch cop {
			case "eq", "neq", "gt", "gte", "lt", "lte":
				rhs, err := b.bind(wp, br.When.Value)
				if err != nil {
					return "", err
				}
				sqlOp := map[string]string{"eq": "=", "neq": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[cop]
				condSQL = fmt.Sprintf("(%s) %s %s", lhs, sqlOp, rhs)
			case "in":
				vals := make([]string, 0, len(br.When.Values))
				for _, v := range br.When.Values {
					bs, err := b.bind(wp, v)
					if err != nil {
						return "", err
					}
					vals = append(vals, bs)
				}
				condSQL = fmt.Sprintf("(%s) IN (%s)", lhs, strings.Join(vals, ", "))
			case "isnull":
				condSQL = fmt.Sprintf("(%s) IS NULL", lhs)
			case "isnotnull":
				condSQL = fmt.Sprintf("(%s) IS NOT NULL", lhs)
			default:
				return "", fmt.Errorf("%w: unsupported case when op %q", ErrInvalidQuery, br.When.Op)
			}
			thenSQL, err := evalArg(br.Then, "case")
			if err != nil {
				return "", err
			}
			sb.WriteString(" WHEN ")
			sb.WriteString(condSQL)
			sb.WriteString(" THEN ")
			sb.WriteString(thenSQL)
		}
		if expr.Else != nil {
			elseSQL, err := evalArg(*expr.Else, "case")
			if err != nil {
				return "", err
			}
			sb.WriteString(" ELSE ")
			sb.WriteString(elseSQL)
		}
		sb.WriteString(" END)")
		return sb.String(), nil
	}

	args := make([]string, 0, len(expr.Args))
	for i, arg := range expr.Args {
		litOp := op
		if op == "dateadd" && i == 1 {
			litOp = "add"
		}
		s, err := evalArg(arg, litOp)
		if err != nil {
			return "", err
		}
		args = append(args, s)
	}
	switch op {
	case "add":
		return "(" + strings.Join(args, " + ") + ")", nil
	case "sub":
		return "(" + args[0] + " - " + args[1] + ")", nil
	case "mul":
		return "(" + strings.Join(args, " * ") + ")", nil
	case "div":
		return fmt.Sprintf("(CASE WHEN %s = 0 THEN NULL ELSE (%s::double precision / %s) END)", args[1], args[0], args[1]), nil
	case "concat":
		return "concat(" + strings.Join(args, ", ") + ")", nil
	case "coalesce":
		return "COALESCE(" + strings.Join(args, ", ") + ")", nil
	case "abs":
		return fmt.Sprintf("(ABS(%s))%s", args[0], numericCast(p.Type.Base)), nil
	case "round":
		if len(args) == 2 {
			return fmt.Sprintf("(ROUND((%s)::numeric, (%s)::integer))%s", args[0], args[1], numericCast(p.Type.Base)), nil
		}
		return fmt.Sprintf("(ROUND((%s)::numeric))%s", args[0], numericCast(p.Type.Base)), nil
	case "datediff":
		div := 86400.0
		switch strings.ToLower(strings.TrimSpace(expr.Unit)) {
		case "second":
			div = 1.0
		case "minute":
			div = 60.0
		case "hour":
			div = 3600.0
		}
		return fmt.Sprintf("((EXTRACT(EPOCH FROM ((%s)::timestamptz - (%s)::timestamptz)) / %g))%s",
			args[0], args[1], div, numericCast(p.Type.Base)), nil
	case "dateadd":
		unit := "day"
		switch strings.ToLower(strings.TrimSpace(expr.Unit)) {
		case "second", "minute", "hour", "day":
			unit = strings.ToLower(strings.TrimSpace(expr.Unit))
		}
		cast := "::timestamptz"
		if p.Type.Base == spec.TDate {
			cast = "::date"
		}
		return fmt.Sprintf("(((%s)::timestamptz + ((%s)::double precision * INTERVAL '1 %s')))%s",
			args[0], args[1], unit, cast), nil
	case "least":
		return "LEAST(" + strings.Join(args, ", ") + ")", nil
	case "greatest":
		return "GREATEST(" + strings.Join(args, ", ") + ")", nil
	case "nullif":
		return fmt.Sprintf("NULLIF(%s, %s)", args[0], args[1]), nil
	default:
		return "", fmt.Errorf("%w: unsupported derived expr op %q", ErrInvalidQuery, op)
	}
}

func (b *builder) propExprAtDepth(m *tableMeta, alias, field string, depth int) (string, error) {
	if c, ok := m.byProp[field]; ok {
		if !b.inPolicyExpr {
			b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: field})
		}
		return b.maskedColSQL(m, alias, c.prop, ident(alias, c.name))
	}
	if p := m.ot.Properties[field]; p != nil && p.IsFunctionDerived() {
		return "", fmt.Errorf("%w: %s.%s", ErrFunctionDerivedNotQueryable, m.ot.APIName, field)
	}
	if p := m.ot.Properties[field]; p != nil && p.IsDerived() {
		b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: field})
		return b.derivedExpr(m, alias, p, depth)
	}
	return "", fmt.Errorf("%w: unknown property %s.%s", ErrInvalidQuery, m.ot.APIName, field)
}

func (b *builder) derivedLiteral(targetProp *spec.Property, op string, lit any) (string, error) {
	switch op {
	case "concat":
		return b.raw(fmt.Sprint(lit), "::text"), nil
	case "coalesce", "case", "least", "greatest", "nullif":
		return b.bind(targetProp, lit)
	case "datediff", "dateadd":
		if s, ok := lit.(string); ok {
			return b.raw(s, "::timestamptz"), nil
		}
		return "", fmt.Errorf("%w: invalid date literal %v", ErrInvalidQuery, lit)
	}
	if n, ok := toInt64(lit); ok {
		return b.raw(n, "::bigint"), nil
	}
	if f, ok := toFloat64(lit); ok {
		return b.raw(f, "::double precision"), nil
	}
	return "", fmt.Errorf("%w: invalid arithmetic literal %v", ErrInvalidQuery, lit)
}

func (b *builder) derivedHopJoin(rootMeta *tableMeta, rootAlias, linkPath string) (fromClause, whereClause string, finalMeta *tableMeta, finalAlias string, err error) {
	fromClause, whereClause, finalMeta, finalAlias, _, _, err = b.derivedHopJoinWithEdge(rootMeta, rootAlias, linkPath)
	return fromClause, whereClause, finalMeta, finalAlias, err
}

func (b *builder) derivedHopJoinWithEdge(rootMeta *tableMeta, rootAlias, linkPath string) (fromClause, whereClause string, finalMeta *tableMeta, finalAlias string, lastEdgeMeta *tableMeta, lastEdgeAlias string, err error) {
	hops := strings.Split(linkPath, ".")
	var froms, wheres []string
	curMeta, curAlias := rootMeta, rootAlias
	for _, hop := range hops {
		rl, rerr := resolveLink(b.ont, curMeta.ot.APIName, hop)
		if rerr != nil {
			return "", "", nil, "", nil, "", rerr
		}
		var tm *tableMeta
		var merr error
		if rl.lt != nil && rl.lt.IsCrossOntology() {
			tm, merr = b.resolveFederatedMeta(rl.lt.TargetOntology, rl.target)
		} else {
			tm, merr = meta(b.ont, rl.target)
		}
		if merr != nil {
			return "", "", nil, "", nil, "", merr
		}
		tRel, terr := b.relationFrom(tm)
		if terr != nil {
			return "", "", nil, "", nil, "", terr
		}
		tAlias := b.alias()
		extraFrom, joinWhere, em, ea, jerr := b.linkJoinCondWithEdge(curMeta, curAlias, rl, tm, tAlias, nil)
		if jerr != nil {
			return "", "", nil, "", nil, "", jerr
		}
		if extraFrom != "" {
			froms = append(froms, extraFrom)
		}
		froms = append(froms, fmt.Sprintf("%s %s", tRel, ident(tAlias)))
		wheres = append(wheres, joinWhere, "NOT "+ident(tAlias, "_deleted"))
		acc, aerr := b.accessCond(tm, tAlias)
		if aerr != nil {
			return "", "", nil, "", nil, "", aerr
		}
		if acc != "TRUE" {
			wheres = append(wheres, "("+acc+")")
		}
		curMeta, curAlias = tm, tAlias
		lastEdgeMeta, lastEdgeAlias = em, ea
	}
	return strings.Join(froms, ", "), strings.Join(wheres, " AND "), curMeta, curAlias, lastEdgeMeta, lastEdgeAlias, nil
}

// CompileSearchSQL builds the parameterized SQL statement for SearchQuery (exported for SQL plan unit tests).
func CompileSearchSQL(ont *spec.CompiledOntology, typ string, q SearchQuery) (string, []any, func(func(...any) error) (*Object, error), int, error) {
	return CompileSearchSQLWithOverlay(ont, typ, q, nil)
}

// CompileSearchSQLWithOverlay builds the parameterized SQL statement for SearchQuery with an optional ScenarioOverlay.
func CompileSearchSQLWithOverlay(ont *spec.CompiledOntology, typ string, q SearchQuery, ov *ScenarioOverlay) (string, []any, func(func(...any) error) (*Object, error), int, error) {
	limit := searchLimit(q.Limit)
	sql, args, scan, err := compileSearchSQL(context.Background(), ont, typ, q, q.After.Ranges(false, nil)[0], limit+1, ov)
	return sql, args, scan, limit, err
}

// compileSearchSQL builds the statement that reads at most rows of the objects that q selects in the range r after its
// position.
func compileSearchSQL(ctx context.Context, ont *spec.CompiledOntology, typ string, q SearchQuery, r KeyRange, rows int, ov *ScenarioOverlay) (string, []any, func(func(...any) error) (*Object, error), error) {
	m, err := meta(ont, typ)
	if err != nil {
		return "", nil, nil, err
	}
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return "", nil, nil, err
	}
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	rel, err := b.relationFrom(m)
	if err != nil {
		return "", nil, nil, err
	}
	sel, scanObject, err := b.selectObjectList(m, "t0")
	if err != nil {
		return "", nil, nil, err
	}
	where, err := b.searchCond(m, "t0", q)
	if err != nil {
		return "", nil, nil, err
	}
	keys, err := b.sortKeys(m, "t0", q.OrderBy)
	if err != nil {
		return "", nil, nil, err
	}
	pk := ident("t0", "_pk")
	if after := b.rangeCond(keys, "", pk, q.After, r); after != "TRUE" {
		where += " AND " + after
	}
	scan := func(scan func(dest ...any) error) (*Object, error) {
		values := make([]*string, len(keys))
		o, err := scanObject(func(dest ...any) error {
			for i := range values {
				dest = append(dest, &values[i])
			}
			return scan(dest...)
		})
		if err != nil {
			return nil, err
		}
		o.Position = &Position{Keys: values, PK: o.Ref.PK}
		return o, nil
	}
	sql := fmt.Sprintf(`SELECT %s%s FROM %s %s%s WHERE %s ORDER BY %s LIMIT %d`,
		sel, keyTexts(keys), rel, ident("t0"), b.linkedJoinsSQL(), where, orderSQL(keys, "", pk), rows)
	return sql, b.args, scan, nil
}

// searchCond is the condition of the live objects q selects for the caller.
func (b *builder) searchCond(m *tableMeta, alias string, q SearchQuery) (string, error) {
	where, err := b.cond(m, alias, q.Where, 0)
	if err != nil {
		return "", err
	}
	if q.RestrictPKs != nil {
		where = "(" + where + ") AND " + ident(alias, "_pk") + " = ANY(" + b.raw(q.RestrictPKs, "::text[]") + ")"
	}
	if q.Scope != nil {
		sc, err := b.scopeCond(m, alias, *q.Scope)
		if err != nil {
			return "", err
		}
		where = "(" + where + ") AND (" + sc + ")"
	}
	if mandatory, err := b.mandatoryCond(m, alias); err != nil {
		return "", err
	} else if mandatory != "TRUE" {
		where = "(" + where + ") AND (" + mandatory + ")"
	}
	if q.RestrictPKs == nil && q.Scope == nil {
		if vc, err := b.visCond(m, alias); err != nil {
			return "", err
		} else if vc != "TRUE" {
			where = "(" + where + ") AND (" + vc + ")"
		}
	}
	return fmt.Sprintf("NOT %s AND (%s)", ident(alias, "_deleted"), where), nil
}

// CompileKeysSQL builds a statement that selects the primary keys, as column pk, of all objects q selects, for use
// inside another statement. The order, position and limit of q do not apply.
func CompileKeysSQL(ctx context.Context, ont *spec.CompiledOntology, typ string, q SearchQuery) (string, []any, error) {
	m, err := meta(ont, typ)
	if err != nil {
		return "", nil, err
	}
	b := newBuilder(ctx, ont, q.Vis)
	rel, err := b.relationFrom(m)
	if err != nil {
		return "", nil, err
	}
	where, err := b.searchCond(m, "t0", q)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf(`SELECT %s AS pk FROM %s %s WHERE %s`, ident("t0", "_pk"), rel, ident("t0"), where), b.args, nil
}

func buildMetricSelect(b *builder, resolveProp func(field string) (string, *spec.Property, error), groupBy []string, groupBuckets []GroupBucket, reqMetrics []Metric) (sel []string, groups []groupCol, metrics []metricCol, err error) {
	if len(reqMetrics) == 0 {
		reqMetrics = []Metric{{Op: "count"}}
	}
	if hasGeohashBucket(groupBuckets) {
		hasCount := false
		for _, mt := range reqMetrics {
			if MetricName(mt) == "count" {
				hasCount = true
				break
			}
		}
		if !hasCount {
			reqMetrics = append([]Metric{{Op: "count", Name: "count"}}, reqMetrics...)
		}
	}
	seenGroup := map[string]bool{}
	for _, g := range groupBy {
		colSQL, prop, gerr := resolveProp(g)
		if gerr != nil {
			return nil, nil, nil, gerr
		}
		key := g
		if key == "" {
			key = prop.APIName
		}
		if seenGroup[key] {
			return nil, nil, nil, fmt.Errorf("%w: duplicate groupBy key %q", ErrInvalidQuery, key)
		}
		seenGroup[key] = true
		groups = append(groups, groupCol{key: key, prop: prop})
		sel = append(sel, exprCastForRead(colSQL, prop))
	}
	for _, gb := range groupBuckets {
		expr, gc, gerr := compileGroupBucketSQL(b, resolveProp, gb)
		if gerr != nil {
			return nil, nil, nil, gerr
		}
		if seenGroup[gc.key] {
			return nil, nil, nil, fmt.Errorf("%w: duplicate groupBy key %q", ErrInvalidQuery, gc.key)
		}
		seenGroup[gc.key] = true
		groups = append(groups, gc)
		sel = append(sel, expr)
	}
	seen := map[string]bool{}
	for _, mt := range reqMetrics {
		name := MetricName(mt)
		if seen[name] {
			return nil, nil, nil, fmt.Errorf("%w: duplicate metric name %q", ErrInvalidQuery, name)
		}
		seen[name] = true
		op := strings.ToLower(strings.TrimSpace(mt.Op))
		mc := metricCol{name: name, op: op}
		var expr string
		if p, isPct, perr := ResolvePercentile(mt); isPct {
			if perr != nil {
				return nil, nil, nil, perr
			}
			if mt.Field == "" {
				return nil, nil, nil, fmt.Errorf("%w: %s needs a field", ErrInvalidQuery, op)
			}
			colSQL, prop, cerr := resolveProp(mt.Field)
			if cerr != nil {
				return nil, nil, nil, cerr
			}
			if !numeric(prop.Type.Base) {
				return nil, nil, nil, fmt.Errorf("%w: %s needs a numeric field, %s is %s", ErrInvalidQuery, op, mt.Field, prop.Type)
			}
			mc.prop = prop
			expr = fmt.Sprintf("percentile_cont(%s) WITHIN GROUP (ORDER BY (%s)::double precision)", b.raw(p, "::double precision"), colSQL)
		} else {
			switch op {
			case "count":
				expr = "count(*)"
				if mt.Field != "" {
					colSQL, _, cerr := resolveProp(mt.Field)
					if cerr != nil {
						return nil, nil, nil, cerr
					}
					expr = "count(" + colSQL + ")"
				}
			case "countdistinct", "distinct_count", "count_distinct":
				if mt.Field == "" {
					return nil, nil, nil, fmt.Errorf("%w: countDistinct needs a field", ErrInvalidQuery)
				}
				colSQL, prop, cerr := resolveProp(mt.Field)
				if cerr != nil {
					return nil, nil, nil, cerr
				}
				if prop.Type.Base == spec.TVector {
					return nil, nil, nil, fmt.Errorf("%w: countDistinct is not supported on vector field %s", ErrInvalidQuery, mt.Field)
				}
				expr = "count(DISTINCT " + colSQL + ")::bigint"
			case "sum", "avg", "min", "max":
				if mt.Field == "" {
					return nil, nil, nil, fmt.Errorf("%w: %s needs a field", ErrInvalidQuery, op)
				}
				colSQL, prop, cerr := resolveProp(mt.Field)
				if cerr != nil {
					return nil, nil, nil, cerr
				}
				mc.prop = prop
				base := prop.Type.Base
				if op == "sum" || op == "avg" {
					if !numeric(base) {
						return nil, nil, nil, fmt.Errorf("%w: %s needs a numeric field, %s is %s", ErrInvalidQuery, op, mt.Field, prop.Type)
					}
					cast := "::double precision"
					if base == spec.TDecimal {
						cast = "::text"
					}
					expr = op + "(" + colSQL + ")" + cast
				} else {
					if !orderable(base) {
						return nil, nil, nil, fmt.Errorf("%w: %s is not supported on %s (%s)", ErrInvalidQuery, op, mt.Field, prop.Type)
					}
					expr = op + "(" + colSQL + ")"
					if base == spec.TDecimal || base == spec.TDate {
						expr += "::text"
					}
				}
			default:
				return nil, nil, nil, fmt.Errorf("%w: unknown metric %q (count, countDistinct, sum, avg, min, max, percentile, p50, p90, p95, p99)", ErrInvalidQuery, mt.Op)
			}
		}
		metrics = append(metrics, mc)
		sel = append(sel, expr)
	}
	if ghIdx := geohashGroupIndex(groups); ghIdx >= 0 {
		ptGeom := groups[ghIdx].ptGeomSQL
		sel = append(sel,
			fmt.Sprintf("AVG(ST_Y(%s))::double precision", ptGeom),
			fmt.Sprintf("AVG(ST_X(%s))::double precision", ptGeom),
		)
	}
	return sel, groups, metrics, nil
}

// CompileAggregateSQL builds the parameterized SQL statement for AggQuery.
func CompileAggregateSQL(ont *spec.CompiledOntology, typ string, q AggQuery) (string, []any, []groupCol, []metricCol, int, error) {
	return CompileAggregateSQLWithOverlay(ont, typ, q, nil)
}

// CompileAggregateSQLWithOverlay builds the parameterized SQL statement for AggQuery with an optional ScenarioOverlay.
func CompileAggregateSQLWithOverlay(ont *spec.CompiledOntology, typ string, q AggQuery, ov *ScenarioOverlay) (string, []any, []groupCol, []metricCol, int, error) {
	return compileAggregateSQL(context.Background(), ont, typ, q, ov)
}

func compileAggregateSQL(ctx context.Context, ont *spec.CompiledOntology, typ string, q AggQuery, ov *ScenarioOverlay) (string, []any, []groupCol, []metricCol, int, error) {
	m, err := meta(ont, typ)
	if err != nil {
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
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	rel, err := b.relationFrom(m)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	where, err := b.cond(m, "t0", q.Where, 0)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	where = "NOT " + ident("t0", "_deleted") + " AND (" + where + ")"
	if q.RestrictPKs != nil {
		where += " AND " + ident("t0", "_pk") + " = ANY(" + b.raw(q.RestrictPKs, "::text[]") + ")"
	}
	if mandatory, err := b.mandatoryCond(m, "t0"); err != nil {
		return "", nil, nil, nil, 0, err
	} else if mandatory != "TRUE" {
		where += " AND (" + mandatory + ")"
	}
	sel, groups, metrics, err := buildMetricSelect(b, func(field string) (string, *spec.Property, error) {
		return b.propOrLinkedExpr(m, "t0", field)
	}, q.GroupBy, q.GroupByBuckets, q.Metrics)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	for _, nn := range geohashNonNullConds(groups) {
		where += " AND " + nn
	}
	from := rel + " " + ident("t0") + b.linkedJoinsSQL() + b.lateralJoinsSQL() + " WHERE " + where
	switch {
	case q.Scope != nil:
		useTableSplit := rel == m.ident && len(b.linkedJoinClauses) == 0 && len(b.lateralJoinClauses) == 0
		scopes, err := b.disjointScopes(m, "t0", *q.Scope, useTableSplit)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		for i, sc := range scopes {
			scopes[i] = from + " AND (" + sc + ")"
		}
		if from = scopes[0]; len(scopes) > 1 {
			every := "SELECT " + usedColumns(m, "t0", sel) + " FROM "
			from = "(" + every + strings.Join(scopes, " UNION ALL "+every) + ") " + ident("t0")
		}
	case q.RestrictPKs == nil:
		if vc, err := b.visCond(m, "t0"); err != nil {
			return "", nil, nil, nil, 0, err
		} else if vc != "TRUE" {
			from += " AND (" + vc + ")"
		}
	}
	clause := ""
	if len(groups) > 0 {
		pos := make([]string, len(groups))
		for i := range groups {
			pos[i] = fmt.Sprint(i + 1)
		}
		clause = " GROUP BY " + strings.Join(pos, ", ") + " ORDER BY " + strings.Join(pos, ", ")
	}
	sql := fmt.Sprintf(`SELECT %s FROM %s%s LIMIT %d`, strings.Join(sel, ", "), from, clause, limit+1)
	return sql, b.args, groups, metrics, limit, nil
}

// ---------- Interfaces v2: UNION ALL SQL Search & GroupBy Aggregate ----------

// InterfaceSearchQuery searches across all implementing types of an interface via UNION ALL.
type InterfaceSearchQuery struct {
	Types   []string
	Where   *Where
	OrderBy []OrderBy
	After   *Position // nil starts at the beginning
	Limit   int
	Vis     VisMap
}

// InterfaceAggQuery aggregates across all implementing types of an interface via UNION ALL (with GroupBy).
type InterfaceAggQuery struct {
	Types          []string
	Where          *Where
	GroupBy        []string
	GroupByBuckets []GroupBucket
	Metrics        []Metric
	Limit          int
	Vis            VisMap
}

func buildInterfaceUnionSQL(b *builder, it *spec.InterfaceType, types []string, w *Where) (string, error) {
	if len(types) == 0 {
		return "", fmt.Errorf("%w: interface %q has no implementing types", ErrInvalidQuery, it.APIName)
	}
	branches := make([]string, 0, len(types))
	for _, typ := range types {
		m, err := meta(b.ont, typ)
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
			b.raw(typ, "::text") + ` AS "_type"`,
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

// CompileInterfaceSearchSQL builds the UNION ALL query returning globally sorted (_type, _pk) pairs.
func CompileInterfaceSearchSQL(ont *spec.CompiledOntology, iface string, q InterfaceSearchQuery) (string, []any, int, error) {
	return CompileInterfaceSearchSQLWithOverlay(ont, iface, q, nil)
}

// CompileInterfaceSearchSQLWithOverlay builds the interface search SQL with an optional ScenarioOverlay.
func CompileInterfaceSearchSQLWithOverlay(ont *spec.CompiledOntology, iface string, q InterfaceSearchQuery, ov *ScenarioOverlay) (string, []any, int, error) {
	limit := searchLimit(q.Limit)
	sql, args, err := compileInterfaceSearchSQL(context.Background(), ont, iface, q, q.After.Ranges(true, nil)[0], limit+1, ov)
	return sql, args, limit, err
}

func compileInterfaceSearchSQL(ctx context.Context, ont *spec.CompiledOntology, iface string, q InterfaceSearchQuery, r KeyRange, rows int, ov *ScenarioOverlay) (string, []any, error) {
	it := ont.InterfaceTypes[iface]
	if it == nil {
		return "", nil, fmt.Errorf("%w: interface type %q", ErrUnknownType, iface)
	}
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return "", nil, err
	}
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	unionSQL, err := buildInterfaceUnionSQL(b, it, q.Types, q.Where)
	if err != nil {
		return "", nil, err
	}
	keys, err := interfaceSortKeys(it, "u", q.OrderBy)
	if err != nil {
		return "", nil, err
	}
	typ, pk := ident("u", "_type"), ident("u", "_pk")
	sql := fmt.Sprintf(`SELECT %s, %s%s FROM %s %s WHERE %s ORDER BY %s LIMIT %d`, typ, pk, keyTexts(keys),
		unionSQL, ident("u"), b.rangeCond(keys, typ, pk, q.After, r), orderSQL(keys, typ, pk), rows)
	return sql, b.args, nil
}

// InterfaceSearch executes a globally sorted UNION ALL search across iface's implementing types and hydrates full objects.
// next is the position that the following page continues after, nil when there is none.
func (s *Store) InterfaceSearch(ctx context.Context, ont *spec.CompiledOntology, iface string, q InterfaceSearchQuery) (objs []*Object, next *Position, err error) {
	refs, next, err := s.searchRefs(ctx, ont, q.Vis, q.After.Ranges(true, nil), q.Limit, len(q.OrderBy), func(vis VisMap, r KeyRange, rows int) (string, []any, error) {
		q.Vis = vis
		return compileInterfaceSearchSQL(ctx, ont, iface, q, r, rows, ScenarioOverlayFromContext(ctx))
	})
	if err != nil {
		return nil, nil, fmt.Errorf("interface search %s: %w", iface, err)
	}
	objs, err = s.hydrate(ctx, ont, refs, q.Vis)
	return objs, next, err
}

// searchRefs runs the statements that compile builds for the ranges until it has a page of object references. They
// select the type, the key and the sort values as text.
func (s *Store) searchRefs(ctx context.Context, ont *spec.CompiledOntology, vis VisMap, ranges []KeyRange, pageSize, sortValues int,
	compile func(vis VisMap, r KeyRange, rows int) (string, []any, error)) ([]ObjectRef, *Position, error) {
	limit := searchLimit(pageSize)
	var refs []ObjectRef
	var last *Position // of the last object on the page
	err := s.withQueryDB(ctx, func(db DB) error {
		vis, err := visByKeys(ctx, db, ont, vis)
		if err != nil {
			return err
		}
		for _, r := range ranges {
			sql, args, err := compile(vis, r, limit+1-len(refs))
			if err != nil {
				return err
			}
			rows, err := db.Query(ctx, sql, args...)
			if err != nil {
				return err
			}
			var ref ObjectRef
			values := make([]*string, sortValues)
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
		return nil, nil, err
	}
	if len(refs) <= limit {
		return refs, nil, nil
	}
	return refs[:limit], last, nil
}

// hydrate reads the objects that refs name, in the same order. Those gone in the meantime are left out.
func (s *Store) hydrate(ctx context.Context, ont *spec.CompiledOntology, refs []ObjectRef, vis VisMap) ([]*Object, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	found, err := s.GetManyScoped(ctx, ont, refs, vis)
	if err != nil {
		return nil, err
	}
	out := make([]*Object, 0, len(refs))
	for _, r := range refs {
		if o, ok := found[r]; ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// CompileInterfaceAggregateSQL builds a UNION ALL aggregation query supporting cross-type groupBy and weighted avg.
func CompileInterfaceAggregateSQL(ont *spec.CompiledOntology, iface string, q InterfaceAggQuery) (string, []any, []groupCol, []metricCol, int, error) {
	return CompileInterfaceAggregateSQLWithOverlay(ont, iface, q, nil)
}

// CompileInterfaceAggregateSQLWithOverlay builds a UNION ALL interface aggregation query with an optional ScenarioOverlay.
func CompileInterfaceAggregateSQLWithOverlay(ont *spec.CompiledOntology, iface string, q InterfaceAggQuery, ov *ScenarioOverlay) (string, []any, []groupCol, []metricCol, int, error) {
	return compileInterfaceAggregateSQL(context.Background(), ont, iface, q, ov)
}

func compileInterfaceAggregateSQL(ctx context.Context, ont *spec.CompiledOntology, iface string, q InterfaceAggQuery, ov *ScenarioOverlay) (string, []any, []groupCol, []metricCol, int, error) {
	it := ont.InterfaceTypes[iface]
	if it == nil {
		return "", nil, nil, nil, 0, fmt.Errorf("%w: interface type %q", ErrUnknownType, iface)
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
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	unionSQL, err := buildInterfaceUnionSQL(b, it, q.Types, q.Where)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	sel, groups, metrics, err := buildMetricSelect(b, func(field string) (string, *spec.Property, error) {
		ip, ok := it.Properties[field]
		if !ok {
			return "", nil, fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, field, iface)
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

// InterfaceAggregate executes a single-pass SQL UNION ALL aggregation across implementing types.
func (s *Store) InterfaceAggregate(ctx context.Context, ont *spec.CompiledOntology, iface string, q InterfaceAggQuery) ([]AggRow, bool, error) {
	res, more, err := s.aggregate(ctx, func(db DB) (_ string, _ []any, _ []groupCol, _ []metricCol, _ int, err error) {
		if q.Vis, err = visByKeys(ctx, db, ont, q.Vis); err != nil {
			return
		}
		return compileInterfaceAggregateSQL(ctx, ont, iface, q, ScenarioOverlayFromContext(ctx))
	})
	if err != nil {
		return nil, false, fmt.Errorf("interface aggregate %s: %w", iface, err)
	}
	return res, more, nil
}
