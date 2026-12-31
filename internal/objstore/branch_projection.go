package objstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

type mainCompiledCtxKey struct{}

// WithMainCompiled attaches the active main-branch compiled ontology to ctx so read queries
// executed against a non-main branch compiled ontology perform zero-DDL virtual projection
// for unmaterialized ObjectTypes, LinkTypes, and branch-only properties.
func WithMainCompiled(ctx context.Context, mainOnt *spec.CompiledOntology) context.Context {
	if mainOnt == nil {
		return ctx
	}
	return context.WithValue(ctx, mainCompiledCtxKey{}, mainOnt)
}

// MainCompiledFromContext returns the active main-branch compiled ontology attached to ctx, or nil.
func MainCompiledFromContext(ctx context.Context) *spec.CompiledOntology {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(mainCompiledCtxKey{}).(*spec.CompiledOntology)
	return v
}

// mainObjectType returns the physical ObjectType materialized on main, or (nil, false) when
// ot is a brand-new ObjectType that only exists on the branch (zero physical DDL yet).
func (b *builder) mainObjectType(ot *spec.ObjectType) (*spec.ObjectType, bool) {
	if b.mainOnt == nil {
		return ot, true
	}
	mainOT := b.mainOnt.ObjectTypes[ot.APIName]
	if mainOT == nil || mainOT.IsVirtual() || mainOT.IsVirtualTable() {
		return nil, false
	}
	return mainOT, true
}

// needsBranchProjection reports whether reading m on a non-main branch differs physically
// from main's materialized table schema.
func (b *builder) needsBranchProjection(m *tableMeta) bool {
	if b.mainOnt == nil {
		return false
	}
	mainOT, ok := b.mainObjectType(m.ot)
	if !ok {
		return true
	}
	if mainOT.TableName != m.ot.TableName {
		return true
	}
	for _, c := range m.cols {
		mp := mainOT.Properties[c.prop.APIName]
		if mp == nil || !Stored(mp) {
			return true
		}
		if ColumnName(mp) != c.name {
			return true
		}
		mTyp, err1 := PGType(mp.Type)
		bTyp, err2 := PGType(c.prop.Type)
		if err1 != nil || err2 != nil || mTyp != bTyp {
			return true
		}
	}
	return false
}

func isSafeWideningCast(fromPG, toPG string) bool {
	fromPG = strings.ToLower(strings.TrimSpace(fromPG))
	toPG = strings.ToLower(strings.TrimSpace(toPG))
	if toPG == "text" {
		return true
	}
	switch fromPG {
	case "integer", "int", "int4":
		return toPG == "bigint" || toPG == "int8" || toPG == "double precision" || toPG == "numeric"
	case "bigint", "int8":
		return toPG == "double precision" || toPG == "numeric"
	case "double precision", "float8":
		return toPG == "numeric"
	case "date":
		return toPG == "timestamptz" || toPG == "timestamp with time zone"
	}
	return false
}

// baselineColumnExpr emits the SELECT expression for column c when reading from main's physical table.
// Branch-only unmaterialized columns project as typed NULL; compatible widening changes cast safely.
func (b *builder) baselineColumnExpr(baseAlias string, mainOT *spec.ObjectType, c column) (string, error) {
	bTyp, err := PGType(c.prop.Type)
	if err != nil {
		return "", err
	}
	if mainOT == nil {
		return fmt.Sprintf("NULL::%s AS %s", bTyp, ident(c.name)), nil
	}
	mp := mainOT.Properties[c.prop.APIName]
	if mp == nil || !Stored(mp) {
		return fmt.Sprintf("NULL::%s AS %s", bTyp, ident(c.name)), nil
	}
	mCol := ColumnName(mp)
	mTyp, err := PGType(mp.Type)
	if err != nil {
		return "", err
	}
	if mTyp == bTyp {
		if mCol == c.name {
			return ident(baseAlias, mCol), nil
		}
		return fmt.Sprintf("%s AS %s", ident(baseAlias, mCol), ident(c.name)), nil
	}
	if isSafeWideningCast(mTyp, bTyp) {
		return fmt.Sprintf("(%s)::%s AS %s", ident(baseAlias, mCol), bTyp, ident(c.name)), nil
	}
	return fmt.Sprintf("NULL::%s AS %s", bTyp, ident(c.name)), nil
}

