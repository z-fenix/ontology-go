package spec

// BaseType is a primitive or container property type.
type BaseType string

const (
	TString     BaseType = "string"
	TInteger    BaseType = "integer"
	TLong       BaseType = "long"
	TDouble     BaseType = "double"
	TDecimal    BaseType = "decimal"
	TBoolean    BaseType = "boolean"
	TDate       BaseType = "date"
	TTimestamp  BaseType = "timestamp"
	TGeoPoint   BaseType = "geopoint"
	TVector     BaseType = "vector"
	TAttachment BaseType = "attachment"
	TArray      BaseType = "array"
	TStruct     BaseType = "struct"
)

// IsScalar reports whether the type can carry value-type constraints.
func (b BaseType) IsScalar() bool {
	switch b {
	case TString, TInteger, TLong, TDouble, TDecimal, TBoolean, TDate, TTimestamp:
		return true
	}
	return false
}

// IsNumeric reports whether min/max apply numerically.
func (b BaseType) IsNumeric() bool {
	switch b {
	case TInteger, TLong, TDouble, TDecimal:
		return true
	}
	return false
}

// IsTemporal reports whether the type is a date or timestamp.
func (b BaseType) IsTemporal() bool { return b == TDate || b == TTimestamp }

// TypeRef is a parsed property type such as "vector(1024)" or "array<string>".
type TypeRef struct {
	Base      BaseType `json:"base"`
	Dim       int      `json:"dim,omitempty"`
	Precision int      `json:"precision,omitempty"`
	Scale     int      `json:"scale,omitempty"`
	Elem      *TypeRef `json:"elem,omitempty"`
}

// Constraints restrict the values of a scalar type.
type Constraints struct {
	Regex  *string  `yaml:"regex,omitempty" json:"regex,omitempty"`
	Enum   []string `yaml:"enum,omitempty" json:"enum,omitempty"`
	Min    *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max    *float64 `yaml:"max,omitempty" json:"max,omitempty"`
	MinLen *int     `yaml:"minLength,omitempty" json:"minLength,omitempty"`
	MaxLen *int     `yaml:"maxLength,omitempty" json:"maxLength,omitempty"`
}

// IsZero reports whether no constraint is set.
func (c Constraints) IsZero() bool {
	return c.Regex == nil && len(c.Enum) == 0 && c.Min == nil && c.Max == nil && c.MinLen == nil && c.MaxLen == nil
}

// Sensitivity classifies a property for redaction.
type Sensitivity string

const (
	SensPublic       Sensitivity = "PUBLIC"
	SensInternal     Sensitivity = "INTERNAL"
	SensConfidential Sensitivity = "CONFIDENTIAL"
	SensRestricted   Sensitivity = "RESTRICTED"
)

// Valid reports whether s is a known sensitivity level.
func (s Sensitivity) Valid() bool {
	switch s {
	case SensPublic, SensInternal, SensConfidential, SensRestricted:
		return true
	}
	return false
}

// ConflictStrategy decides how user edits and datasource updates merge.
type ConflictStrategy string

const (
	ApplyUserEdits  ConflictStrategy = "APPLY_USER_EDITS"
	MostRecentValue ConflictStrategy = "MOST_RECENT_VALUE"
)

