package objstore

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Sentinel errors; match with errors.Is.
var (
	ErrNotFound      = errors.New("object not found")
	ErrStale         = errors.New("stale object")
	ErrAlreadyExists = errors.New("object already exists")
	ErrInvalidEdit   = errors.New("invalid edit")
	ErrUnknownType   = errors.New("unknown type")
	ErrUnsupported   = errors.New("not supported")
	// ErrPKReuseForbidden accompanies ErrAlreadyExists when a CREATE names the primary key of a
	// deleted object and the object type sets pkReuse: forbid.
	ErrPKReuseForbidden = errors.New("the primary key of a deleted object cannot be reused")
)

// DB is satisfied by *pgxpool.Pool, *pgx.Conn and pgx.Tx.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// ObjectRef identifies an object by type apiName and primary key.
type ObjectRef struct{ Type, PK string }

func (r ObjectRef) String() string { return r.Type + "/" + r.PK }

// Object is a materialized object.
type Object struct {
	Ref         ObjectRef
	OrgID       string
	RID         string
	Version     int64
	Props       map[string]any // keyed by property apiName
	EdgeProps   map[string]any // transient joinTable link edge properties when returned by Links / LinksScoped
	Markings    []string       // instance-level CBAC markings ("_markings")
	EditedProps []string
	EditedAt    map[string]time.Time
	Deleted     bool
	// Position is where Search found the object in the requested order. Other reads leave it nil.
	Position *Position
}

// EditOp is the kind of an edit.
type EditOp string

const (
	OpCreate         EditOp = "CREATE"
	OpModify         EditOp = "MODIFY"
	OpCreateOrModify EditOp = "CREATE_OR_MODIFY"
	OpDelete         EditOp = "DELETE"
	OpLink           EditOp = "LINK"
	OpUpdateLink     EditOp = "UPDATE_LINK"
	OpUnlink         EditOp = "UNLINK"
)

// Edit is one change produced by an action.
type Edit struct {
	Op EditOp
	// Ref is the edited object (CREATE/MODIFY/DELETE) or the link's From-side object (LINK/UNLINK).
	Ref ObjectRef
	// Changes maps property apiName -> value (CREATE/MODIFY).
	Changes map[string]any
	// Markings optionally sets instance-level CBAC markings when SetMarkings is true (or on CREATE).
	Markings    []string
	SetMarkings bool
	// Restore marks a CREATE edit issued by Action Undo that resurrects a soft-deleted row even when pkReuse=forbid.
	Restore bool
	// ExpectedVersion enables optimistic locking: the version of the object that the edit changes (see EditedObject)
	// must still be this one. 0 disables it.
	ExpectedVersion int64
	// LinkType and Target (the To-side object) are used by LINK/UNLINK.
	LinkType string
	Target   ObjectRef
}

// EditError reports which edit of a batch failed.
type EditError struct {
	Index int
	Edit  Edit
	Err   error
}

func (e *EditError) Error() string {
	return fmt.Sprintf("edit #%d %s %s: %v", e.Index, e.Edit.Op, e.Edit.Ref, e.Err)
}

func (e *EditError) Unwrap() error { return e.Err }

// Filter is the minimal predicate set supported in S1 (AND of all conditions).
type Filter struct {
	Eq map[string]any
	In map[string][]any
}

// Page is keyset pagination ordered by primary key.
type Page struct {
	Size  int
	Token string
}

const (
	defaultPageSize = 100
	maxPageSize     = 1000
)

// Store reads and writes object tables.
type Store struct {
	db DB
	// CipherSealer encrypts plaintext values for Cipher-protected properties during datasource,
	// pipeline, and webhook-push ingestion so plaintext never reaches obj.*, edits.outbox, or history. current is
	// what is stored now, if anything; it is the answer when it holds plaintext already.
	CipherSealer func(ctx context.Context, channel, maskPattern, plaintext, current string) (string, error)
}

// New returns a Store using db for reads.
func New(db DB) *Store { return &Store{db: db} }

// Pool returns the underlying *pgxpool.Pool when backed by PostgreSQL, or nil otherwise.
func (s *Store) Pool() *pgxpool.Pool {
	if s == nil {
		return nil
	}
	pool, _ := s.db.(*pgxpool.Pool)
	return pool
}

// withReadDB executes fn against a tenant-RLS-scoped read-only transaction when backed by a *pgxpool.Pool,
// ensuring PostgreSQL `app.current_org_id` (and `SET LOCAL ROLE onto_tenant_rls` under strict RLS) is active
// on every object read. When backed by an existing pgx.Tx or test DB, it runs directly.
func (s *Store) withReadDB(ctx context.Context, fn func(db DB) error) error {
	if pool, ok := s.db.(*pgxpool.Pool); ok {
		return tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
			return fn(tx)
		})
	}
	return fn(s.db)
}

type column struct {
	prop *spec.Property
	name string
}

type tableMeta struct {
	ot           *spec.ObjectType
	ont          *spec.CompiledOntology // owning ontology when referencing a federated table
	ontName      string                 // owning ontology apiName when referencing a federated table
	visKey       string                 // VisMap lookup key (defaults to ot.APIName; "<ont>.<type>" for federated hops)
	overlay      *ScenarioOverlay       // optional per-table overlay for federated union queries
	ident        string
	cols         []column
	byProp       map[string]column
	jsonbElemCol string // non-empty inside elemMatch subqueries referencing jsonb_array_elements(...)
}

func meta(ont *spec.CompiledOntology, typ string) (*tableMeta, error) {
	ot, ok := ont.ObjectTypes[typ]
	if !ok {
		return nil, fmt.Errorf("%w: object type %q", ErrUnknownType, typ)
	}
	cols, err := storedColumns(ot)
	if err != nil {
		return nil, err
	}
	m := &tableMeta{ot: ot, ident: tableIdent(ot.TableName), cols: cols, byProp: make(map[string]column, len(cols))}
	for _, c := range cols {
		m.byProp[c.prop.APIName] = c
	}
	return m, nil
}

func (m *tableMeta) lookup(name string) (column, error) {
	if c, ok := m.byProp[name]; ok {
		return c, nil
	}
	if _, ok := m.ot.Properties[name]; ok {
		return column{}, fmt.Errorf("%w: property %q is not stored in the object table", ErrInvalidEdit, name)
	}
	return column{}, fmt.Errorf("%w: unknown property %q on %s", ErrInvalidEdit, name, m.ot.APIName)
}

// encrypted reports whether any property is stored as ciphertext.
func (m *tableMeta) encrypted() bool {
	return slices.ContainsFunc(m.cols, func(c column) bool { return c.prop.Cipher != nil })
}

func (m *tableMeta) selectList() string {
	parts := []string{`"_org_id"`, `"_pk"`, `"_rid"`, `"_version"`, `"_markings"`, `"_edited_props"::text`, `"_deleted"`}
	for _, c := range m.cols {
		parts = append(parts, selectExpr(c))
	}
	return strings.Join(parts, ", ")
}

