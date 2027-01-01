package spec

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ParamKind classifies an action parameter.
type ParamKind string

const (
	KindPrimitive     ParamKind = "primitive"
	KindObjectRef     ParamKind = "objectRef"
	KindObjectRefList ParamKind = "objectRefList"
	KindObjectSet     ParamKind = "objectSet"
)

// ParamType is the resolved type of an action parameter.
type ParamType struct {
	Kind       ParamKind `json:"kind"`
	Base       BaseType  `json:"base,omitempty"`       // primitive, spatial, struct, array
	Elem       *TypeRef  `json:"elem,omitempty"`       // array<T>
	Precision  int       `json:"precision,omitempty"`  // decimal(p,s)
	Scale      int       `json:"scale,omitempty"`      // decimal(p,s)
	ObjectType string    `json:"objectType,omitempty"` // objectRef / objectRefList / objectSet
	// Interface is set instead of ObjectType for objectRef<@Name> / objectRefList<@Name>: the
	// reference may point to an object of ANY type implementing interface Name, not one fixed
	// type. The wire value must then carry its own concrete type (Spec 7.2).
	Interface string `json:"interface,omitempty"`
}

// ToTypeRef converts a non-object-reference ParamType into its full TypeRef representation.
func (p ParamType) ToTypeRef() TypeRef {
	tr := TypeRef{
		Base:      p.Base,
		Elem:      p.Elem,
		Precision: p.Precision,
		Scale:     p.Scale,
	}
	if tr.Base == TDecimal && tr.Precision == 0 {
		tr.Precision, tr.Scale = 38, 9
	}
	return tr
}

// String renders a canonical human/wire label for ParamType.
func (p ParamType) String() string {
	switch p.Kind {
	case KindObjectRef:
		if p.Interface != "" {
			return "objectRef<@" + p.Interface + ">"
		}
		return "objectRef<" + p.ObjectType + ">"
	case KindObjectRefList:
		if p.Interface != "" {
			return "objectRefList<@" + p.Interface + ">"
		}
		return "objectRefList<" + p.ObjectType + ">"
	case KindObjectSet:
		if p.Interface != "" {
			return "objectSet<@" + p.Interface + ">"
		}
		return "objectSet<" + p.ObjectType + ">"
	default:
		if p.Base == TArray && p.Elem != nil {
			return "array<" + p.Elem.String() + ">"
		}
		if p.Base == TDecimal && p.Precision > 0 && !(p.Precision == 38 && p.Scale == 9) {
			return fmt.Sprintf("decimal(%d,%d)", p.Precision, p.Scale)
		}
		if p.Base != "" {
			return string(p.Base)
		}
		return string(p.Kind)
	}
}

// ParamOptionsFrom declares cascading object-set dropdown options for an ActionParam.
type ParamOptionsFrom struct {
	ObjectType string            `yaml:"objectType" json:"objectType"`
	ValueField string            `yaml:"valueField,omitempty" json:"valueField,omitempty"`
	LabelField string            `yaml:"labelField,omitempty" json:"labelField,omitempty"`
	Filter     map[string]string `yaml:"filter,omitempty" json:"filter,omitempty"`
}

// ParamDefaultFromFunction pre-fills an untouched ActionParam by invoking a declared read-only FunctionType (AT015).
type ParamDefaultFromFunction struct {
	Function string            `yaml:"function" json:"function"`
	Params   map[string]string `yaml:"params,omitempty" json:"params,omitempty"`
	Field    string            `yaml:"field,omitempty" json:"field,omitempty"`
}

// ActionFormSection groups parameters into a named section or step in an ActionType form (AT015).
type ActionFormSection struct {
	ID          string   `yaml:"id" json:"id"`
	Title       string   `yaml:"title" json:"title"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	I18n        I18nMap  `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Parameters  []string `yaml:"parameters" json:"parameters"`
}

// ActionParam is a declared action parameter.
type ActionParam struct {
	APIName             string                    `json:"apiName"`
	DisplayName         string                    `json:"displayName,omitempty"`
	Description         string                    `json:"description,omitempty"`
	I18n                I18nMap                   `json:"i18n,omitempty"`
	Type                ParamType                 `json:"type"`
	Required            bool                      `json:"required"`
	Default             any                       `json:"default,omitempty"`
	DefaultFromFunction *ParamDefaultFromFunction `json:"defaultFromFunction,omitempty"`
	ValueType           string                    `json:"valueType,omitempty"`
	Constraints         Constraints               `json:"constraints"`
	Fields              map[string]*StructField   `json:"fields,omitempty"`
	FieldOrder          []string                  `json:"fieldOrder,omitempty"`
	VisibleWhen         string                    `json:"visibleWhen,omitempty"`
	OptionsFrom         *ParamOptionsFrom         `json:"optionsFrom,omitempty"`
	Pos                 SourcePos                 `json:"-"`
}

