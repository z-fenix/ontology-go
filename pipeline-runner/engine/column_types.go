package engine

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

// noColumns is the only column of a table whose source had neither rows nor columns.
const noColumns = "_empty"

// valueTypes returns the types that the values of a table have once they are read, for the columns where this is not
// text. Dates and times are read as text.
func valueTypes(ctx context.Context, db *sql.DB, table string) (map[string]string, error) {
	columns, err := columnsOf(ctx, db, table)
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, c := range columns {
		_, exact := decimalPlaces(c.typ)
		switch {
		case c.typ == "BOOLEAN":
			types[c.name] = "BOOLEAN"
		case c.typ == "DOUBLE", c.typ == "FLOAT", strings.HasPrefix(c.typ, "DECIMAL"):
			types[c.name] = "DOUBLE"
		case exact:
			types[c.name] = "BIGINT"
		}
	}
	return types, nil
}

// datasetTypes returns the columns of a dataset, and the types of their values where this is not text.
func datasetTypes(schema []DatasetSchemaField) (columns []string, types map[string]string) {
	types = map[string]string{}
	for _, f := range schema {
		columns = append(columns, f.Name)
		switch f.Type {
		case "boolean":
			types[f.Name] = "BOOLEAN"
		case "int", "long":
			types[f.Name] = "BIGINT"
		case "float", "double":
			types[f.Name] = "DOUBLE"
		}
	}
	return columns, types
}

// keepTypes gives the columns of table, which holds rows that were read from another one, the types that they have
// there. This is for columns without any value: they were created as text.
func keepTypes(ctx context.Context, db *sql.DB, from, table string, except ...string) error {
	types, err := valueTypes(ctx, db, from)
	if err != nil {
		return err
	}
	for _, name := range except {
		delete(types, name)
	}
	return setTypes(ctx, db, table, types)
}

// setTypes gives the columns of table that have no value the given types.
func setTypes(ctx context.Context, db *sql.DB, table string, types map[string]string) error {
	columns, err := columnsOf(ctx, db, table)
	if err != nil {
		return err
	}
	columns = slices.DeleteFunc(columns, func(c tableColumn) bool { return types[c.name] == "" || types[c.name] == c.typ })
	for _, c := range columns {
		var values int
		if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(%s) FROM %s`, qIdent(c.name), table)).Scan(&values); err != nil {
			return err
		}
		if values > 0 {
			continue
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN %s SET DATA TYPE %s USING NULL`, table, qIdent(c.name), types[c.name])); err != nil {
			return err
		}
	}
	return nil
}