func decodeEditedProps(raw string) ([]string, map[string]time.Time) {
	if raw == "" || raw == "{}" {
		return nil, map[string]time.Time{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || len(m) == 0 {
		return nil, map[string]time.Time{}
	}
	keys := make([]string, 0, len(m))
	at := make(map[string]time.Time, len(m))
	for k, v := range m {
		keys = append(keys, k)
		if s, ok := v.(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				at[k] = t.UTC()
				continue
			}
		}
		at[k] = time.Time{}
	}
	sort.Strings(keys)
	return keys, at
}

func (m *tableMeta) scan(scan func(dest ...any) error) (*Object, error) {
	o := &Object{Props: make(map[string]any, len(m.cols))}
	var rawEdited string
	vals := make([]any, len(m.cols))
	dest := []any{&o.OrgID, &o.Ref.PK, &o.RID, &o.Version, &o.Markings, &rawEdited, &o.Deleted}
	for i := range vals {
		dest = append(dest, &vals[i])
	}
	if err := scan(dest...); err != nil {
		return nil, err
	}
	o.EditedProps, o.EditedAt = decodeEditedProps(rawEdited)
	o.Ref.Type = m.ot.APIName
	for i, c := range m.cols {
		o.Props[c.prop.APIName] = decodeValue(c.prop, vals[i])
	}
	return o, nil
}

// ---------- reads ----------

// Get returns a live (non-deleted) object or ErrNotFound.
func (s *Store) Get(ctx context.Context, ont *spec.CompiledOntology, ref ObjectRef) (*Object, error) {
	var out *Object
	err := s.withReadDB(ctx, func(db DB) (err error) {
		out, err = getOne(ctx, db, ont, ref)
		return err
	})
	return out, err
}

func getOne(ctx context.Context, db DB, ont *spec.CompiledOntology, ref ObjectRef) (*Object, error) {
	res, err := getMany(ctx, db, ont, []ObjectRef{ref})
	if err != nil {
		return nil, err
	}
	o, ok := res[ref]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, ref)
	}
	return o, nil
}

// GetMany returns the live objects found; missing refs are absent from the map.
func (s *Store) GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []ObjectRef) (map[ObjectRef]*Object, error) {
	return s.GetManyScoped(ctx, ont, refs, nil)
}

// GetManyScoped is GetMany where any query-time derived properties trim linked objects according to vis.
func (s *Store) GetManyScoped(ctx context.Context, ont *spec.CompiledOntology, refs []ObjectRef, vis VisMap) (map[ObjectRef]*Object, error) {
	var out map[ObjectRef]*Object
	err := s.withReadDB(ctx, func(db DB) error {
		var rerr error
		out, rerr = getManyScoped(ctx, db, ont, refs, vis)
		return rerr
	})
	return out, err
}

func getMany(ctx context.Context, db DB, ont *spec.CompiledOntology, refs []ObjectRef) (map[ObjectRef]*Object, error) {
	return getManyScoped(ctx, db, ont, refs, nil)
}

func getManyScoped(ctx context.Context, db DB, ont *spec.CompiledOntology, refs []ObjectRef, vis VisMap) (map[ObjectRef]*Object, error) {
	byType := map[string][]string{}
	for _, r := range refs {
		byType[r.Type] = append(byType[r.Type], r.PK)
	}
	out := make(map[ObjectRef]*Object, len(refs))
	for _, typ := range sortedKeys(byType) {
		m, err := meta(ont, typ)
		if err != nil {
			return nil, err
		}
		b := newBuilder(ctx, ont, vis)
		rel, err := b.relationFrom(m)
		if err != nil {
			return nil, err
		}
		sel, scanFn, err := b.selectObjectList(m, "t0")
		if err != nil {
			return nil, err
		}
		pkArg := b.raw(byType[typ], "::text[]")
		mandatory, err := b.mandatoryCond(m, "t0")
		if err != nil {
			return nil, err
		}
		if mandatory == "FALSE" {
			continue
		}
		q := fmt.Sprintf(`SELECT %s FROM %s %s WHERE %s = ANY(%s) AND NOT %s AND (%s)`,
			sel, rel, ident("t0"), ident("t0", "_pk"), pkArg, ident("t0", "_deleted"), mandatory)
		rows, err := db.Query(ctx, q, b.args...)
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", typ, err)
		}
		for rows.Next() {
			o, err := scanFn(rows.Scan)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[o.Ref] = o
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Find returns live objects matching f, ordered by primary key, and the next page token ("" at the end).
func (s *Store) Find(ctx context.Context, ont *spec.CompiledOntology, typ string, f Filter, page Page) ([]*Object, string, error) {
	if ScenarioOverlayFromContext(ctx) != nil || RestrictedViewCompilerFrom(ctx) != nil || MainCompiledFromContext(ctx) != nil {
		return s.findBySearch(ctx, ont, typ, f, page)
	}
	var out []*Object
	var next string
	err := s.withReadDB(ctx, func(db DB) error {
		var rerr error
		out, next, rerr = find(ctx, db, ont, typ, f, page)
		return rerr
	})
	return out, next, err
}

// findBySearch answers Find through Search, which also applies scenario overlays and Restricted Views.
func (s *Store) findBySearch(ctx context.Context, ont *spec.CompiledOntology, typ string, f Filter, page Page) ([]*Object, string, error) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, "", fmt.Errorf("%w: object type %q", ErrUnknownType, typ)
	}
	size := page.Size
	if size <= 0 {
		size = defaultPageSize
	}
	if size > maxPageSize {
		size = maxPageSize
	}
	var conds []Where
	for _, name := range sortedKeys(f.Eq) {
		conds = append(conds, Where{Eq: &Cmp{Field: name, Value: f.Eq[name]}})
	}
	for _, name := range sortedKeys(f.In) {
		conds = append(conds, Where{In: &InCmp{Field: name, Values: f.In[name]}})
	}
	var after *Position // not a condition on the primary key property, whose numbers are ordered differently from _pk
	if page.Token != "" {
		after = &Position{PK: page.Token}
	}
	var w *Where
	if len(conds) == 1 {
		w = &conds[0]
	} else if len(conds) > 1 {
		w = &Where{And: conds}
	}
	objs, more, err := s.Search(ctx, ont, typ, SearchQuery{Where: w, After: after, Limit: size})
	if err != nil {
		return nil, "", err
	}
	next := ""
	if more && len(objs) > 0 {
		next = objs[len(objs)-1].Ref.PK
	}
	return objs, next, nil
}