// ApprovalStage configures one stage in a native multi-stage Action approval workflow.
type ApprovalStage struct {
	Name        string `yaml:"name" json:"name"`
	DisplayName string `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	// Mode ANY (default) accepts any RequiredApprovals approvers. ALL also needs a different person for every
	// approver group and for ApproverRelation.
	Mode                 string   `yaml:"mode,omitempty" json:"mode,omitempty"`
	RequiredApprovals    int      `yaml:"requiredApprovals,omitempty" json:"requiredApprovals,omitempty"`
	ApproverGroups       []string `yaml:"approverGroups,omitempty" json:"approverGroups,omitempty"`
	ApproverRelation     string   `yaml:"approverRelation,omitempty" json:"approverRelation,omitempty"`
	ApproverFromProperty string   `yaml:"approverFromProperty,omitempty" json:"approverFromProperty,omitempty"`
	TimeoutMinutes       int      `yaml:"timeoutMinutes,omitempty" json:"timeoutMinutes,omitempty"`
	OnTimeout            string   `yaml:"onTimeout,omitempty" json:"onTimeout,omitempty"` // EXPIRE (default) | ESCALATE
	EscalateToGroups     []string `yaml:"escalateToGroups,omitempty" json:"escalateToGroups,omitempty"`
}

// ActionApproval declares an optional multi-stage approval policy on an ActionType.
type ActionApproval struct {
	When   string          `yaml:"when,omitempty" json:"when,omitempty"`
	Stages []ApprovalStage `yaml:"stages" json:"stages"`
}

const (
	// MinCriterionFunctionTimeoutMs is the lower bound for submissionCriteria[].function.timeoutMs (AT016).
	MinCriterionFunctionTimeoutMs = 100
	// MaxCriterionFunctionTimeoutMs is the upper bound for submissionCriteria[].function.timeoutMs (AT016).
	MaxCriterionFunctionTimeoutMs = 5000
	// DefaultCriterionFunctionTimeoutMs is used when submissionCriteria[].function.timeoutMs is omitted.
	DefaultCriterionFunctionTimeoutMs = 3000
)

// CriterionFunction binds a submission criterion to a hosted read-only FunctionType (AT016).
type CriterionFunction struct {
	Ref       string            `yaml:"ref" json:"ref"`
	Params    map[string]string `yaml:"params,omitempty" json:"params,omitempty"`
	TimeoutMs int               `yaml:"timeoutMs,omitempty" json:"timeoutMs,omitempty"`
}

// EffectiveTimeoutMs returns the configured timeout in milliseconds, defaulting to 3000ms.
func (f *CriterionFunction) EffectiveTimeoutMs() int {
	if f == nil || f.TimeoutMs <= 0 {
		return DefaultCriterionFunctionTimeoutMs
	}
	return f.TimeoutMs
}

// Criterion is a submission precondition: either a boolean CEL expression or a hosted validation FunctionType (AT003, AT016).
type Criterion struct {
	Expr     string             `yaml:"expr,omitempty" json:"expr,omitempty"`
	Function *CriterionFunction `yaml:"function,omitempty" json:"function,omitempty"`
	Message  string             `yaml:"message,omitempty" json:"message,omitempty"`
}

// RuleKind enumerates the built-in action rules.
type RuleKind string

const (
	RuleCreate         RuleKind = "createObject"
	RuleModify         RuleKind = "modifyObject"
	RuleCreateOrModify RuleKind = "createOrModifyObject"
	RuleDelete         RuleKind = "deleteObject"
	RuleLink           RuleKind = "addLink"
	RuleUnlink         RuleKind = "removeLink"
	RuleUpdateLink     RuleKind = "updateLink"
)

// Rule is one built-in edit within an action type.
type Rule struct {
	ID         string            `json:"id,omitempty"`   // optional unique rule ID for {{rules.<id>}} symbolic references (AT019)
	When       string            `json:"when,omitempty"` // optional boolean CEL guard condition (AT019)
	Kind       RuleKind          `json:"kind"`
	ObjectType string            `json:"objectType,omitempty"` // createObject / createOrModifyObject
	Object     string            `json:"object,omitempty"`     // "{{param}}" for modify/delete
	Set        map[string]string `json:"set,omitempty"`        // property -> template/literal
	OnCreate   map[string]string `json:"onCreate,omitempty"`   // createOrModifyObject create-only overrides
	OnModify   map[string]string `json:"onModify,omitempty"`   // createOrModifyObject modify-only overrides
	LinkType   string            `json:"linkType,omitempty"`   // addLink/removeLink
	From       string            `json:"from,omitempty"`
	To         string            `json:"to,omitempty"`
	Pos        SourcePos         `json:"-"`
}

// WebhookMode selects when a webhook runs relative to the edit commit.
type WebhookMode string

const (
	WebhookWriteback  WebhookMode = "WRITEBACK"
	WebhookSideEffect WebhookMode = "SIDE_EFFECT"
	WebhookPreCommit  WebhookMode = "PRE_COMMIT"

	MinPreCommitTimeoutMs     = 200
	MaxPreCommitTimeoutMs     = 10000
	DefaultPreCommitTimeoutMs = 3000
)

// SideEffect is a post-validation effect (or PRE_COMMIT synchronous pre-commit call) of an action.
type SideEffect struct {
	Webhook             string            `json:"webhook,omitempty"`
	WebhookMode         WebhookMode       `json:"webhookMode,omitempty"`
	TimeoutMs           int               `json:"timeoutMs,omitempty"`
	ResponseMapping     map[string]string `json:"responseMapping,omitempty"`
	SandboxMockResponse map[string]any    `json:"sandboxMockResponse,omitempty"`
	NotifyTo            string            `json:"notifyTo,omitempty"`
	Template            string            `json:"template,omitempty"`
	Data                map[string]any    `json:"data,omitempty"`
	Pos                 SourcePos         `json:"-"`
}

// EffectiveTimeoutMs returns the bounded synchronous timeout for a PRE_COMMIT webhook.
func (se SideEffect) EffectiveTimeoutMs() int {
	if se.TimeoutMs <= 0 {
		return DefaultPreCommitTimeoutMs
	}
	return se.TimeoutMs
}

// ActionAI configures how an action is exposed to agents.
type ActionAI struct {
	ExposeToAgents           bool   `yaml:"exposeToAgents" json:"exposeToAgents"`
	AgentHint                string `yaml:"agentHint,omitempty" json:"agentHint,omitempty"`
	RequireHumanConfirmation bool   `yaml:"requireHumanConfirmation" json:"requireHumanConfirmation"`
}

// ActionPermission binds an action to an authorization check.
type ActionPermission struct {
	Relation string `yaml:"relation" json:"relation"`
	On       string `yaml:"on" json:"on"` // "{{param}}" referencing an objectRef parameter
}

// ActionFunction references a function-backed implementation.
type ActionFunction struct {
	Runtime  string   `yaml:"runtime" json:"runtime"` // typescript | python | go
	Ref      string   `yaml:"ref" json:"ref"`
	Webhooks []string `yaml:"webhooks,omitempty" json:"webhooks,omitempty"`
	// EditRelations names, per object type with an authz block, the OpenFGA relation the caller needs on an object
	// the function edits or links without it being a parameter. Types that are missing here may not be touched.
	EditRelations map[string]string `yaml:"editRelations,omitempty" json:"editRelations,omitempty"`
	// SystemReader lets the function of an action type read declared data as a service account.
	SystemReader *SystemReader `yaml:"systemReader,omitempty" json:"systemReader,omitempty"`
}

// SystemReader names a service account and the only properties that a function may read as it (AT017). An administrator
// has to grant the account to the ontology. Everything else is still read as the caller.
type SystemReader struct {
	PrincipalID string              `yaml:"principalId" json:"principalId"`
	ObjectTypes map[string][]string `yaml:"objectTypes" json:"objectTypes"` // object type -> properties
}

// systemReader is nil when at or its function reads only as the caller.
func (at *ActionType) systemReader() *SystemReader {
	if at == nil || at.Function == nil {
		return nil
	}
	return at.Function.SystemReader
}

// String names the account and what is read as it, for example "svc-check: Invoice(number, unitId)".
func (sr *SystemReader) String() string {
	var types []string
	for _, typ := range slices.Sorted(maps.Keys(sr.ObjectTypes)) {
		types = append(types, typ+"("+strings.Join(sr.ObjectTypes[typ], ", ")+")")
	}
	return sr.PrincipalID + ": " + strings.Join(types, ", ")
}

// Covers reports whether sr allows everything that other does. Nil allows nothing.
func (sr *SystemReader) Covers(other *SystemReader) bool {
	if other == nil {
		return true
	}
	if sr == nil || sr.PrincipalID != other.PrincipalID {
		return false
	}
	for typ, props := range other.ObjectTypes {
		allowed, ok := sr.ObjectTypes[typ]
		if !ok {
			return false
		}
		for _, p := range props {
			if !slices.Contains(allowed, p) {
				return false
			}
		}
	}
	return true
}

// ActionType is a governed write operation.
type ActionType struct {
	RID                string                  `json:"rid,omitempty"`
	APIName            string                  `json:"apiName"`
	SourceOntology     string                  `json:"sourceOntology,omitempty"`
	ImportAlias        string                  `json:"importAlias,omitempty"`
	RemoteAPIName      string                  `json:"remoteApiName,omitempty"`
	DisplayName        string                  `json:"displayName"`
	Description        string                  `json:"description,omitempty"`
	I18n               I18nMap                 `json:"i18n,omitempty"`
	Status             SemanticStatus          `json:"status,omitempty"`
	DeprecatedReason   string                  `json:"deprecatedReason,omitempty"`
	ReplacedBy         string                  `json:"replacedBy,omitempty"`
	SunsetAt           string                  `json:"sunsetAt,omitempty"`
	Parameters         map[string]*ActionParam `json:"parameters"`
	ParamOrder         []string                `json:"paramOrder"`
	Sections           []ActionFormSection     `json:"sections,omitempty"`
	SubmissionCriteria []Criterion             `json:"submissionCriteria,omitempty"`
	Rules              []Rule                  `json:"rules,omitempty"`
	Function           *ActionFunction         `json:"function,omitempty"`
	SideEffects        []SideEffect            `json:"sideEffects,omitempty"`
	Permission         *ActionPermission       `json:"permission,omitempty"`
	Approval           *ActionApproval         `json:"approval,omitempty"`
	AI                 ActionAI                `json:"ai"`
	// ActionLog synthesizes a zero-copy virtual [<Action>Log] ObjectType and ActionLog interface
	// backed directly by edits.action_run / edits.object_edit.
	ActionLog bool `json:"actionLog,omitempty"`
	// Undoable controls whether committed runs of this action may be reverted via POST /actionRuns/{rid}/undo.
	// Nil defaults to true.
	Undoable *bool     `yaml:"undoable,omitempty" json:"undoable,omitempty"`
	Pos      SourcePos `json:"-"`
}

// IsFederated reports whether a is a cross-ontology ActionType imported from an upstream ontology (FD004).
func (a *ActionType) IsFederated() bool { return a != nil && a.SourceOntology != "" }

// IsUndoable reports whether committed runs of this action type allow Undo (defaults to true).
func (a *ActionType) IsUndoable() bool {
	return a == nil || a.Undoable == nil || *a.Undoable
}

// PreCommitEffect returns the single PRE_COMMIT synchronous webhook effect on a, or nil.
func (a *ActionType) PreCommitEffect() *SideEffect {
	if a == nil {
		return nil
	}
	for i := range a.SideEffects {
		if a.SideEffects[i].Webhook != "" && a.SideEffects[i].WebhookMode == WebhookPreCommit {
			return &a.SideEffects[i]
		}
	}
	return nil
}

// HasRuleIDs reports whether any rule on a declares an explicit ID for {{rules.<id>}} references.
func (a *ActionType) HasRuleIDs() bool {
	if a == nil {
		return false
	}
	for _, r := range a.Rules {
		if r.ID != "" {
			return true
		}
	}
	return false
}

// WebhookRetry configures webhook retry behavior.
type WebhookRetry struct {
	Max     int    `yaml:"max" json:"max"`
	Backoff string `yaml:"backoff" json:"backoff"` // exponential | fixed
}

// WebhookCompensate is the inverse call for a writeback webhook.
type WebhookCompensate struct {
	Method string         `yaml:"method" json:"method"`
	URL    string         `yaml:"url" json:"url"`
	Body   map[string]any `yaml:"body,omitempty" json:"body,omitempty"`
}

// WebhookAuth configures webhook authentication.
type WebhookAuth struct {
	Type      string           `yaml:"type" json:"type"` // none | bearer | basic | oauth2 | oauth2_client_credentials | hmac_sha256
	SecretRef string           `yaml:"secretRef,omitempty" json:"secretRef,omitempty"`
	OAuth2    *ConnectorOAuth2 `yaml:"oauth2,omitempty" json:"oauth2,omitempty"`
}

// Webhook is an external HTTP call usable as an action side effect.
type Webhook struct {
	Name       string             `yaml:"name" json:"name"`
	Method     string             `yaml:"method" json:"method"`
	URL        string             `yaml:"url" json:"url"`
	Auth       WebhookAuth        `yaml:"auth" json:"auth"`
	OAuth2     *ConnectorOAuth2   `yaml:"oauth2,omitempty" json:"oauth2,omitempty"`
	TLS        *TLSSpec           `yaml:"tls,omitempty" json:"tls,omitempty"`
	Body       map[string]any     `yaml:"body,omitempty" json:"body,omitempty"`
	TimeoutMs  int                `yaml:"timeoutMs" json:"timeoutMs"`
	Retry      WebhookRetry       `yaml:"retry" json:"retry"`
	Compensate *WebhookCompensate `yaml:"compensate,omitempty" json:"compensate,omitempty"`
	Pos        SourcePos          `yaml:"-" json:"-"`
}

// MigrationKind enumerates the supported schema migrations.
type MigrationKind string

const (
	MigRenameProperty    MigrationKind = "renameProperty"
	MigDropProperty      MigrationKind = "dropProperty"
	MigCastProperty      MigrationKind = "castProperty"
	MigDropObjectType    MigrationKind = "dropObjectType"
	MigRenameObjectType  MigrationKind = "renameObjectType"
	MigBackfill          MigrationKind = "backfill"
	MigTransformProperty MigrationKind = "transformProperty"
	MigDropAllEdits      MigrationKind = "dropAllEdits"
)

// Migration declares an intentional breaking change between versions.
type Migration struct {
	Type       MigrationKind `yaml:"type" json:"type"`
	ID         string        `yaml:"id,omitempty" json:"id,omitempty"`
	ObjectType string        `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	From       string        `yaml:"from,omitempty" json:"from,omitempty"`
	To         string        `yaml:"to,omitempty" json:"to,omitempty"`
	Property   string        `yaml:"property,omitempty" json:"property,omitempty"`
	Timezone   string        `yaml:"timezone,omitempty" json:"timezone,omitempty"`
	Default    any           `yaml:"default,omitempty" json:"default,omitempty"`
	Expr       string        `yaml:"expr,omitempty" json:"expr,omitempty"`
	Pos        SourcePos     `yaml:"-" json:"-"`
}

