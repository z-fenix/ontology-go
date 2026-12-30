package objstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
)

// MissingColumn is a column that a stored property needs and that its object table does not have.
type MissingColumn struct {
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	Table      string `json:"table"` // with its schema
	Column     string `json:"column"`
}

// MissingColumns returns the columns of stored properties of ont that the object tables lack, as tx sees them now.
func MissingColumns(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology) ([]MissingColumn, error) {
	var needed []MissingColumn
	var schemas, tables, columns []string
	for _, name := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[name]
		if !ot.HasMaterializedTable() {
			continue
		}
		stored, err := storedColumns(ot)
		if err != nil {
			return nil, err
		}
		schema, table := splitTable(ot.TableName)
		for _, c := range stored {
			needed = append(needed, MissingColumn{ObjectType: name, Property: c.prop.APIName, Table: schema + "." + table, Column: c.name})
			schemas, tables, columns = append(schemas, schema), append(tables, table), append(columns, c.name)
		}
	}
	// Unlike information_schema, the catalog also shows columns that the current role has no privileges on. The type
	// name cuts long identifiers as CREATE TABLE does.
	rows, err := tx.Query(ctx, `
SELECT n.i FROM unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS n(schema_name, table_name, column_name, i)
WHERE NOT EXISTS (
  SELECT 1 FROM pg_catalog.pg_attribute a
  JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
  JOIN pg_catalog.pg_namespace s ON s.oid = c.relnamespace
  WHERE s.nspname = n.schema_name::name AND c.relname = n.table_name::name AND a.attname = n.column_name::name
    AND a.attnum > 0 AND NOT a.attisdropped)
ORDER BY n.i`, schemas, tables, columns)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (MissingColumn, error) {
		var i int
		if err := row.Scan(&i); err != nil {
			return MissingColumn{}, err
		}
		return needed[i-1], nil
	})
}