func find(ctx context.Context, db DB, ont *spec.CompiledOntology, typ string, f Filter, page Page) ([]*Object, string, error) {
	m, err := meta(ont, typ)
	if err != nil {
		return nil, "", err
	}
	size := page.Size
	if size <= 0 {
		size = defaultPageSize
	}
	if size > maxPageSize {
		size = maxPageSize
	}
	conds := []string{`NOT "_deleted"`}
	var args []any
	if m.ot.TenantScope.Effective() != spec.TenantScopeShared {
		args = append(args, tenant.OrgFrom(ctx))
		conds = append(conds, fmt.Sprintf(`"_org_id" = $%d`, len(args)))
	}
	if markings, enforce := CallerMarkingsFrom(ctx); enforce {
		if !satisfiesAllMarkings(markings, m.ot.Markings) {
			return nil, "", nil
		}
		args = append(args, nonNilStrings(markings))
		conds = append(conds, dualModeMarkingsSQL(`"_markings"`, fmt.Sprintf(`$%d::text[]`, len(args))))
	}
	for _, name := range sortedKeys(f.Eq) {
		c, err := m.lookup(name)
		if err != nil {
			return nil, "", err
		}
		v, err := encodeValue(c.prop, f.Eq[name])
		if err != nil {
			return nil, "", err
		}
		if v == nil {
			conds = append(conds, ident(c.name)+" IS NULL")
			continue
		}
		args = append(args, v)
		conds = append(conds, ident(c.name)+" = "+placeholder(c.prop, len(args)))
	}
	for _, name := range sortedKeys(f.In) {
		c, err := m.lookup(name)
		if err != nil {
			return nil, "", err
		}
		if len(f.In[name]) == 0 {
			conds = append(conds, "false")
			continue
		}
		var phs []string
		for _, raw := range f.In[name] {
			v, err := encodeValue(c.prop, raw)
			if err != nil {
				return nil, "", err
			}
			args = append(args, v)
			phs = append(phs, placeholder(c.prop, len(args)))
		}
		conds = append(conds, ident(c.name)+" IN ("+strings.Join(phs, ", ")+")")
	}
	if page.Token != "" {
		args = append(args, page.Token)
		conds = append(conds, fmt.Sprintf(`"_pk" > $%d`, len(args)))
	}
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY "_pk" LIMIT %d`,
		m.selectList(), m.ident, strings.Join(conds, " AND "), size+1)
	rows, err := db.Query(ctx, q, args...)
	if err != nil {
		return nil, "", fmt.Errorf("query %s: %w", typ, err)
	}
	defer rows.Close()
	var out []*Object
	for rows.Next() {
		o, err := m.scan(rows.Scan)
		if err != nil {
			return nil, "", err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > size {
		out = out[:size]
		next = out[size-1].Ref.PK
	}
	return out, next, nil
}

type resolvedLink struct {
	lt       *spec.LinkType
	fromSide bool // navigating from the link's From side
	target   string
}

func resolveLink(ont *spec.CompiledOntology, objType, nav string) (*resolvedLink, error) {
	for _, name := range sortedKeys(ont.LinkTypes) {
		lt := ont.LinkTypes[name]
		if lt.From.ObjectType == objType && lt.From.APIName == nav {
			return &resolvedLink{lt: lt, fromSide: true, target: lt.To.ObjectType}, nil
		}
		if lt.To.ObjectType == objType && lt.To.APIName == nav {
			return &resolvedLink{lt: lt, fromSide: false, target: lt.From.ObjectType}, nil
		}
	}
	return nil, fmt.Errorf("%w: link %q on %s", ErrUnknownType, nav, objType)
}

// FKHolderIsFrom reports whether the From-side object of a foreign-key link stores the key.
func FKHolderIsFrom(lt *spec.LinkType) bool { return fkHolderIsFrom(lt) }

// fkHolderIsFrom reports whether the From-side object stores the foreign key.
func fkHolderIsFrom(lt *spec.LinkType) bool {
	if lt.From.ObjectType != lt.To.ObjectType {
		return lt.ForeignKey.On == lt.From.ObjectType
	}
	return lt.From.Cardinality == spec.CardOne
}

// ForeignKeyEdit returns the MODIFY that a LINK or UNLINK amounts to if its link type keeps a foreign key on one of the
// two objects. It reports false for every other edit.
func ForeignKeyEdit(ont *spec.CompiledOntology, e Edit) (Edit, bool) {
	lt := ont.LinkTypes[e.LinkType]
	if (e.Op != OpLink && e.Op != OpUnlink) || lt == nil || lt.ViaObjectType != nil || lt.ForeignKey == nil || isManyToMany(lt) {
		return e, false
	}
	holder, target := e.Ref, e.Target
	if !fkHolderIsFrom(lt) {
		holder, target = target, holder
	}
	var key any
	if ot := ont.ObjectTypes[holder.Type]; e.Op == OpLink && ot != nil && ot.Properties[lt.ForeignKey.Property] != nil {
		if v, err := pkToValue(ot.Properties[lt.ForeignKey.Property], target.PK); err == nil {
			key = v
		}
	}
	return Edit{Op: OpModify, Ref: holder, Changes: map[string]any{lt.ForeignKey.Property: key}, ExpectedVersion: e.ExpectedVersion}, true
}

// EditedObject returns the object that e changes: the holder of the foreign key for a link that has one, else e.Ref.
func EditedObject(ont *spec.CompiledOntology, e Edit) ObjectRef {
	fk, _ := ForeignKeyEdit(ont, e)
	return fk.Ref
}

// LinkEnd is the object at the other end of a many-to-many link, with the properties of the link.
type LinkEnd struct {
	PK    string
	Props map[string]any
}

// LinkEnds lists what is linked to object from through the many-to-many navigation nav, without reading the linked
// objects, which need not be stored here.
func (s *Store) LinkEnds(ctx context.Context, ont *spec.CompiledOntology, from ObjectRef, nav string, limit int) ([]LinkEnd, error) {
	rl, err := resolveLink(ont, from.Type, nav)
	if err != nil {
		return nil, err
	}
	if rl.lt.IsVirtual() || !isManyToMany(rl.lt) {
		return nil, fmt.Errorf("%w: link %s is not many-to-many", ErrInvalidQuery, rl.lt.APIName)
	}
	if limit <= 0 {
		limit = defaultPageSize
	}
	return s.linkEnds(ctx, ont, rl, from.PK, limit)
}

func (s *Store) linkEnds(ctx context.Context, ont *spec.CompiledOntology, rl *resolvedLink, pk string, limit int) ([]LinkEnd, error) {
	self, other := "from_pk", "to_pk"
	if !rl.fromSide {
		self, other = other, self
	}
	b := newBuilder(ctx, ont, nil)
	linkRel := b.linkRelationFrom(rl.lt)
	fromArg := b.raw(pk, "::text")
	orgArg := b.raw(b.orgID, "::text")
	selectCols := []string{ident("l", other)}
	var edgeProps []*spec.Property
	for _, pn := range rl.lt.PropertyOrder {
		if p := rl.lt.Properties[pn]; p != nil && Stored(p) {
			edgeProps = append(edgeProps, p)
			selectCols = append(selectCols, exprCastForRead(ident("l", ColumnName(p)), p))
		}
	}
	q := fmt.Sprintf(`SELECT %s FROM %s l WHERE l."_org_id" = %s AND l.%s = %s AND NOT l."_deleted" ORDER BY 1 LIMIT %d`,
		strings.Join(selectCols, ", "), linkRel, orgArg, ident(self), fromArg, limit)
	var ends []LinkEnd
	err := s.withReadDB(ctx, func(db DB) error {
		rows, err := db.Query(ctx, q, b.args...)
		if err != nil {
			return err
		}
		ends, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (LinkEnd, error) {
			var end LinkEnd
			vals := make([]any, len(edgeProps))
			dest := []any{&end.PK}
			for i := range vals {
				dest = append(dest, &vals[i])
			}
			if err := row.Scan(dest...); err != nil || len(edgeProps) == 0 {
				return end, err
			}
			end.Props = make(map[string]any, len(edgeProps))
			for i, p := range edgeProps {
				end.Props[p.APIName] = decodeValue(p, vals[i])
			}
			return end, nil
		})
		return err
	})
	return ends, err
}

// Links traverses the navigation name nav from object from (e.g. Aircraft "workOrders").
func (s *Store) Links(ctx context.Context, ont *spec.CompiledOntology, from ObjectRef, nav string, limit int) ([]*Object, error) {
	return s.LinksScoped(ctx, ont, from, nav, limit, nil)
}

// LinksScoped is Links with caller visibility applied to any derived properties on returned objects
// and supporting zero-copy virtual [Log] links.
func (s *Store) LinksScoped(ctx context.Context, ont *spec.CompiledOntology, from ObjectRef, nav string, limit int, vis VisMap) ([]*Object, error) {
	rl, err := resolveLink(ont, from.Type, nav)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = defaultPageSize
	}
	if rl.lt.IsVirtual() && rl.lt.Virtual.Kind == spec.VirtualActionLog {
		orgID := tenant.OrgFrom(ctx)
		var q string
		var args []any
		if rl.fromSide {
			// From <Action>Log -> concrete TargetOT via edits.object_edit.
			q = fmt.Sprintf(`SELECT DISTINCT object_pk FROM edits.object_edit WHERE org_id = $1 AND ontology = $2 AND action_rid = $3 AND object_type = $4 ORDER BY 1 LIMIT %d`, limit)
			args = []any{orgID, ont.APIName, from.PK, rl.lt.Virtual.ObjectType}
		} else {
			// From concrete TargetOT -> <Action>Log via edits.object_edit JOIN edits.action_run.
			q = fmt.Sprintf(`SELECT DISTINCT e.action_rid FROM edits.object_edit e
JOIN edits.action_run r ON r.action_rid = e.action_rid
WHERE r.org_id = $1 AND e.org_id = $1 AND r.ontology = $2 AND e.ontology = $2 AND r.action_type = $3 AND e.object_type = $4 AND e.object_pk = $5
ORDER BY 1 LIMIT %d`, limit)
			args = []any{orgID, ont.APIName, rl.lt.Virtual.ActionType, from.Type, from.PK}
		}
		var pks []string
		if err := s.withReadDB(ctx, func(db DB) error {
			rows, qerr := db.Query(ctx, q, args...)
			if qerr != nil {
				return qerr
			}
			var cerr error
			pks, cerr = pgx.CollectRows(rows, pgx.RowTo[string])
			return cerr
		}); err != nil {
			return nil, err
		}
		return s.orderedGetScoped(ctx, ont, rl.target, pks, vis)
	}
	if rl.lt.ViaObjectType != nil {
		via := rl.lt.ViaObjectType
		midMeta, err := meta(ont, via.ObjectType)
		if err != nil {
			return nil, err
		}
		selfProp, otherProp := via.FromProperty, via.ToProperty
		if !rl.fromSide {
			selfProp, otherProp = otherProp, selfProp
		}
		fromVal, err := pkToValue(midMeta.ot.Properties[selfProp], from.PK)
		if err != nil {
			return nil, err
		}
		midObjs, _, err := s.Search(ctx, ont, via.ObjectType, SearchQuery{
			Where: &Where{Eq: &Cmp{Field: selfProp, Value: fromVal}},
			Limit: limit,
			Vis:   vis,
		})
		if err != nil {
			return nil, err
		}
		if len(midObjs) == 0 {
			return nil, nil
		}
		seenTarget := map[string]bool{}
		pks := make([]string, 0, len(midObjs))
		edges := make(map[string]map[string]any, len(midObjs))
		for _, mid := range midObjs {
			rawOther := mid.Props[otherProp]
			if rawOther == nil {
				continue
			}
			tgtPK := pkString(rawOther)
			if tgtPK == "" || seenTarget[tgtPK] {
				continue
			}
			seenTarget[tgtPK] = true
			pks = append(pks, tgtPK)
			ep := make(map[string]any, len(mid.Props)+2)
			for k, v := range mid.Props {
				ep[k] = v
			}
			ep["_viaPk"] = mid.Ref.PK
			ep["_viaType"] = via.ObjectType
			edges[tgtPK] = ep
		}
		if len(pks) == 0 {
			return nil, nil
		}
		objs, err := s.orderedGetScoped(ctx, ont, rl.target, pks, vis)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			o.EdgeProps = edges[o.Ref.PK]
		}
		return objs, nil
	}
	if isManyToMany(rl.lt) {
		ends, err := s.linkEnds(ctx, ont, rl, from.PK, limit)
		if err != nil {
			return nil, err
		}
		pks := make([]string, len(ends))
		edges := make(map[string]map[string]any, len(ends))
		for i, e := range ends {
			pks[i], edges[e.PK] = e.PK, e.Props
		}
		objs, err := s.orderedGetScoped(ctx, ont, rl.target, pks, vis)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			o.EdgeProps = edges[o.Ref.PK]
		}
		return objs, nil
	}

	fk := rl.lt.ForeignKey
	srcIsHolder := rl.fromSide == fkHolderIsFrom(rl.lt)
	if srcIsHolder {
		src, err := s.Get(ctx, ont, from)
		if err != nil {
			return nil, err
		}
		v := src.Props[fk.Property]
		if v == nil {
			return nil, nil
		}
		return s.orderedGetScoped(ctx, ont, rl.target, []string{pkString(v)}, vis)
	}
	holder, err := meta(ont, rl.target)
	if err != nil {
		return nil, err
	}
	pv, err := pkToValue(holder.ot.Properties[fk.Property], from.PK)
	if err != nil {
		return nil, err
	}
	objs, _, err := s.Search(ctx, ont, rl.target, SearchQuery{
		Where: &Where{Eq: &Cmp{Field: fk.Property, Value: pv}},
		Limit: limit,
		Vis:   vis,
	})
	return objs, err
}

func (s *Store) orderedGetScoped(ctx context.Context, ont *spec.CompiledOntology, typ string, pks []string, vis VisMap) ([]*Object, error) {
	refs := make([]ObjectRef, len(pks))
	for i, pk := range pks {
		refs[i] = ObjectRef{Type: typ, PK: pk}
	}
	found, err := s.GetManyScoped(ctx, ont, refs, vis)
	if err != nil {
		return nil, err
	}
	out := make([]*Object, 0, len(found))
	for _, r := range refs {
		if o, ok := found[r]; ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// ---------- writes ----------

// ApplyEdits applies edits in order inside tx and returns the new version of every edited object.
// The caller owns the transaction: on error it MUST roll back (earlier edits may already be applied in tx).
// Multiple edits of the same object chain their versions automatically.
func (s *Store) ApplyEdits(ctx context.Context, tx DB, ont *spec.CompiledOntology, edits []Edit) (map[ObjectRef]int64, error) {
	out := map[ObjectRef]int64{}
	expected := func(ref ObjectRef, given int64) int64 {
		if given != 0 {
			if v, ok := out[ref]; ok {
				return v
			}
		}
		return given
	}
	for i, e := range edits {
		ref, ver, err := applyOne(ctx, tx, ont, e, expected)
		if err != nil {
			return nil, &EditError{Index: i, Edit: e, Err: err}
		}
		if ver != 0 {
			out[ref] = ver
		}
	}
	return out, nil
}

func applyOne(ctx context.Context, tx DB, ont *spec.CompiledOntology, e Edit, expected func(ObjectRef, int64) int64) (ObjectRef, int64, error) {
	switch e.Op {
	case OpCreate, OpModify, OpDelete:
		if e.Ref.PK == "" {
			return e.Ref, 0, fmt.Errorf("%w: primary key is required", ErrInvalidEdit)
		}
		m, err := meta(ont, e.Ref.Type)
		if err != nil {
			return e.Ref, 0, err
		}
		var ver int64
		switch e.Op {
		case OpCreate:
			if e.Restore {
				ver, err = applyRestore(ctx, tx, m, e.Ref, e.Changes, e.Markings, expected(e.Ref, e.ExpectedVersion))
			} else {
				ver, err = applyCreate(ctx, tx, m, e.Ref, e.Changes, e.Markings)
			}
		case OpModify:
			ver, err = applyModify(ctx, tx, m, e.Ref, e.Changes, e.SetMarkings, e.Markings, expected(e.Ref, e.ExpectedVersion))
		default:
			ver, err = applyDelete(ctx, tx, m, e.Ref, expected(e.Ref, e.ExpectedVersion))
		}
		return e.Ref, ver, err
	case OpLink, OpUpdateLink, OpUnlink:
		return applyLink(ctx, tx, ont, e, expected)
	}
	return e.Ref, 0, fmt.Errorf("%w: unknown op %q", ErrInvalidEdit, e.Op)
}

func newRID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("ri.object.%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func propNames(changes map[string]any) []string {
	out := sortedKeys(changes)
	sort.Strings(out)
	return out
}

// checkPK verifies that a primary key value in changes (if any) equals ref.PK.
func checkPK(m *tableMeta, ref ObjectRef, changes map[string]any) error {
	v, ok := changes[m.ot.PrimaryKey]
	if !ok {
		return nil
	}
	enc, err := encodeValue(m.ot.Properties[m.ot.PrimaryKey], v)
	if err != nil {
		return err
	}
	if enc == nil || pkString(enc) != ref.PK {
		return fmt.Errorf("%w: primary key %q cannot be changed or differ from the object reference", ErrInvalidEdit, m.ot.PrimaryKey)
	}
	return nil
}

func applyCreate(ctx context.Context, tx DB, m *tableMeta, ref ObjectRef, changes map[string]any, markings []string) (int64, error) {
	if err := checkPK(m, ref, changes); err != nil {
		return 0, err
	}
	pkProp := m.ot.Properties[m.ot.PrimaryKey]
	pkVal, err := pkToValue(pkProp, ref.PK)
	if err != nil {
		return 0, err
	}
	all := make(map[string]any, len(changes)+1)
	for k, v := range changes {
		all[k] = v
	}
	all[m.ot.PrimaryKey] = pkVal

	orgID := tenant.OrgFrom(ctx)
	cols := []string{`"_org_id"`, `"_pk"`, `"_rid"`, `"_markings"`, `"_edit_ts"`, `"_edited_props"`}
	vals := []string{"$1", "$2", "$3", "$4::text[]", "now()", `(SELECT COALESCE(jsonb_object_agg(p, to_jsonb(now())), '{}'::jsonb) FROM unnest($5::text[]) AS p)`}
	args := []any{orgID, ref.PK, newRID(), nonNilStrings(markings), propNames(changes)}
	for _, name := range propNames(all) {
		c, err := m.lookup(name)
		if err != nil {
			return 0, err
		}
		v, err := encodeValue(c.prop, all[name])
		if err != nil {
			return 0, err
		}
		args = append(args, v)
		cols = append(cols, ident(c.name))
		vals = append(vals, placeholder(c.prop, len(args)))
	}
	q := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT ("_org_id", "_pk") DO NOTHING RETURNING "_version"`,
		m.ident, strings.Join(cols, ", "), strings.Join(vals, ", "))
	var ver int64
	err = tx.QueryRow(ctx, q, args...).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return reuseDeleted(ctx, tx, m, ref, changes, all, markings)
	}
	return ver, err
}

