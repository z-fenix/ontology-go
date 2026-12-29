package objstore

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// maxParentKeys is how many parent objects a permission may be spelled out as. Beyond it the parents stay a subquery.
const maxParentKeys = 10000

// withQueryDB is withReadDB for queries over many objects, which may take several statements: all of them see the same
// state. PostgreSQL plans each for its own parameters: a plan made for any would not know how many keys a list has, and
// takes several times as long on a large table.
func (s *Store) withQueryDB(ctx context.Context, fn func(db DB) error) error {
	pool, ok := s.db.(*pgxpool.Pool)
	if !ok {
		return fn(s.db)
	}
	return tenant.WithTxOptions(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_custom_plan`); err != nil {
			return err
		}
		return fn(tx)
	})
}

// rootByKeys applies byParentKeys to the permission of a query over typ, which is scope or, without any, that of vis.
func rootByKeys(ctx context.Context, db DB, ont *spec.CompiledOntology, typ string, pks []string, scope **RowScope, vis *VisMap) error {
	if *scope != nil {
		sc, err := byParentKeys(ctx, db, ont, **scope)
		*scope = &sc
		return err
	}
	access, ok := (*vis)[typ]
	if pks != nil || !ok || access.Scope == nil {
		return nil
	}
	own, err := visByKeys(ctx, db, ont, VisMap{typ: access})
	if err != nil {
		return err
	}
	*vis = maps.Clone(*vis)
	(*vis)[typ] = own[typ]
	return nil
}

// visByKeys applies byParentKeys to the permissions of all types, resolving cross-ontology
// VisMap entries ("<ontology>.<ObjectType>") against FederatedOntologiesFromContext when present.
func visByKeys(ctx context.Context, db DB, ont *spec.CompiledOntology, vis VisMap) (VisMap, error) {
	out := maps.Clone(vis)
	fedOnts := FederatedOntologiesFromContext(ctx)
	for typ, access := range out {
		if access.Scope == nil {
			continue
		}
		targetOnt := ont
		if ontName, _, hasDot := strings.Cut(typ, "."); hasDot {
			if f := fedOnts[ontName]; f != nil {
				targetOnt = f
			}
		}
		sc, err := byParentKeys(ctx, db, targetOnt, *access.Scope)
		if err != nil {
			return nil, err
		}
		access.Scope = &sc
		out[typ] = access
	}
	return out, nil
}

// byParentKeys looks up the parent objects that sc refers to and returns sc with their keys in place of the condition.
// PostgreSQL cannot use an index for "owned by the caller, or its parent is one that ..." and would read the whole
// table, while it can for "owned by the caller, or its parent is one of these".
func byParentKeys(ctx context.Context, db DB, ont *spec.CompiledOntology, sc RowScope) (RowScope, error) {
	each := func(list []RowScope) ([]RowScope, error) {
		out := make([]RowScope, len(list))
		for i, child := range list {
			var err error
			if out[i], err = byParentKeys(ctx, db, ont, child); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	var err error
	switch {
	case len(sc.Or) > 0:
		sc.Or, err = each(sc.Or)
	case len(sc.And) > 0:
		sc.And, err = each(sc.And)
	case sc.Not != nil:
		var not RowScope
		not, err = byParentKeys(ctx, db, ont, *sc.Not)
		sc.Not = &not
	case sc.Parent != nil:
		parent := *sc.Parent
		if parent.Pred, err = byParentKeys(ctx, db, ont, parent.Pred); err != nil {
			return sc, err
		}
		var keys []string
		if keys, err = parentKeys(ctx, db, ont, parent); err != nil {
			return sc, err
		}
		if len(keys) > maxParentKeys {
			return RowScope{Parent: &parent}, nil
		}
		return RowScope{PropIn: &PropInScope{Property: parent.FKProperty, Values: keys}}, nil
	}
	return sc, err
}

// parentKeys returns the keys of the parent objects that p accepts, at most one more than maxParentKeys.
func parentKeys(ctx context.Context, db DB, ont *spec.CompiledOntology, p ParentScope) ([]string, error) {
	sql, args, err := compileParentKeysSQL(ctx, ont, p)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("parents of type %s: %w", p.ParentType, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func compileParentKeysSQL(ctx context.Context, ont *spec.CompiledOntology, p ParentScope) (string, []any, error) {
	m, err := meta(ont, p.ParentType)
	if err != nil {
		return "", nil, err
	}
	b := newBuilder(ctx, ont, nil)
	rel, err := b.relationFrom(m)
	if err != nil {
		return "", nil, err
	}
	cond, err := b.scopeCond(m, "t0", p.Pred)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf(`SELECT %s FROM %s %s WHERE %sNOT %s AND (%s) LIMIT %d`, ident("t0", "_pk"), rel, ident("t0"),
		b.orgCond(m, "t0"), ident("t0", "_deleted"), cond, maxParentKeys+1), b.args, nil
}

// aggregate runs the statement that compile builds, in the transaction that compile may look things up in.
func (s *Store) aggregate(ctx context.Context, compile func(db DB) (string, []any, []groupCol, []metricCol, int, error)) (res []AggRow, more bool, err error) {
	err = s.withQueryDB(ctx, func(db DB) error {
		sql, args, groups, metrics, limit, err := compile(db)
		if err != nil {
			return err
		}
		rows, err := db.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		res, more, err = scanAggRows(rows, groups, metrics, limit)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return res, more, nil
}
