package spec

import "strings"

// MaxStructDepth bounds nested struct field definitions (OT020).
const MaxStructDepth = 3

// StructField is a typed member of a struct property or function payload.
type StructField struct {
	APIName     string                  `json:"apiName"`
	Type        TypeRef                 `json:"type"`
	Required    bool                    `json:"required,omitempty"`
	ValueType   string                  `json:"valueType,omitempty"`
	Constraints Constraints             `json:"constraints,omitempty"`
	Fields      map[string]*StructField `json:"fields,omitempty"`
	FieldOrder  []string                `json:"fieldOrder,omitempty"`
}

// LookupStructField resolves a non-empty sub-path (e.g. ["hangar", "bay"]) inside a struct field map.
func LookupStructField(fields map[string]*StructField, subPath []string) (*StructField, bool) {
	if len(subPath) == 0 || len(fields) == 0 {
		return nil, false
	}
	cur := fields[subPath[0]]
	if cur == nil {
		return nil, false
	}
	for _, seg := range subPath[1:] {
		if cur.Type.Base != TStruct || len(cur.Fields) == 0 {
			return nil, false
		}
		cur = cur.Fields[seg]
		if cur == nil {
			return nil, false
		}
	}
	return cur, true
}

// FunctionDataKind classifies a read-only FunctionType parameter or return value.
type FunctionDataKind string

const (
	FKindValue         FunctionDataKind = "value"         // scalar, geopoint, attachment, struct, array<T>
	FKindObjectRef     FunctionDataKind = "objectRef"     // objectRef<T> or objectRef<@Iface>
	FKindObjectRefList FunctionDataKind = "objectRefList" // objectRefList<T> or objectRefList<@Iface>
	FKindObjectSet     FunctionDataKind = "objectSet"     // objectSet<T> or objectSet<@Iface> (parameter only)
)

// FunctionDataType is the resolved type of a FunctionType parameter or return value.
type FunctionDataType struct {
	Kind       FunctionDataKind `json:"kind"`
	Value      TypeRef          `json:"value,omitempty"`
	ObjectType string           `json:"objectType,omitempty"`
	Interface  string           `json:"interface,omitempty"`
}

func (t FunctionDataType) String() string {
	target := t.ObjectType
	if t.Interface != "" {
		target = "@" + t.Interface
	}
	switch t.Kind {
	case FKindObjectRef:
		return "objectRef<" + target + ">"
	case FKindObjectRefList:
		return "objectRefList<" + target + ">"
	case FKindObjectSet:
		return "objectSet<" + target + ">"
	default:
		return t.Value.String()
	}
}

// FunctionParam is one input parameter of a read-only FunctionType.
type FunctionParam struct {
	APIName     string                  `json:"apiName"`
	DisplayName string                  `json:"displayName,omitempty"`
	Description string                  `json:"description,omitempty"`
	I18n        I18nMap                 `json:"i18n,omitempty"`
	Type        FunctionDataType        `json:"type"`
	Required    bool                    `json:"required"`
	Default     any                     `json:"default,omitempty"`
	ValueType   string                  `json:"valueType,omitempty"`
	Constraints Constraints             `json:"constraints,omitempty"`
	Fields      map[string]*StructField `json:"fields,omitempty"`
	FieldOrder  []string                `json:"fieldOrder,omitempty"`
	Pos         SourcePos               `json:"-"`
}

// FunctionOutput describes the return type of a read-only FunctionType.
type FunctionOutput struct {
	Type       FunctionDataType        `json:"type"`
	Fields     map[string]*StructField `json:"fields,omitempty"`
	FieldOrder []string                `json:"fieldOrder,omitempty"`
}

// FunctionAI controls exposure of a read-only FunctionType to AI agents (MCP).
type FunctionAI struct {
	ExposeToAgents bool   `yaml:"exposeToAgents" json:"exposeToAgents"`
	AgentHint      string `yaml:"agentHint,omitempty" json:"agentHint,omitempty"`
}

// FunctionType is a governed read-only compute function over Ontology objects and declared webhooks.
type FunctionType struct {
	RID         string                    `json:"rid,omitempty"`
	APIName     string                    `json:"apiName"`
	DisplayName string                    `json:"displayName"`
	Description string                    `json:"description,omitempty"`
	I18n        I18nMap                   `json:"i18n,omitempty"`
	Parameters  map[string]*FunctionParam `json:"parameters"`
	ParamOrder  []string                  `json:"paramOrder"`
	Output      FunctionOutput            `json:"output"`
	Function    ActionFunction            `json:"function,omitempty"`
	Expression  string                    `json:"expression,omitempty"` // optional declarative CEL expression (mutually exclusive with Function)
	Webhooks    []string                  `json:"webhooks,omitempty"`
	AI          FunctionAI                `json:"ai"`
	Pos         SourcePos                 `json:"-"`
}

// AllowedWebhooks returns the deduplicated list of webhook names this FunctionType may call.
func (ft *FunctionType) AllowedWebhooks() []string {
	if ft == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{ft.Webhooks, ft.Function.Webhooks} {
		for _, w := range list {
			w = strings.TrimSpace(w)
			if w != "" && !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	return out
}