// reuseDeleted handles a CREATE whose primary key is already taken. A live object makes it fail
// with ErrAlreadyExists. A soft-deleted one is replaced by a new object when the object type
// allows primary key reuse (the default): new RID, every property from the create (the others
// NULL), the version continuing from the deleted object so an edit prepared against the old
// object can never match the new one. With pkReuse: forbid it fails with ErrPKReuseForbidden.
func reuseDeleted(ctx context.Context, tx DB, m *tableMeta, ref ObjectRef, changes, all map[string]any, markings []string) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var deleted bool
	err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT "_deleted" FROM %s WHERE "_org_id" = $1 AND "_pk" = $2 FOR UPDATE`, m.ident), orgID, ref.PK).Scan(&deleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Deleted concurrently by a hard delete (dropAllEdits); report it like a lost race.
		return 0, fmt.Errorf("%w: %s", ErrAlreadyExists, ref)
	case err != nil:
		return 0, err
	case !deleted:
		return 0, fmt.Errorf("%w: %s", ErrAlreadyExists, ref)
	case !m.ot.AllowsPKReuse():
		return 0, fmt.Errorf("%w: %w: %s", ErrAlreadyExists, ErrPKReuseForbidden, ref)
	}
	args := []any{orgID, ref.PK, newRID(), propNames(changes), nonNilStrings(markings)}
	sets := []string{
		`"_rid" = $3`,
		`"_markings" = $5::text[]`,
		`"_deleted" = false`,
		`"_version" = "_version" + 1`,
		`"_source_ts" = NULL`,
		`"_pipeline_ids" = '{}'`,
		`"_pipeline_props" = NULL`,
		`"_unsourced_props" = '{}'`,
		`"_edit_ts" = now()`,
		`"_created_at" = now()`,
		`"_updated_at" = now()`,
		`"_edited_props" = (SELECT COALESCE(jsonb_object_agg(p, to_jsonb(now())), '{}'::jsonb) FROM unnest($4::text[]) AS p)`,
	}
	for _, c := range m.cols {
		v, given := all[c.prop.APIName]
		if !given {
			sets = append(sets, ident(c.name)+" = NULL")
			continue
		}
		enc, err := encodeValue(c.prop, v)
		if err != nil {
			return 0, err
		}
		args = append(args, enc)
		sets = append(sets, ident(c.name)+" = "+placeholder(c.prop, len(args)))
	}
	var ver int64
	err = tx.QueryRow(ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE "_org_id" = $1 AND "_pk" = $2 AND "_deleted" RETURNING "_version"`,
		m.ident, strings.Join(sets, ", ")), args...).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", ErrAlreadyExists, ref)
	}
	return ver, err
}

