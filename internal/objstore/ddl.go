// Package objstore reads and writes materialized Ontology objects in PostgreSQL.
package objstore

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/spec"
)

// Schema is the PostgreSQL schema holding materialized object tables.
const Schema = "obj"

const maxIdentLen = 63

var systemColumns = []string{
	`"_org_id" TEXT NOT NULL DEFAULT 'default'`,
	`"_pk" TEXT NOT NULL`,
	`"_rid" TEXT NOT NULL`,
	`"_version" BIGINT NOT NULL DEFAULT 1`,
	`"_markings" TEXT[] NOT NULL DEFAULT '{}'`,
	`"_source_ts" TIMESTAMPTZ`,
	`"_edit_ts" TIMESTAMPTZ`,
	`"_edited_props" JSONB NOT NULL DEFAULT '{}'::jsonb`,
	`"_source_states" JSONB NOT NULL DEFAULT '{}'::jsonb`,
	`"_pipeline_ids" TEXT[] NOT NULL DEFAULT '{}'`,
	`"_pipeline_props" JSONB`,
	`"_unsourced_props" TEXT[] NOT NULL DEFAULT '{}'`,
	`"_deleted" BOOLEAN NOT NULL DEFAULT false`,
	`"_created_at" TIMESTAMPTZ NOT NULL DEFAULT now()`,
	`"_updated_at" TIMESTAMPTZ NOT NULL DEFAULT now()`,
}

func ident(parts ...string) string { return pgx.Identifier(parts).Sanitize() }

func splitTable(name string) (schema, table string) {
	if s, t, ok := strings.Cut(name, "."); ok {
		return s, t
	}
	return Schema, name
}

func tableIdent(name string) string {
	s, t := splitTable(name)
	return ident(s, t)
}

// ColumnName is the materialized column for a property (snake_case of its apiName).
// Note: spec.Property.Column is the column in the *source* table, not this one.
func ColumnName(p *spec.Property) string { return spec.ToSnake(p.APIName) }

// Stored reports whether a property is materialized in PostgreSQL (vectors live only in the search index,
// and derived properties are computed at query time).
func Stored(p *spec.Property) bool { return p.Type.Base != spec.TVector && !p.IsDerived() }

// PGType maps an ontology type to a PostgreSQL column type.
func PGType(t spec.TypeRef) (string, error) {
	switch t.Base {
	case spec.TString, spec.TAttachment:
		return "TEXT", nil
	case spec.TUUID:
		return "UUID", nil
	case spec.TInteger:
		return "INTEGER", nil
	case spec.TLong:
		return "BIGINT", nil
	case spec.TDouble:
		return "DOUBLE PRECISION", nil
	case spec.TDecimal:
		if t.Precision == 0 {
			return "NUMERIC", nil
		}
		return fmt.Sprintf("NUMERIC(%d,%d)", t.Precision, t.Scale), nil
	case spec.TBoolean:
		return "BOOLEAN", nil
	case spec.TDate:
		return "DATE", nil
	case spec.TTimestamp:
		return "TIMESTAMPTZ", nil
	case spec.TGeoPoint:
		return "GEOGRAPHY(Point, 4326)", nil
	case spec.TGeoShape:
		return "GEOMETRY(Geometry, 4326)", nil
	case spec.TArray, spec.TStruct, spec.TTimeSeries, spec.TMediaReference:
		return "JSONB", nil
	}
	return "", fmt.Errorf("type %s is not stored in PostgreSQL", t)
}

// LinkTableName is the materialized table of a many-to-many link type.
func LinkTableName(lt *spec.LinkType) string {
	if lt != nil && lt.TableName != "" {
		return lt.TableName
	}
	return Schema + ".link_" + spec.ToSnake(lt.APIName)
}

func isManyToMany(lt *spec.LinkType) bool { return lt.JoinTable != nil }

func indexName(table, col string) string {
	return namedIndex("ix", table, col)
}

func uniqueIndexName(table, col string) string {
	return namedIndex("ux", table, col)
}

func namedIndex(prefix, table, col string) string {
	name := prefix + "_" + table + "_" + col
	if len(name) <= maxIdentLen {
		return name
	}
	sum := sha1.Sum([]byte(name))
	return name[:maxIdentLen-9] + "_" + hex.EncodeToString(sum[:4])
}