// emptyObjectRelationSQL builds a typed zero-row relation matching m's full column signature.
func (b *builder) emptyObjectRelationSQL(m *tableMeta) (string, error) {
	cols := []string{
		`NULL::text AS "_org_id"`,
		`NULL::text AS "_pk"`,
		`NULL::text AS "_rid"`,
		`0::bigint AS "_version"`,
		`'{}'::text[] AS "_markings"`,
		`'{}'::jsonb AS "_edited_props"`,
		`false AS "_deleted"`,
	}
	for _, c := range m.cols {
		pgTyp, err := PGType(c.prop.Type)
		if err != nil {
			return "", err
		}
		cols = append(cols, fmt.Sprintf("NULL::%s AS %s", pgTyp, ident(c.name)))
	}
	return "(SELECT " + strings.Join(cols, ", ") + " WHERE FALSE)", nil
}

// projectedBaseRelationSQL reads main's physical table while projecting branch-only columns as typed NULLs.
func (b *builder) projectedBaseRelationSQL(m *tableMeta, mainOT *spec.ObjectType) (string, error) {
	a := b.alias()
	cols := []string{
		ident(a, "_org_id"),
		ident(a, "_pk"),
		ident(a, "_rid"),
		ident(a, "_version"),
		ident(a, "_markings"),
		ident(a, "_edited_props"),
		ident(a, "_deleted"),
	}
	for _, c := range m.cols {
		expr, err := b.baselineColumnExpr(a, mainOT, c)
		if err != nil {
			return "", err
		}
		cols = append(cols, expr)
	}
	return fmt.Sprintf("(SELECT %s FROM %s %s)", strings.Join(cols, ", "), tableIdent(mainOT.TableName), ident(a)), nil
}

func (b *builder) mainLinkType(lt *spec.LinkType) (*spec.LinkType, bool) {
	if b.mainOnt == nil {
		return lt, true
	}
	mainLT := b.mainOnt.LinkTypes[lt.APIName]
	if mainLT == nil || mainLT.IsVirtual() || !isManyToMany(mainLT) {
		return nil, false
	}
	return mainLT, true
}

func (b *builder) emptyLinkRelationSQL(edgeProps []*spec.Property) string {
	cols := []string{
		`NULL::text AS "_org_id"`,
		`NULL::text AS "from_pk"`,
		`NULL::text AS "to_pk"`,
		`false AS "_deleted"`,
	}
	for _, ep := range edgeProps {
		pgTyp, _ := PGType(ep.Type)
		if pgTyp == "" {
			pgTyp = "text"
		}
		cols = append(cols, fmt.Sprintf("NULL::%s AS %s", pgTyp, ident(ColumnName(ep))))
	}
	return "(SELECT " + strings.Join(cols, ", ") + " WHERE FALSE)"
}

func (b *builder) linkEdgeBaseExpr(la string, mainLT *spec.LinkType, ep *spec.Property) string {
	colName := ColumnName(ep)
	pgTyp, _ := PGType(ep.Type)
	if pgTyp == "" {
		pgTyp = "text"
	}
	if mainLT == nil {
		return fmt.Sprintf("NULL::%s AS %s", pgTyp, ident(colName))
	}
	mp := mainLT.Properties[ep.APIName]
	if mp == nil || !Stored(mp) {
		return fmt.Sprintf("NULL::%s AS %s", pgTyp, ident(colName))
	}
	mCol := ColumnName(mp)
	mTyp, _ := PGType(mp.Type)
	if mTyp == pgTyp {
		if mCol == colName {
			return ident(la, mCol)
		}
		return fmt.Sprintf("%s AS %s", ident(la, mCol), ident(colName))
	}
	if isSafeWideningCast(mTyp, pgTyp) {
		return fmt.Sprintf("(%s)::%s AS %s", ident(la, mCol), pgTyp, ident(colName))
	}
	return fmt.Sprintf("NULL::%s AS %s", pgTyp, ident(colName))
}

func (b *builder) needsLinkBranchProjection(lt *spec.LinkType, edgeProps []*spec.Property) bool {
	if b.mainOnt == nil {
		return false
	}
	mainLT, ok := b.mainLinkType(lt)
	if !ok {
		return true
	}
	if LinkTableName(mainLT) != LinkTableName(lt) {
		return true
	}
	for _, ep := range edgeProps {
		mp := mainLT.Properties[ep.APIName]
		if mp == nil || !Stored(mp) || ColumnName(mp) != ColumnName(ep) {
			return true
		}
		mTyp, _ := PGType(mp.Type)
		bTyp, _ := PGType(ep.Type)
		if mTyp != bTyp {
			return true
		}
	}
	return false
}