// applyRestore resurrects a soft-deleted row during Action Undo regardless of pkReuse, enforcing
// optimistic version locking when expected > 0.
func applyRestore(ctx context.Context, tx DB, m *tableMeta, ref ObjectRef, changes map[string]any, markings []string, expected int64) (int64, error) {
	if err := checkPK(m, ref, changes); err != nil {
		return 0, err
	}
	pkProp := m.ot.Properties[m.ot.PrimaryKey]
	pkVal, err := pkToValue(pkProp, ref.PK)
	if err != nil {
		return 0, err
	}
	all := make(map[string]any, len(changes)+1)
	for k, v := range changes {
		all[k] = v
	}
	all[m.ot.PrimaryKey] = pkVal

	orgID := tenant.OrgFrom(ctx)
	args := []any{orgID, ref.PK, expected, nonNilStrings(markings)}
	sets := []string{
		`"_deleted" = false`,
		`"_version" = "_version" + 1`,
		`"_markings" = $4::text[]`,
		`"_edit_ts" = now()`,
		`"_updated_at" = now()`,
		fmt.Sprintf(`"_edited_props" = "_edited_props" - '%s'`, UserDeletedMarker),
	}
	for _, c := range m.cols {
		v, given := all[c.prop.APIName]
		if !given {
			sets = append(sets, ident(c.name)+" = NULL")
			continue
		}
		enc, err := encodeValue(c.prop, v)
		if err != nil {
			return 0, err
		}
		args = append(args, enc)
		sets = append(sets, ident(c.name)+" = "+placeholder(c.prop, len(args)))
	}
	q := fmt.Sprintf(`UPDATE %s SET %s WHERE "_org_id" = $1 AND "_pk" = $2 AND "_deleted" AND ($3::bigint = 0 OR "_version" = $3::bigint) RETURNING "_version"`,
		m.ident, strings.Join(sets, ", "))
	var ver int64
	err = tx.QueryRow(ctx, q, args...).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", ErrStale, ref)
	}
	return ver, err
}