// createIndexIfMissing runs create only when the index does not exist. CREATE INDEX IF NOT EXISTS alone locks the table
// against writes before it looks, so that every publish would wait for running writers and stop the next ones.
func createIndexIfMissing(table, index, create string) string {
	schema, _ := splitTable(table)
	return fmt.Sprintf(`DO $$ BEGIN IF to_regclass(%s) IS NULL THEN %s; END IF; END $$`, sqlLiteral(ident(schema, index)), create)
}

// Index is a declared index of an object type (spec.ObjectIndex) as it exists in the database.
type Index struct {
	Name       string
	ObjectType string
	Table      string // with its schema
	Declared   spec.ObjectIndex
	// Create builds the index while the table stays writable. It must run outside a transaction, and leaves an invalid
	// index behind when it fails.
	Create string
}

// DropIndex removes an index while the table stays writable. It must run outside a transaction.
func DropIndex(name string) string {
	return "DROP INDEX CONCURRENTLY IF EXISTS " + ident(Schema, name)
}

// DeclaredIndexes returns the indexes that the object types of ont declare. They are not part of PlanDDL, because
// building one can take long and cannot be done in the transaction of a publish.
//
// An index holds the objects in the order of a search: the organization, the declared fields with NULLs last, and the
// primary key, which ends every order. It includes the markings, which every caller is checked against, so that a query
// which needs only fields of the index does not read the table. Its name contains a hash of the definition, so a changed
// one gets another name.
func DeclaredIndexes(ont *spec.CompiledOntology) ([]Index, error) {
	var out []Index
	for _, name := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[name]
		if !ot.HasMaterializedTable() {
			continue
		}
		_, table := splitTable(ot.TableName)
		for _, ix := range ot.Indexes {
			var cols []string
			if ot.TenantScope.Effective() != spec.TenantScopeShared {
				cols = append(cols, ident("_org_id"))
			}
			id := "qx_" + table
			for _, f := range ix.Fields {
				p := ot.Properties[f.Field]
				if p == nil || !Stored(p) {
					return nil, fmt.Errorf("%s: index on unknown or computed property %q", name, f.Field)
				}
				cols = append(cols, sortKey{expr: ident(ColumnName(p)), desc: f.Descending()}.orderSQL())
				id += "_" + ColumnName(p)
			}
			on := fmt.Sprintf(`%s (%s) INCLUDE ("_markings") WHERE NOT "_deleted"`, tableIdent(ot.TableName), strings.Join(append(cols, ident("_pk")), ", "))
			sum := sha1.Sum([]byte(on))
			id = id[:min(len(id), maxIdentLen-9)] + "_" + hex.EncodeToString(sum[:4])
			out = append(out, Index{Name: id, ObjectType: name, Table: ot.TableName, Declared: ix,
				Create: "CREATE INDEX CONCURRENTLY " + ident(id) + " ON " + on})
		}
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// storedColumns returns (property, column) pairs in declaration order, rejecting column collisions.
func storedColumns(ot *spec.ObjectType) ([]column, error) {
	seen := map[string]string{}
	var cols []column
	for _, name := range ot.PropertyOrder {
		p := ot.Properties[name]
		if !Stored(p) {
			continue
		}
		col := ColumnName(p)
		if other, dup := seen[col]; dup {
			return nil, fmt.Errorf("%s: properties %q and %q both map to column %q", ot.APIName, other, name, col)
		}
		seen[col] = name
		cols = append(cols, column{prop: p, name: col})
	}
	return cols, nil
}

// columnDef is the definition of c in CREATE TABLE and ADD COLUMN.
func columnDef(c column) (string, error) {
	typ, err := PGType(c.prop.Type)
	if err != nil {
		return "", err
	}
	def := ident(c.name) + " " + typ
	if c.prop.Type.Base == spec.TGeoShape {
		def += fmt.Sprintf(" CHECK (%s IS NULL OR ST_IsValid(%s))", ident(c.name), ident(c.name))
	}
	return def, nil
}

// columnTypeConflictState is the SQLSTATE of the statements of addColumns that find a column of another type.
const columnTypeConflictState = "OC001"

// ColumnTypeConflict returns the message of a planned statement that failed because a table already has a column of
// another type than the new version needs.
func ColumnTypeConflict(err error) (string, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == columnTypeConflictState {
		return pe.Message, true
	}
	return "", false
}

// addColumns returns statements that add those of cols that the table of owner (an object or link type) lacks, and fail
// when one exists with another type. A table can have columns that the previous version does not tell of: those of
// removed properties, and those of other organizations, because its name does not contain the organization. The message
// therefore does not say what the existing type is.
func addColumns(table, owner string, cols []column) ([]string, error) {
	if len(cols) == 0 {
		return nil, nil
	}
	var adds, wanted []string
	for _, c := range cols {
		def, err := columnDef(c)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", owner, c.prop.APIName, err)
		}
		typ, err := PGType(c.prop.Type)
		if err != nil {
			return nil, err
		}
		adds = append(adds, "ADD COLUMN IF NOT EXISTS "+def)
		wanted = append(wanted, fmt.Sprintf("(%s, %s, %s)", sqlLiteral(c.name), sqlLiteral(catalogType(typ)),
			sqlLiteral(fmt.Sprintf("%s.%s (needs %s)", owner, c.prop.APIName, typ))))
	}
	return []string{
		fmt.Sprintf("ALTER TABLE %s %s", tableIdent(table), strings.Join(adds, ", ")),
		fmt.Sprintf(`DO $$
DECLARE conflicts TEXT;
BEGIN
  SELECT string_agg(w.property, ', ') INTO conflicts
  FROM (VALUES %s) AS w(name, type, property)
  JOIN pg_attribute a ON a.attrelid = to_regclass(%s) AND a.attname = w.name AND NOT a.attisdropped
  WHERE lower(format_type(a.atttypid, a.atttypmod)) <> w.type;
  IF conflicts IS NOT NULL THEN
    RAISE EXCEPTION USING ERRCODE = '%s',
      MESSAGE = 'the storage table already has a column of a different type for ' || conflicts || '; use another apiName or type for each of them';
  END IF;
END $$`, strings.Join(wanted, ", "), sqlLiteral(tableIdent(table)), columnTypeConflictState),
	}, nil
}

