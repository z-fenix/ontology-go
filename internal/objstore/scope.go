package objstore

// PropInScope matches rows where stored scalar Property equals any of Values.
type PropInScope struct {
	Property string
	Values   []string
}

// PKInScope matches rows where _pk equals any of PKs.
type PKInScope struct {
	PKs []string
}

// ParentScope matches rows whose single-valued FKProperty points to a live ParentType row matching Pred.
type ParentScope struct {
	FKProperty string
	ParentType string
	Pred       RowScope
}

// RowScope is a relational row-level visibility predicate over an ObjectType's rows.
type RowScope struct {
	All    bool
	None   bool
	Or     []RowScope
	And    []RowScope
	Not    *RowScope
	PropIn *PropInScope
	PKIn   *PKInScope
	Parent *ParentScope
}

// TypeAccess defines the row-level SQL visibility restriction for one ObjectType during a query.
// Zero value (or All: true) imposes no restriction.
type TypeAccess struct {
	All   bool
	PKs   []string  // 1-phase ListObjects PK pushdown (non-nil empty slice matches nothing)
	Scope *RowScope // 2-phase relational scope pushdown (or virtual log audit filter)
}

// VisMap maps ObjectType apiName -> TypeAccess for multi-table / subquery visibility trimming.
type VisMap map[string]TypeAccess