// GetLinkProps reads the current stored edge properties of one live joinTable link row.
// Returns (nil, nil) when the link type uses foreignKey or no live row exists.
func GetLinkProps(ctx context.Context, db DB, ont *spec.CompiledOntology, linkType, fromPK, toPK string) (map[string]any, error) {
	lt, ok := ont.LinkTypes[linkType]
	if !ok || !isManyToMany(lt) || len(lt.PropertyOrder) == 0 {
		return nil, nil
	}
	var cols []column
	var exprs []string
	for _, pn := range lt.PropertyOrder {
		p := lt.Properties[pn]
		if p == nil || !Stored(p) {
			continue
		}
		c := column{prop: p, name: ColumnName(p)}
		cols = append(cols, c)
		exprs = append(exprs, selectExpr(c))
	}
	if len(cols) == 0 {
		return nil, nil
	}
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "from_pk" = $2 AND "to_pk" = $3 AND NOT "_deleted"`,
		strings.Join(exprs, ", "), tableIdent(LinkTableName(lt)))
	vals := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if err := db.QueryRow(ctx, q, tenant.OrgFrom(ctx), fromPK, toPK).Scan(dest...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	out := make(map[string]any, len(cols))
	for i, c := range cols {
		if v := decodeValue(c.prop, vals[i]); v != nil {
			out[c.prop.APIName] = v
		}
	}
	return out, nil
}

// GetDeleted returns the soft-deleted objects among refs (a CREATE of one of them reuses its
// primary key; see reuseDeleted). Missing and live refs are absent from the map.
func (s *Store) GetDeleted(ctx context.Context, ont *spec.CompiledOntology, refs []ObjectRef) (map[ObjectRef]*Object, error) {
	orgID := tenant.OrgFrom(ctx)
	byType := map[string][]string{}
	for _, r := range refs {
		byType[r.Type] = append(byType[r.Type], r.PK)
	}
	out := map[ObjectRef]*Object{}
	for _, typ := range sortedKeys(byType) {
		m, err := meta(ont, typ)
		if err != nil {
			return nil, err
		}
		b := newBuilder(ctx, ont, nil)
		b.overlay = nil // GetDeleted always inspects physical baseline tombstones
		mainOT, materialized := b.mainObjectType(m.ot)
		if !materialized {
			continue
		}
		rel := m.ident
		if b.needsBranchProjection(m) {
			rel, err = b.projectedBaseRelationSQL(m, mainOT)
			if err != nil {
				return nil, err
			}
		}
		sel, scanFn, err := b.selectObjectList(m, "t0")
		if err != nil {
			return nil, err
		}
		orgArg := b.raw(orgID, "::text")
		pkArg := b.raw(byType[typ], "::text[]")
		q := fmt.Sprintf(`SELECT %s FROM %s %s WHERE %s = %s AND %s = ANY(%s) AND %s`,
			sel, rel, ident("t0"), ident("t0", "_org_id"), orgArg, ident("t0", "_pk"), pkArg, ident("t0", "_deleted"))
		if err := s.withReadDB(ctx, func(db DB) error {
			rows, qerr := db.Query(ctx, q, b.args...)
			if qerr != nil {
				return fmt.Errorf("query %s: %w", typ, qerr)
			}
			for rows.Next() {
				o, serr := scanFn(rows.Scan)
				if serr != nil {
					rows.Close()
					return serr
				}
				out[o.Ref] = o
			}
			rows.Close()
			return rows.Err()
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

const lockCond = `"_org_id" = $1 AND "_pk" = $2 AND NOT "_deleted" AND ($3::bigint = 0 OR "_version" = $3::bigint)`

func applyModify(ctx context.Context, tx DB, m *tableMeta, ref ObjectRef, changes map[string]any, setMarkings bool, markings []string, expected int64) (int64, error) {
	if len(changes) == 0 && !setMarkings {
		return 0, fmt.Errorf("%w: modify requires at least one change", ErrInvalidEdit)
	}
	if err := checkPK(m, ref, changes); err != nil {
		return 0, err
	}
	var names []string
	for _, n := range propNames(changes) {
		if n != m.ot.PrimaryKey {
			names = append(names, n)
		}
	}
	orgID := tenant.OrgFrom(ctx)
	args := []any{orgID, ref.PK, expected, names}
	var sets []string
	for _, name := range names {
		c, err := m.lookup(name)
		if err != nil {
			return 0, err
		}
		v, err := encodeValue(c.prop, changes[name])
		if err != nil {
			return 0, err
		}
		args = append(args, v)
		sets = append(sets, ident(c.name)+" = "+placeholder(c.prop, len(args)))
	}
	if setMarkings {
		args = append(args, nonNilStrings(markings))
		sets = append(sets, fmt.Sprintf(`"_markings" = $%d::text[]`, len(args)))
	}
	sets = append(sets,
		`"_version" = "_version" + 1`,
		`"_edit_ts" = now()`,
		`"_updated_at" = now()`,
		`"_edited_props" = "_edited_props" || (SELECT COALESCE(jsonb_object_agg(p, to_jsonb(now())), '{}'::jsonb) FROM unnest($4::text[]) AS p)`,
	)
	q := fmt.Sprintf(`UPDATE %s SET %s WHERE %s RETURNING "_version"`, m.ident, strings.Join(sets, ", "), lockCond)
	var ver int64
	err := tx.QueryRow(ctx, q, args...).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, classify(ctx, tx, m, ref)
	}
	return ver, err
}

func applyDelete(ctx context.Context, tx DB, m *tableMeta, ref ObjectRef, expected int64) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	q := fmt.Sprintf(`UPDATE %s SET "_deleted" = true, "_version" = "_version" + 1, "_edit_ts" = now(), "_updated_at" = now(),
  "_edited_props" = "_edited_props" || jsonb_build_object('%s', to_jsonb(now()))
WHERE %s RETURNING "_version"`, m.ident, UserDeletedMarker, lockCond)
	var ver int64
	err := tx.QueryRow(ctx, q, orgID, ref.PK, expected).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, classify(ctx, tx, m, ref)
	}
	return ver, err
}

// classify explains why a guarded UPDATE matched no row.
func classify(ctx context.Context, tx DB, m *tableMeta, ref ObjectRef) error {
	orgID := tenant.OrgFrom(ctx)
	var deleted bool
	err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT "_deleted" FROM %s WHERE "_org_id" = $1 AND "_pk" = $2`, m.ident), orgID, ref.PK).Scan(&deleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && deleted:
		return fmt.Errorf("%w: %s", ErrNotFound, ref)
	case err != nil:
		return err
	}
	return fmt.Errorf("%w: %s", ErrStale, ref)
}