// catalogType is a type of PGType as format_type writes it, in lower case.
func catalogType(typ string) string {
	if typ == "TIMESTAMPTZ" {
		return "timestamp with time zone"
	}
	return strings.ToLower(strings.ReplaceAll(typ, ", ", ","))
}

func createObjectTable(ot *spec.ObjectType) (string, error) {
	cols, err := storedColumns(ot)
	if err != nil {
		return "", err
	}
	defs := append([]string(nil), systemColumns...)
	for _, c := range cols {
		def, err := columnDef(c)
		if err != nil {
			return "", fmt.Errorf("%s.%s: %w", ot.APIName, c.prop.APIName, err)
		}
		defs = append(defs, def)
	}
	defs = append(defs, `PRIMARY KEY ("_org_id", "_pk")`, `UNIQUE ("_org_id", "_rid")`)
	return fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n  %s\n)", tableIdent(ot.TableName), strings.Join(defs, ",\n  ")), nil
}

func rlsObjectTableDDL(ot *spec.ObjectType) []string {
	t := tableIdent(ot.TableName)
	_, tbl := splitTable(ot.TableName)
	stmts := []string{
		createIndexIfMissing(ot.TableName, indexName(tbl, "markings"),
			fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s USING GIN ("_markings")`, ident(indexName(tbl, "markings")), t)),
		fmt.Sprintf(`ALTER TABLE %s ENABLE ROW LEVEL SECURITY`, t),
		fmt.Sprintf(`ALTER TABLE %s FORCE ROW LEVEL SECURITY`, t),
		fmt.Sprintf(`DROP POLICY IF EXISTS tenant_isolation ON %s`, t),
		fmt.Sprintf(`DROP POLICY IF EXISTS tenant_select ON %s`, t),
		fmt.Sprintf(`DROP POLICY IF EXISTS tenant_write ON %s`, t),
	}
	if ot.TenantScope.Effective() == spec.TenantScopeShared {
		stmts = append(stmts,
			fmt.Sprintf(`CREATE POLICY tenant_select ON %s FOR SELECT USING (true)`, t),
			fmt.Sprintf(`CREATE POLICY tenant_write ON %s FOR ALL USING ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default')) WITH CHECK ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))`, t),
		)
	} else {
		stmts = append(stmts,
			fmt.Sprintf(`CREATE POLICY tenant_isolation ON %s USING ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default')) WITH CHECK ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))`, t),
		)
	}
	stmts = append(stmts, fmt.Sprintf(`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO onto_tenant_rls; END IF; END $$`, t))
	return stmts
}