// UnmarshalYAML accepts both standard {type: renameObjectType, from, to} and shorthand
// {renameObjectType: {from, to}} migration forms.
func (m *Migration) UnmarshalYAML(value *yaml.Node) error {
	type plainMigration Migration
	type rawMigration struct {
		plainMigration   `yaml:",inline"`
		RenameObjectType *struct {
			From string `yaml:"from"`
			To   string `yaml:"to"`
		} `yaml:"renameObjectType"`
	}
	var raw rawMigration
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*m = Migration(raw.plainMigration)
	if raw.RenameObjectType != nil {
		if m.Type != "" && m.Type != MigRenameObjectType {
			return fmt.Errorf("migration cannot declare both type %q and renameObjectType shorthand", m.Type)
		}
		m.Type = MigRenameObjectType
		if m.From == "" {
			m.From = raw.RenameObjectType.From
		}
		if m.To == "" {
			m.To = raw.RenameObjectType.To
		}
	}
	return nil
}

// Key identifies a migration across versions. OMS records the keys it has executed, so a
// migration that stays in the sources runs once; an explicit id lets the same change (for example
// a second dropAllEdits of one object type) run again.
func (m Migration) Key() string {
	if m.ID != "" {
		return "id:" + m.ID
	}
	return strings.Join([]string{string(m.Type), m.ObjectType, m.Property, m.From, m.To}, ":")
}