// linkColumns returns the columns of the edge properties in changes. Link tables note edited properties by column,
// object tables by property name.
func linkColumns(lt *spec.LinkType, changes map[string]any) []string {
	out := []string{}
	for _, pn := range sortedKeys(changes) {
		if p := lt.Properties[pn]; p != nil {
			out = append(out, ColumnName(p))
		}
	}
	return out
}

// editedColumns is the _edited_props value that marks the columns in the text array arg as edited now.
func editedColumns(arg string) string {
	return `(SELECT COALESCE(jsonb_object_agg(c, to_jsonb(now())), '{}'::jsonb) FROM unnest(` + arg + `::text[]) AS c)`
}

func applyLink(ctx context.Context, tx DB, ont *spec.CompiledOntology, e Edit, expected func(ObjectRef, int64) int64) (ObjectRef, int64, error) {
	lt, ok := ont.LinkTypes[e.LinkType]
	if !ok {
		return e.Ref, 0, fmt.Errorf("%w: link type %q", ErrUnknownType, e.LinkType)
	}
	if e.Ref.Type != lt.From.ObjectType || e.Target.Type != lt.To.ObjectType {
		return e.Ref, 0, fmt.Errorf("%w: link %s connects %s -> %s, got %s -> %s",
			ErrInvalidEdit, lt.APIName, lt.From.ObjectType, lt.To.ObjectType, e.Ref.Type, e.Target.Type)
	}
	if e.Ref.PK == "" || e.Target.PK == "" {
		return e.Ref, 0, fmt.Errorf("%w: both link ends need a primary key", ErrInvalidEdit)
	}

	orgID := tenant.OrgFrom(ctx)
	if lt.ViaObjectType != nil {
		via := lt.ViaObjectType
		midMeta, err := meta(ont, via.ObjectType)
		if err != nil {
			return e.Ref, 0, err
		}
		fromVal, err := pkToValue(midMeta.ot.Properties[via.FromProperty], e.Ref.PK)
		if err != nil {
			return e.Ref, 0, err
		}
		toVal, err := pkToValue(midMeta.ot.Properties[via.ToProperty], e.Target.PK)
		if err != nil {
			return e.Ref, 0, err
		}
		if e.Op == OpLink {
			found, err := getMany(ctx, tx, ont, []ObjectRef{e.Ref, e.Target})
			if err != nil {
				return e.Ref, 0, err
			}
			for _, r := range []ObjectRef{e.Ref, e.Target} {
				if _, ok := found[r]; !ok {
					return e.Ref, 0, fmt.Errorf("%w: %s", ErrNotFound, r)
				}
			}
			changes := make(map[string]any, len(e.Changes)+3)
			for k, v := range e.Changes {
				changes[k] = v
			}
			changes[via.FromProperty] = fromVal
			changes[via.ToProperty] = toVal
			pkStr := ""
			if pv, ok := changes[midMeta.ot.PrimaryKey]; ok && pv != nil {
				pkStr = pkString(pv)
			}
			if pkStr == "" {
				pkStr = e.Ref.PK + ":" + e.Target.PK
				pkVal, err := pkToValue(midMeta.ot.Properties[midMeta.ot.PrimaryKey], pkStr)
				if err != nil {
					return e.Ref, 0, err
				}
				changes[midMeta.ot.PrimaryKey] = pkVal
			}
			midRef := ObjectRef{Type: via.ObjectType, PK: pkStr}
			ver, err := applyCreate(ctx, tx, midMeta, midRef, changes, e.Markings)
			return midRef, ver, err
		}
		// Locate existing live intermediary row matching (fromProperty, toProperty).
		fc := midMeta.byProp[via.FromProperty]
		tc := midMeta.byProp[via.ToProperty]
		fEnc, err := encodeValue(fc.prop, fromVal)
		if err != nil {
			return e.Ref, 0, err
		}
		tEnc, err := encodeValue(tc.prop, toVal)
		if err != nil {
			return e.Ref, 0, err
		}
		var midPK string
		err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT "_pk" FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" AND %s = %s AND %s = %s ORDER BY "_pk" LIMIT 1`,
			midMeta.ident, ident(fc.name), placeholder(fc.prop, 2), ident(tc.name), placeholder(tc.prop, 3)),
			orgID, fEnc, tEnc).Scan(&midPK)
		if errors.Is(err, pgx.ErrNoRows) {
			return e.Ref, 0, fmt.Errorf("%w: link %s %s -> %s", ErrNotFound, lt.APIName, e.Ref, e.Target)
		}
		if err != nil {
			return e.Ref, 0, err
		}
		midRef := ObjectRef{Type: via.ObjectType, PK: midPK}
		if e.Op == OpUpdateLink {
			ver, err := applyModify(ctx, tx, midMeta, midRef, e.Changes, e.SetMarkings, e.Markings, 0)
			return midRef, ver, err
		}
		ver, err := applyDelete(ctx, tx, midMeta, midRef, 0)
		return midRef, ver, err
	}
	if isManyToMany(lt) {
		t := tableIdent(LinkTableName(lt))
		if e.Op == OpLink {
			found, err := getMany(ctx, tx, ont, []ObjectRef{e.Ref, e.Target})
			if err != nil {
				return e.Ref, 0, err
			}
			for _, r := range []ObjectRef{e.Ref, e.Target} {
				if _, ok := found[r]; !ok {
					return e.Ref, 0, fmt.Errorf("%w: %s", ErrNotFound, r)
				}
			}
			cols := []string{`"_org_id"`, `"from_pk"`, `"to_pk"`, `"_source"`, `"_deleted"`, `"_edited_props"`}
			phs := []string{"$1", "$2", "$3", "'EDIT'", "false", editedColumns("$4")}
			upSets := []string{`"_deleted" = false`, `"_source" = 'EDIT'`, `"_updated_at" = now()`,
				`"_edited_props" = CASE WHEN l."_deleted" THEN '{}'::jsonb ELSE l."_edited_props" END || EXCLUDED."_edited_props"`}
			args := []any{orgID, e.Ref.PK, e.Target.PK, linkColumns(lt, e.Changes)}
			for _, pn := range sortedKeys(e.Changes) {
				p := lt.Properties[pn]
				if p == nil || !Stored(p) {
					return e.Ref, 0, fmt.Errorf("%w: unknown edge property %q on %s", ErrInvalidEdit, pn, lt.APIName)
				}
				v, err := encodeValue(p, e.Changes[pn])
				if err != nil {
					return e.Ref, 0, err
				}
				colSQL := ident(ColumnName(p))
				args = append(args, v)
				cols = append(cols, colSQL)
				phs = append(phs, placeholder(p, len(args)))
				upSets = append(upSets, fmt.Sprintf("%s = EXCLUDED.%s", colSQL, colSQL))
			}
			_, err = tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s AS l (%s) VALUES (%s)
ON CONFLICT ("_org_id", "from_pk", "to_pk") DO UPDATE SET %s`,
				t, strings.Join(cols, ", "), strings.Join(phs, ", "), strings.Join(upSets, ", ")), args...)
			return e.Ref, 0, err
		}
		if e.Op == OpUpdateLink {
			if len(e.Changes) == 0 {
				return e.Ref, 0, fmt.Errorf("%w: UPDATE_LINK requires at least one edge property change", ErrInvalidEdit)
			}
			sets := []string{`"_source" = 'EDIT'`, `"_updated_at" = now()`, `"_edited_props" = "_edited_props" || ` + editedColumns("$4")}
			args := []any{orgID, e.Ref.PK, e.Target.PK, linkColumns(lt, e.Changes)}
			for _, pn := range sortedKeys(e.Changes) {
				p := lt.Properties[pn]
				if p == nil || !Stored(p) {
					return e.Ref, 0, fmt.Errorf("%w: unknown edge property %q on %s", ErrInvalidEdit, pn, lt.APIName)
				}
				v, err := encodeValue(p, e.Changes[pn])
				if err != nil {
					return e.Ref, 0, err
				}
				args = append(args, v)
				sets = append(sets, ident(ColumnName(p))+" = "+placeholder(p, len(args)))
			}
			tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE "_org_id" = $1 AND "from_pk" = $2 AND "to_pk" = $3 AND NOT "_deleted"`,
				t, strings.Join(sets, ", ")), args...)
			if err == nil && tag.RowsAffected() == 0 {
				err = fmt.Errorf("%w: link %s %s -> %s", ErrNotFound, lt.APIName, e.Ref, e.Target)
			}
			return e.Ref, 0, err
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_deleted" = true, "_source" = 'EDIT', "_updated_at" = now()
WHERE "_org_id" = $1 AND "from_pk" = $2 AND "to_pk" = $3 AND NOT "_deleted"`, t), orgID, e.Ref.PK, e.Target.PK)
		if err == nil && tag.RowsAffected() == 0 {
			err = fmt.Errorf("%w: link %s %s -> %s", ErrNotFound, lt.APIName, e.Ref, e.Target)
		}
		return e.Ref, 0, err
	}
	if e.Op == OpUpdateLink {
		return e.Ref, 0, fmt.Errorf("%w: UPDATE_LINK is only supported on joinTable link types", ErrInvalidEdit)
	}

	holder, target := e.Ref, e.Target
	if !fkHolderIsFrom(lt) {
		holder, target = target, holder
	}
	hm, err := meta(ont, holder.Type)
	if err != nil {
		return holder, 0, err
	}
	fkProp := lt.ForeignKey.Property
	if e.Op == OpLink {
		if _, err := getOne(ctx, tx, ont, target); err != nil {
			return holder, 0, err
		}
		v, err := pkToValue(hm.ot.Properties[fkProp], target.PK)
		if err != nil {
			return holder, 0, err
		}
		ver, err := applyModify(ctx, tx, hm, holder, map[string]any{fkProp: v}, false, nil, expected(holder, e.ExpectedVersion))
		return holder, ver, err
	}
	cur, err := getOne(ctx, tx, ont, holder)
	if err != nil {
		return holder, 0, err
	}
	if v := cur.Props[fkProp]; v == nil || pkString(v) != target.PK {
		return holder, 0, fmt.Errorf("%w: link %s %s -> %s", ErrNotFound, lt.APIName, e.Ref, e.Target)
	}
	ver, err := applyModify(ctx, tx, hm, holder, map[string]any{fkProp: nil}, false, nil, expected(holder, e.ExpectedVersion))
	return holder, ver, err
}