func createLinkTable(lt *spec.LinkType) ([]string, error) {
	_, table := splitTable(LinkTableName(lt))
	t := tableIdent(LinkTableName(lt))
	cols := []string{
		`"_org_id" TEXT NOT NULL DEFAULT 'default'`,
		`"from_pk" TEXT NOT NULL`,
		`"to_pk" TEXT NOT NULL`,
		`"_source" TEXT NOT NULL CHECK ("_source" IN ('DATASOURCE','EDIT'))`,
		`"_deleted" BOOLEAN NOT NULL DEFAULT false`,
		`"_updated_at" TIMESTAMPTZ NOT NULL DEFAULT now()`,
		`"_edited_props" JSONB NOT NULL DEFAULT '{}'::jsonb`,
	}
	for _, pn := range lt.PropertyOrder {
		p := lt.Properties[pn]
		if p == nil || !Stored(p) {
			continue
		}
		def, err := columnDef(column{prop: p, name: ColumnName(p)})
		if err != nil {
			return nil, fmt.Errorf("link %s.%s: %w", lt.APIName, p.APIName, err)
		}
		cols = append(cols, def)
	}
	cols = append(cols, `PRIMARY KEY ("_org_id", "from_pk", "to_pk")`)
	return []string{
		fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (\n  %s\n)", t, strings.Join(cols, ",\n  ")),
		createIndexIfMissing(LinkTableName(lt), indexName(table, "to_pk"),
			fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s (\"_org_id\", %s)", ident(indexName(table, "to_pk")), t, ident("to_pk"))),
		fmt.Sprintf(`ALTER TABLE %s ENABLE ROW LEVEL SECURITY`, t),
		fmt.Sprintf(`ALTER TABLE %s FORCE ROW LEVEL SECURITY`, t),
		fmt.Sprintf(`DROP POLICY IF EXISTS tenant_isolation ON %s`, t),
		fmt.Sprintf(`CREATE POLICY tenant_isolation ON %s USING ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default')) WITH CHECK ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))`, t),
		fmt.Sprintf(`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO onto_tenant_rls; END IF; END $$`, t),
	}, nil
}