// Connector is a named source system declared in ontology.yaml.
type Connector struct {
	Kind   string `yaml:"kind" json:"kind"` // postgres | mysql | kafka | s3_parquet
	DSNRef string `yaml:"dsnRef,omitempty" json:"dsnRef,omitempty"`
	Topic  string `yaml:"topic,omitempty" json:"topic,omitempty"`
	Group  string `yaml:"group,omitempty" json:"group,omitempty"`
	Bucket string `yaml:"bucket,omitempty" json:"bucket,omitempty"`
	Prefix string `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Region string `yaml:"region,omitempty" json:"region,omitempty"`
}

// ValueType is a reusable constrained semantic type.
type ValueType struct {
	APIName     string      `json:"apiName"`
	BaseType    BaseType    `json:"baseType"`
	Constraints Constraints `json:"constraints"`
	Pos         SourcePos   `json:"-"`
}

// SharedProperty is a reusable semantic property contract shared across object types and interfaces.
type SharedProperty struct {
	APIName     string                  `json:"apiName"`
	DisplayName string                  `json:"displayName,omitempty"`
	Description string                  `json:"description,omitempty"`
	Type        TypeRef                 `json:"type"`
	ValueType   string                  `json:"valueType,omitempty"`
	Constraints Constraints             `json:"constraints"`
	Sensitivity Sensitivity             `json:"sensitivity"`
	Fields      map[string]*StructField `json:"fields,omitempty"`
	FieldOrder  []string                `json:"fieldOrder,omitempty"`
	Pos         SourcePos               `json:"-"`
}

// DerivedSpec computes a read-only property at query time in SQL.
// Exactly one of Select, Aggregate, or Expr must be set (OT019).
type DerivedSpec struct {
	Select    *DerivedSelect    `yaml:"select,omitempty" json:"select,omitempty"`
	Aggregate *DerivedAggregate `yaml:"aggregate,omitempty" json:"aggregate,omitempty"`
	Expr      *DerivedExpr      `yaml:"expr,omitempty" json:"expr,omitempty"`
}

// DerivedSelect pulls a property across 1..3 single-valued (ONE) link hops (e.g. "aircraft").
type DerivedSelect struct {
	Link     string `yaml:"link" json:"link"`
	Property string `yaml:"property" json:"property"`
}

// DerivedWhere is a scalar filter inside a DerivedAggregate.
type DerivedWhere struct {
	Field string `yaml:"field" json:"field"`
	Eq    any    `yaml:"eq,omitempty" json:"eq,omitempty"`
	In    []any  `yaml:"in,omitempty" json:"in,omitempty"`
}

// DerivedAggregate computes an aggregate metric over linked objects (1:N or M:N).
type DerivedAggregate struct {
	Link     string        `yaml:"link" json:"link"`
	Op       string        `yaml:"op" json:"op"` // count | sum | avg | min | max
	Property string        `yaml:"property,omitempty" json:"property,omitempty"`
	Where    *DerivedWhere `yaml:"where,omitempty" json:"where,omitempty"`
}

// DerivedExpr evaluates a deterministic SQL scalar arithmetic or string operation over same-row properties and literals.
type DerivedExpr struct {
	Op   string           `yaml:"op" json:"op"` // add | sub | mul | div | concat | coalesce
	Args []DerivedOperand `yaml:"args" json:"args"`
}

// DerivedOperand is either a same-row property reference or a scalar literal.
type DerivedOperand struct {
	Property string `yaml:"property,omitempty" json:"property,omitempty"`
	Literal  any    `yaml:"literal,omitempty" json:"literal,omitempty"`
}

// Property of an object type or interface type.
type Property struct {
	APIName           string                  `json:"apiName"`
	Type              TypeRef                 `json:"type"`
	Required          bool                    `json:"required"`
	SharedProperty    string                  `json:"sharedProperty,omitempty"`
	ValueType         string                  `json:"valueType,omitempty"`
	Constraints       Constraints             `json:"constraints"`
	Sensitivity       Sensitivity             `json:"sensitivity"`
	VisibleToRelation string                  `json:"visibleToRelation,omitempty"`
	DerivedFrom       string                  `json:"derivedFrom,omitempty"`
	Derived           *DerivedSpec            `json:"derived,omitempty"`
	Fields            map[string]*StructField `json:"fields,omitempty"`
	FieldOrder        []string                `json:"fieldOrder,omitempty"`
	Column            string                  `json:"column"`
	Pos               SourcePos               `json:"-"`
}

// IsDerived reports whether p is a query-time SQL derived property (not materialized in obj.*).
func (p *Property) IsDerived() bool { return p != nil && p.Derived != nil }

// InterfaceLink is a relationship requirement declared on an InterfaceType (Interfaces v2).
// Target is either a concrete ObjectType name or "@<InterfaceName>".
type InterfaceLink struct {
	APIName     string      `yaml:"apiName" json:"apiName"`
	Target      string      `yaml:"target" json:"target"`
	Cardinality Cardinality `yaml:"cardinality" json:"cardinality"`
}

// InterfaceType is a shared property and link contract an object type may implement (Spec 7.2).
// Unlike an ObjectType it has no primary key, datasource, or authz of its own: it exists only so
// that queries, object sets, and action parameters can refer to "any object satisfying this contract".
type InterfaceType struct {
	APIName       string               `json:"apiName"`
	DisplayName   string               `json:"displayName"`
	Properties    map[string]*Property `json:"properties"`
	PropertyOrder []string             `json:"propertyOrder"`
	Links         []InterfaceLink      `json:"links,omitempty"`
	Pos           SourcePos            `json:"-"`
}

type Datasource struct {
	Connector        string            `json:"connector"`
	Table            string            `json:"table"`
	ColumnMapping    map[string]string `json:"columnMapping,omitempty"`
	ConflictStrategy ConflictStrategy  `json:"conflictStrategy"`
	TimestampColumn  string            `json:"timestampColumn,omitempty"`
}

// AuthzTuple derives an OpenFGA relationship tuple from object data.
type AuthzTuple struct {
	Relation string `yaml:"relation" json:"relation"`
	Target   string `yaml:"target" json:"target"`
}

// ObjectAuthz binds an object type to an OpenFGA type.
type ObjectAuthz struct {
	FGAType string       `yaml:"fgaType" json:"fgaType"`
	Tuples  []AuthzTuple `yaml:"tuples" json:"tuples"`
}

// PKReuse says whether an action may create an object with the primary key of a deleted one.
// "allow" (the default, also when empty) makes the create a new object: new RID, all properties
// from the create, the deleted object's values kept in the audit record. "forbid" rejects the
// create with PK_REUSE_FORBIDDEN. Objects deleted by their datasource come back when the source
// row reappears, whatever this setting.
type PKReuse string

const (
	PKReuseAllow  PKReuse = "allow"
	PKReuseForbid PKReuse = "forbid"
)

// AllowsPKReuse reports whether new objects may reuse the primary keys of deleted ones.
func (ot *ObjectType) AllowsPKReuse() bool { return ot.PKReuse != PKReuseForbid }

// ImplementsInterface reports whether ot declares name in its implements list.
func (ot *ObjectType) ImplementsInterface(name string) bool {
	for _, n := range ot.Implements {
		if n == name {
			return true
		}
	}
	return false
}

// implementsInterface is the package-local function form, for callers that only have *ObjectType.
func implementsInterface(ot *ObjectType, name string) bool { return ot.ImplementsInterface(name) }

// VirtualKind identifies how a read-only virtual ObjectType or LinkType is backed in SQL.
type VirtualKind string

const (
	// VirtualActionLog maps an ObjectType or LinkType directly onto edits.action_run / edits.object_edit.
	VirtualActionLog VirtualKind = "action_log"
)

// VirtualObject marks a compiler-synthesized read-only ObjectType (e.g. [Log] AssignWorkOrderLog).
type VirtualObject struct {
	Kind       VirtualKind `json:"kind"`
	ActionType string      `json:"actionType,omitempty"`
}

// VirtualLink marks a compiler-synthesized read-only LinkType (e.g. AssignWorkOrderLog <-> WorkOrder).
type VirtualLink struct {
	Kind       VirtualKind `json:"kind"`
	ActionType string      `json:"actionType,omitempty"`
	ObjectType string      `json:"objectType,omitempty"`
}

// IsVirtual reports whether ot is a synthesized read-only virtual object type (no physical obj.* table).
func (ot *ObjectType) IsVirtual() bool { return ot != nil && ot.Virtual != nil }

// IsVirtual reports whether lt is a synthesized read-only virtual link type (no physical link table).
func (lt *LinkType) IsVirtual() bool { return lt != nil && lt.Virtual != nil }

// ObjectType is a business entity type.
type ObjectType struct {
	// Implements lists the interface types (Spec 7.2) this object type satisfies. Every property
	// an interface declares must exist here with the same base type, dimension, and (if the
	// interface requires it) be required too; see IM002.
	Implements    []string             `json:"implements,omitempty"`
	RID           string               `json:"rid,omitempty"`
	APIName       string               `json:"apiName"`
	DisplayName   string               `json:"displayName"`
	PrimaryKey    string               `json:"primaryKey"`
	TitleProperty string               `json:"titleProperty"`
	Properties    map[string]*Property `json:"properties"`
	PropertyOrder []string             `json:"propertyOrder"`
	Datasource    *Datasource          `json:"datasource,omitempty"`
	Authz         *ObjectAuthz         `json:"authz,omitempty"`
	PKReuse       PKReuse              `json:"pkReuse,omitempty"`
	// Search configures OpenSearch indexing (Spec 4.2). nil means this type is never indexed.
	// Vector fields need no entry here: they are ordinary vector(N) properties with derivedFrom
	// (see TVector) — this only covers full-text.
	Search    *SearchConfig  `json:"search,omitempty"`
	Virtual   *VirtualObject `json:"virtual,omitempty"`
	TableName string         `json:"tableName"`
	Pos       SourcePos      `json:"-"`
}

// SearchConfig turns on OpenSearch indexing for an object type (Spec 4.2).
type SearchConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	// TextFields are string properties to analyze for full-text search; order does not matter.
	// A property not listed here is still stored in the index (for exact filtering alongside a
	// full-text or vector query) unless its sensitivity excludes it — see IndexSensitivityMax.
	TextFields []string `yaml:"textFields,omitempty" json:"textFields,omitempty"`
	// Analyzer is the OpenSearch analyzer applied to TextFields (default "standard").
	Analyzer string `yaml:"analyzer,omitempty" json:"analyzer,omitempty"`
}

// IndexSensitivityMax is the highest Sensitivity a property may have and still be written to
// OpenSearch; CONFIDENTIAL and RESTRICTED properties are never indexed, full-text or otherwise,
// so a search result cannot leak one even to a caller OpenFGA would otherwise let read it. This
// mirrors internal/authz's redaction threshold for query results but is deliberately not
// configurable: it is the ceiling query-time redaction and clearances work under, not an
// independent knob that could be set looser than them by mistake.
const IndexSensitivityMax = SensInternal

// Indexable reports whether p may be written to the search index at all.
func (p *Property) Indexable() bool {
	if p.IsDerived() {
		return false
	}
	switch p.Sensitivity {
	case "", SensPublic, SensInternal:
		return true
	}
	return false
}

// Cardinality of one side of a link.
type Cardinality string

const (
	CardOne  Cardinality = "ONE"
	CardMany Cardinality = "MANY"
)

// LinkSide: APIName is the navigation name on ObjectType; Cardinality is how many targets it yields.
type LinkSide struct {
	ObjectType  string      `json:"objectType"`
	APIName     string      `json:"apiName"`
	Cardinality Cardinality `json:"cardinality"`
}

// ForeignKey implements a 1:N link.
type ForeignKey struct {
	On       string `yaml:"on" json:"on"`
	Property string `yaml:"property" json:"property"`
}

// JoinTable implements an M:N link.
type JoinTable struct {
	Connector  string `yaml:"connector" json:"connector"`
	Table      string `yaml:"table" json:"table"`
	FromColumn string `yaml:"fromColumn" json:"fromColumn"`
	ToColumn   string `yaml:"toColumn" json:"toColumn"`
}

// LinkType is a relationship between two object types.
type LinkType struct {
	RID        string       `json:"rid,omitempty"`
	APIName    string       `json:"apiName"`
	From       LinkSide     `json:"from"`
	To         LinkSide     `json:"to"`
	ForeignKey *ForeignKey  `json:"foreignKey,omitempty"`
	JoinTable  *JoinTable   `json:"joinTable,omitempty"`
	TableName  string       `json:"tableName,omitempty"`
	Virtual    *VirtualLink `json:"virtual,omitempty"`
	Pos        SourcePos    `json:"-"`
}

// CompiledOntology is the unit stored and distributed by OMS.
type CompiledOntology struct {
	APIName          string                     `json:"apiName"`
	DisplayName      string                     `json:"displayName"`
	Version          int64                      `json:"version"`
	GitCommit        string                     `json:"gitCommit,omitempty"`
	ActionLogs       bool                       `json:"actionLogs,omitempty"`
	Connectors       map[string]Connector       `json:"connectors"`
	ValueTypes       map[string]*ValueType      `json:"valueTypes"`
	SharedProperties map[string]*SharedProperty `json:"sharedProperties,omitempty"`
	ObjectTypes      map[string]*ObjectType     `json:"objectTypes"`
	LinkTypes        map[string]*LinkType       `json:"linkTypes"`
	ActionTypes      map[string]*ActionType     `json:"actionTypes"`
	Webhooks         map[string]*Webhook        `json:"webhooks"`
	Migrations       []Migration                `json:"migrations,omitempty"`
	Checksum         string                     `json:"checksum,omitempty"`
	// InterfaceTypes holds the interface types object types may implement (Spec 7.2).
	InterfaceTypes map[string]*InterfaceType `json:"interfaceTypes,omitempty"`
	// FunctionTypes holds read-only compute functions.
	FunctionTypes map[string]*FunctionType `json:"functionTypes,omitempty"`
	// Automations holds event- and schedule-triggered rules (Spec 7.2's Automate).
	Automations map[string]*AutomationType `json:"automations,omitempty"`
}

// AutomationTrigger fires an AutomationType either on an object event or on a schedule; exactly
// one of Event and Schedule must be set (AU001).
type AutomationTrigger struct {
	Event    *AutomationEvent    `json:"event,omitempty"`
	Schedule *AutomationSchedule `json:"schedule,omitempty"`
}

// AutomationEvent matches an edits.outbox row: ObjectType and On (CREATE, MODIFY or DELETE)
// select which edits are candidates; Condition, when set, is a CEL expression evaluated against
// `object` (the edited object's current properties) and must return bool. Condition is checked
// only by internal/automate at runtime, not by this package: CEL compilation lives in
// internal/expr, which already imports internal/spec, so the reverse import is not available
// here (same reason internal/action's submissionCriteria are only CEL-checked at the call site
// that already has internal/expr, not inside Compile). compileAutomation only checks that
// Condition's {{ }} markers, if any are mistakenly used (CEL does not use them), are balanced.
type AutomationEvent struct {
	ObjectType         string   `json:"objectType" yaml:"objectType"`
	On                 string   `json:"on"` // CREATE | MODIFY | DELETE
	Condition          string   `json:"condition,omitempty"`
	Sources            []string `json:"sources,omitempty" yaml:"sources,omitempty"` // ACTION | DATASOURCE (empty = both)
	IncludeInitialSync bool     `json:"includeInitialSync,omitempty" yaml:"includeInitialSync,omitempty"`
}

// AutomationSchedule runs an AutomationType on a cron schedule (standard 5-field cron syntax).
type AutomationSchedule struct {
	Cron     string `json:"cron"`
	Timezone string `json:"timezone,omitempty"` // IANA zone name; empty means UTC
}

// AutomationAction names the ActionType an AutomationType invokes, and how to fill its
// parameters. Parameter values are templates: for an event trigger, `{{object.<property>}}`
// reads the triggering object (also `{{objectType}}`, `{{pk}}`, `{{on}}`); for a schedule
// trigger, only `{{now}}` (RFC 3339) is available. Rendering and the real variable names are
// internal/automate's job; this package only checks that `{{ }}` markers are balanced (AU005).
type AutomationAction struct {
	Type       string            `json:"type"`
	Parameters map[string]string `json:"parameters,omitempty"`
}

// AutomationType is an event- or schedule-triggered rule that runs an action without a human or
// agent initiating it (Spec 7.2's Automate). Unlike ActionType it has no caller: it runs as a
// SERVICE actor, so its target action must not require a permission a service actor cannot hold,
// or every run will fail PERMISSION_DENIED (checked only at runtime, since authz is per-caller).
type AutomationType struct {
	APIName     string            `json:"apiName"`
	DisplayName string            `json:"displayName"`
	Description string            `json:"description,omitempty"`
	Enabled     bool              `json:"enabled"`
	Trigger     AutomationTrigger `json:"trigger"`
	Action      AutomationAction  `json:"action"`
	Pos         SourcePos         `json:"-"`
}