// linkDDL returns foreign-key indexes and many-to-many tables (all idempotent), plus additive edge-property columns.
func linkDDL(old, ont *spec.CompiledOntology) ([]string, error) {
	var stmts []string
	for _, name := range sortedKeys(ont.LinkTypes) {
		lt := ont.LinkTypes[name]
		if lt.IsVirtual() {
			continue
		}
		if isManyToMany(lt) {
			ltStmts, err := createLinkTable(lt)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, ltStmts...)
			// Ensure newly added edge properties are added to existing join tables cleanly.
			t := tableIdent(LinkTableName(lt))
			stmts = append(stmts, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS "_edited_props" JSONB NOT NULL DEFAULT '{}'::jsonb`, t))
			var prev *spec.LinkType
			if old != nil {
				prev = old.LinkTypes[name]
			}
			var added []column
			for _, pn := range lt.PropertyOrder {
				p := lt.Properties[pn]
				if p == nil || !Stored(p) {
					continue
				}
				if prev != nil && prev.Properties[pn] != nil {
					continue
				}
				added = append(added, column{prop: p, name: ColumnName(p)})
			}
			ltStmts, err = addColumns(LinkTableName(lt), lt.APIName, added)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, ltStmts...)
			continue
		}
		if lt.ViaObjectType != nil {
			midOT, ok := ont.ObjectTypes[lt.ViaObjectType.ObjectType]
			if !ok || !midOT.HasMaterializedTable() {
				continue
			}
			_, table := splitTable(midOT.TableName)
			for _, propName := range []string{lt.ViaObjectType.FromProperty, lt.ViaObjectType.ToProperty} {
				p := midOT.Properties[propName]
				if p == nil || !Stored(p) {
					continue
				}
				col := ColumnName(p)
				stmts = append(stmts, createIndexIfMissing(midOT.TableName, indexName(table, col), fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s (%s)",
					ident(indexName(table, col)), tableIdent(midOT.TableName), ident(col))))
			}
			continue
		}
		if lt.ForeignKey == nil {
			continue
		}
		ot, ok := ont.ObjectTypes[lt.ForeignKey.On]
		if !ok {
			return nil, fmt.Errorf("link %s: unknown object type %q", name, lt.ForeignKey.On)
		}
		if !ot.HasMaterializedTable() {
			continue
		}
		p, ok := ot.Properties[lt.ForeignKey.Property]
		if !ok {
			return nil, fmt.Errorf("link %s: unknown property %s.%s", name, ot.APIName, lt.ForeignKey.Property)
		}
		_, table := splitTable(ot.TableName)
		col := ColumnName(p)
		stmts = append(stmts, createIndexIfMissing(ot.TableName, indexName(table, col), fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s (%s)",
			ident(indexName(table, col)), tableIdent(ot.TableName), ident(col))))
	}
	return stmts, nil
}

// GenerateDDL returns idempotent statements creating all object tables, link tables and indexes.
func GenerateDDL(ont *spec.CompiledOntology) ([]string, error) {
	return PlanDDL(nil, ont)
}

// PlanDDL returns statements migrating the physical schema from old to new (old may be nil).
// Only additive changes are planned; a changed column type returns an error (needs a castProperty
// migration). Removed properties keep their column (soft delete, see Spec §5.3).
func PlanDDL(old, new *spec.CompiledOntology) ([]string, error) {
	return PlanDDLWith(old, new, nil)
}

// PlanDDLWith is PlanDDL for a publish that applies the given migrations (see
// spec.PlanMigrations): a renameProperty renames the column instead of adding an empty one, and a
// castProperty changes the column type. Every statement is idempotent.
func PlanDDLWith(old, new *spec.CompiledOntology, apply []spec.Migration) ([]string, error) {
	renamed := map[string]map[string]string{} // object type -> new property -> old property
	casts := map[string]map[string]bool{}
	castTimezones := map[string]map[string]string{}
	renamedTypes := map[string]string{} // new object type -> old object type
	for _, m := range apply {
		switch m.Type {
		case spec.MigRenameObjectType:
			if m.From != "" && m.To != "" {
				renamedTypes[m.To] = m.From
			}
		case spec.MigRenameProperty:
			if renamed[m.ObjectType] == nil {
				renamed[m.ObjectType] = map[string]string{}
			}
			renamed[m.ObjectType][m.To] = m.From
		case spec.MigCastProperty:
			if casts[m.ObjectType] == nil {
				casts[m.ObjectType] = map[string]bool{}
			}
			casts[m.ObjectType][m.Property] = true
			if tz := strings.TrimSpace(m.Timezone); tz != "" {
				if castTimezones[m.ObjectType] == nil {
					castTimezones[m.ObjectType] = map[string]string{}
				}
				castTimezones[m.ObjectType][m.Property] = tz
			}
		}
	}
	var stmts []string
	var spatialIndexes []string
	var uniqueIndexes []string
	needsPostGIS := false
	for _, name := range sortedKeys(new.ObjectTypes) {
		ot := new.ObjectTypes[name]
		if !ot.HasMaterializedTable() {
			continue
		}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || !Stored(p) {
				continue
			}
			_, tbl := splitTable(ot.TableName)
			col := ColumnName(p)
			if p.Type.Base == spec.TGeoPoint || p.Type.Base == spec.TGeoShape {
				needsPostGIS = true
				spatialIndexes = append(spatialIndexes, createIndexIfMissing(ot.TableName, indexName(tbl, col+"_gist"),
					fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s USING GIST (%s)", ident(indexName(tbl, col+"_gist")), tableIdent(ot.TableName), ident(col))))
			}
			if (p.Unique || p.CodeRule != "") && p.APIName != ot.PrimaryKey {
				uniqueIndexes = append(uniqueIndexes, createIndexIfMissing(ot.TableName, uniqueIndexName(tbl, col),
					fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s ("_org_id", %s) WHERE NOT "_deleted"`,
						ident(uniqueIndexName(tbl, col)), tableIdent(ot.TableName), ident(col))))
			}
		}
	}
	if needsPostGIS {
		stmts = append(stmts, "CREATE EXTENSION IF NOT EXISTS postgis")
	}
	stmts = append(stmts, "CREATE SCHEMA IF NOT EXISTS "+ident(Schema))
	stmts = append(stmts, fmt.Sprintf(`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN GRANT USAGE ON SCHEMA %s TO onto_tenant_rls; END IF; END $$`, ident(Schema)))
	for _, name := range sortedKeys(new.ObjectTypes) {
		ot := new.ObjectTypes[name]
		if !ot.HasMaterializedTable() {
			continue
		}
		var prev *spec.ObjectType
		if old != nil {
			if oldName, ok := renamedTypes[name]; ok && old.ObjectTypes[oldName] != nil && old.ObjectTypes[oldName].HasMaterializedTable() {
				prev = old.ObjectTypes[oldName]
			} else if old.ObjectTypes[name] != nil && old.ObjectTypes[name].HasMaterializedTable() {
				prev = old.ObjectTypes[name]
			}
		}
		if prev == nil {
			s, err := createObjectTable(ot)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, s)
			cols, err := storedColumns(ot)
			if err != nil {
				return nil, err
			}
			adds, err := addColumns(ot.TableName, name, cols) // the table may be there already
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, adds...)
			stmts = append(stmts, rlsObjectTableDDL(ot)...)
			continue
		}
		if prev.TableName != ot.TableName {
			return nil, fmt.Errorf("%s: table name changed from %s to %s", name, prev.TableName, ot.TableName)
		}
		cols, err := storedColumns(ot)
		if err != nil {
			return nil, err
		}
		var added []column
		for _, c := range cols {
			typ, err := PGType(c.prop.Type)
			if err != nil {
				return nil, err
			}
			pp, existed := prev.Properties[c.prop.APIName]
			if from, ok := renamed[name][c.prop.APIName]; ok && !existed {
				if fp := prev.Properties[from]; fp != nil && Stored(fp) {
					if oldCol := ColumnName(fp); oldCol != c.name {
						stmts = append(stmts, renameColumn(ot.TableName, oldCol, c.name))
					}
					pp, existed = fp, true
				}
			}
			if !existed || !Stored(pp) {
				added = append(added, c)
				continue
			}
			oldTyp, err := PGType(pp.Type)
			if err != nil {
				return nil, err
			}
			if oldTyp == typ {
				continue
			}
			if !casts[name][c.prop.APIName] {
				return nil, fmt.Errorf("%s.%s: column type change %s -> %s requires a castProperty migration",
					name, c.prop.APIName, oldTyp, typ)
			}
			if pp.Type.Base == spec.TDate && c.prop.Type.Base == spec.TTimestamp {
				tz := "UTC"
				if customTZ := strings.TrimSpace(castTimezones[name][c.prop.APIName]); customTZ != "" {
					tz = customTZ
				}
				schemaName, rawTable := splitTable(ot.TableName)
				tzLit := "'" + strings.ReplaceAll(tz, "'", "''") + "'"
				stmts = append(stmts, fmt.Sprintf(
					"DO $$ BEGIN IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = '%s' AND table_name = '%s' AND column_name = '%s' AND data_type = 'date') THEN ALTER TABLE %s ALTER COLUMN %s TYPE TIMESTAMPTZ USING ((%s::timestamp) AT TIME ZONE %s); END IF; END $$;",
					strings.ReplaceAll(schemaName, "'", "''"),
					strings.ReplaceAll(rawTable, "'", "''"),
					strings.ReplaceAll(c.name, "'", "''"),
					tableIdent(ot.TableName), ident(c.name), ident(c.name), tzLit,
				))
				continue
			}
			// Re-running the statement is harmless: casting a column to its own type is a no-op.
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s USING %s::%s",
				tableIdent(ot.TableName), ident(c.name), typ, ident(c.name), typ))
		}
		adds, err := addColumns(ot.TableName, name, added)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, adds...)
		if prev.TenantScope.Effective() != ot.TenantScope.Effective() {
			stmts = append(stmts, rlsObjectTableDDL(ot)...)
		}
		if ot.IsMultiDatasource() && !prev.IsMultiDatasource() {
			stmts = append(stmts, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS "_source_states" JSONB NOT NULL DEFAULT '{}'::jsonb`,
				tableIdent(ot.TableName)))
		}
	}
	links, err := linkDDL(old, new)
	if err != nil {
		return nil, err
	}
	stmts = append(stmts, spatialIndexes...)
	stmts = append(stmts, uniqueIndexes...)
	return append(stmts, links...), nil
}

// renameColumn renames a column only when the old one exists and the new one does not, so the
// statement is safe to run again (PostgreSQL has no RENAME COLUMN IF EXISTS).
func renameColumn(table, from, to string) string {
	schema, name := splitTable(table)
	return fmt.Sprintf(`DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = %[1]s AND table_name = %[2]s AND column_name = %[3]s)
     AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = %[1]s AND table_name = %[2]s AND column_name = %[4]s) THEN
    ALTER TABLE %[5]s RENAME COLUMN %[6]s TO %[7]s;
  END IF;
END $$`, sqlLiteral(schema), sqlLiteral(name), sqlLiteral(from), sqlLiteral(to), tableIdent(table), ident(from), ident(to))
}

func sqlLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
