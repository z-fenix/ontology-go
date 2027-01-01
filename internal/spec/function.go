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

// FunctionKind selects standard runtime/CEL functions vs declarative read-only AIP Logic (llm).
type FunctionKind string

const (
	FunctionKindRuntime FunctionKind = "runtime"
	FunctionKindLLM     FunctionKind = "llm"
)

// LLMModelSpec configures the model preference and sampling parameters for an AIP Logic function.
type LLMModelSpec struct {
	Provider    string   `yaml:"provider,omitempty" json:"provider,omitempty"`
	Name        string   `yaml:"name,omitempty" json:"name,omitempty"`
	Temperature *float64 `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	MaxTokens   int      `yaml:"maxTokens,omitempty" json:"maxTokens,omitempty"`
}

// LLMPromptSpec defines the system instructions, parameterized prompt template, and context budget.
type LLMPromptSpec struct {
	System           string `yaml:"system,omitempty" json:"system,omitempty"`
	Template         string `yaml:"template" json:"template"`
	ContextMaxHops   int    `yaml:"contextMaxHops,omitempty" json:"contextMaxHops,omitempty"`
	ContextMaxTokens int    `yaml:"contextMaxTokens,omitempty" json:"contextMaxTokens,omitempty"`
}

const (
	MaxLLMMediaInputs   = 4
	MinLLMMediaMaxPages = 1
	MaxLLMMediaMaxPages = 20
)

// LLMMediaInputSpec binds a mediaReference, array<mediaReference>, or attachment property
// on an objectRef<T> parameter into an AIP Logic multimodal prompt (FT008).
type LLMMediaInputSpec struct {
	Param    string `yaml:"param" json:"param"`
	Property string `yaml:"property" json:"property"`
	MaxPages int    `yaml:"maxPages,omitempty" json:"maxPages,omitempty"`
}

// LLMReplayMediaStub supplies deterministic multimodal metadata/bytes for explicit replay & eval modes.
type LLMReplayMediaStub struct {
	Param        string   `yaml:"param,omitempty" json:"param,omitempty"`
	ObjectType   string   `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	PK           string   `yaml:"pk,omitempty" json:"pk,omitempty"`
	Property     string   `yaml:"property" json:"property"`
	DocumentID   string   `yaml:"documentId,omitempty" json:"documentId,omitempty"`
	AttachmentID string   `yaml:"attachmentId,omitempty" json:"attachmentId,omitempty"`
	MediaSet     string   `yaml:"mediaSet,omitempty" json:"mediaSet,omitempty"`
	Filename     string   `yaml:"filename,omitempty" json:"filename,omitempty"`
	MimeType     string   `yaml:"mimeType" json:"mimeType"`
	SizeBytes    int64    `yaml:"sizeBytes,omitempty" json:"sizeBytes,omitempty"`
	PageCount    int      `yaml:"pageCount,omitempty" json:"pageCount,omitempty"`
	DataBase64   string   `yaml:"dataBase64,omitempty" json:"dataBase64,omitempty"`
	Markings     []string `yaml:"markings,omitempty" json:"markings,omitempty"`
}

// LLMToolCallFixture records one deterministic read-only tool invocation for replay/eval mode.
type LLMToolCallFixture struct {
	Tool   string         `yaml:"tool" json:"tool"`
	Input  map[string]any `yaml:"input,omitempty" json:"input,omitempty"`
	Output any            `yaml:"output,omitempty" json:"output,omitempty"`
}

// LLMReplayFixture supplies a deterministic recorded LLM response for explicit replay/CI mode.
type LLMReplayFixture struct {
	Match        map[string]any       `yaml:"match,omitempty" json:"match,omitempty"`
	ToolCalls    []LLMToolCallFixture `yaml:"toolCalls,omitempty" json:"toolCalls,omitempty"`
	MediaStubs   []LLMReplayMediaStub `yaml:"mediaStubs,omitempty" json:"mediaStubs,omitempty"`
	BlockOutputs map[string]any       `yaml:"blockOutputs,omitempty" json:"blockOutputs,omitempty"`
	Output       any                  `yaml:"output,omitempty" json:"output,omitempty"`
	InputTokens  int64                `yaml:"inputTokens,omitempty" json:"inputTokens,omitempty"`
	OutputTokens int64                `yaml:"outputTokens,omitempty" json:"outputTokens,omitempty"`
}

// Supported block kinds in a declarative block-based AIP Logic DAG (FT011).
const (
	LogicBlockQueryObjects  = "query_objects"
	LogicBlockCallFunction  = "call_function"
	LogicBlockCELCompute    = "cel_compute"
	LogicBlockLLMStructured = "llm_structured"
	LogicBlockConditional   = "conditional"
)

// LLMLogicBlock defines one node in a declarative block-based AIP Logic directed acyclic graph (FT011).
type LLMLogicBlock struct {
	ID            string         `yaml:"id" json:"id"`
	Kind          string         `yaml:"kind" json:"kind"`
	DisplayName   string         `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	DependsOn     []string       `yaml:"dependsOn,omitempty" json:"dependsOn,omitempty"`
	ObjectType    string         `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	InterfaceType string         `yaml:"interfaceType,omitempty" json:"interfaceType,omitempty"`
	Where         map[string]any `yaml:"where,omitempty" json:"where,omitempty"`
	OrderBy       string         `yaml:"orderBy,omitempty" json:"orderBy,omitempty"`
	Limit         int            `yaml:"limit,omitempty" json:"limit,omitempty"`
	FunctionType  string         `yaml:"functionType,omitempty" json:"functionType,omitempty"`
	Arguments     map[string]any `yaml:"arguments,omitempty" json:"arguments,omitempty"`
	Expression    string         `yaml:"expression,omitempty" json:"expression,omitempty"`
	Model         *LLMModelSpec  `yaml:"model,omitempty" json:"model,omitempty"`
	Prompt        *LLMPromptSpec `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	OutputSchema  map[string]any `yaml:"outputSchema,omitempty" json:"outputSchema,omitempty"`
	Condition     string         `yaml:"condition,omitempty" json:"condition,omitempty"`
	Then          any            `yaml:"then,omitempty" json:"then,omitempty"`
	Else          any            `yaml:"else,omitempty" json:"else,omitempty"`
}

// LLMFunctionSpec holds the declarative specification for a read-only AIP Logic (kind: llm) function.
type LLMFunctionSpec struct {
	Model          LLMModelSpec        `yaml:"model,omitempty" json:"model,omitempty"`
	Prompt         LLMPromptSpec       `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Blocks         []LLMLogicBlock     `yaml:"blocks,omitempty" json:"blocks,omitempty"`
	ResultBlock    string              `yaml:"resultBlock,omitempty" json:"resultBlock,omitempty"`
	MediaInputs    []LLMMediaInputSpec `yaml:"mediaInputs,omitempty" json:"mediaInputs,omitempty"`
	AllowedTools   []string            `yaml:"allowedTools,omitempty" json:"allowedTools,omitempty"`
	OutputSchema   map[string]any      `yaml:"outputSchema,omitempty" json:"outputSchema,omitempty"`
	MaxRetries     int                 `yaml:"maxRetries,omitempty" json:"maxRetries,omitempty"`
	PromptVersion  string              `yaml:"promptVersion,omitempty" json:"promptVersion,omitempty"`
	CitationPolicy string              `yaml:"citationPolicy,omitempty" json:"citationPolicy,omitempty"`
	ReplayFixtures []LLMReplayFixture  `yaml:"replayFixtures,omitempty" json:"replayFixtures,omitempty"`
}

var logicBlockExprHook func(expr string, requireBool bool) error

// SetLogicBlockExprHook registers the CEL validator for llm.blocks cel_compute / conditional expressions.
func SetLogicBlockExprHook(fn func(expr string, requireBool bool) error) {
	logicBlockExprHook = fn
}

// BlockByID finds a declared block inside an AIP Logic specification.
func (s *LLMFunctionSpec) BlockByID(id string) *LLMLogicBlock {
	if s == nil {
		return nil
	}
	for i := range s.Blocks {
		if s.Blocks[i].ID == id {
			return &s.Blocks[i]
		}
	}
	return nil
}

// EffectiveResultBlockID returns the block id whose output becomes the function's return value.
func (s *LLMFunctionSpec) EffectiveResultBlockID() string {
	if s == nil || len(s.Blocks) == 0 {
		return ""
	}
	if strings.TrimSpace(s.ResultBlock) != "" {
		return strings.TrimSpace(s.ResultBlock)
	}
	return s.Blocks[len(s.Blocks)-1].ID
}

// IsMultimodalPropertyType reports whether tr is mediaReference, array<mediaReference>, or attachment.
func IsMultimodalPropertyType(tr TypeRef) bool {
	if tr.Base == TMediaReference && tr.Elem == nil {
		return true
	}
	if tr.Base == TAttachment && tr.Elem == nil {
		return true
	}
	if tr.Base == TArray && tr.Elem != nil && tr.Elem.Base == TMediaReference && tr.Elem.Elem == nil {
		return true
	}
	return false
}

// AllowedReadOnlyLogicTools enumerates the read-only Ontology tools permitted inside AIP Logic.
var AllowedReadOnlyLogicTools = map[string]bool{
	"ontology_describe":    true,
	"objects_search":       true,
	"objects_get":          true,
	"objects_links":        true,
	"objects_aggregate":    true,
	"objects_context":      true,
	"timeseries_points":    true,
	"search_media_chunks":  true,
	"inspect_object_media": true,
}

// FunctionType is a governed read-only compute function over Ontology objects and declared webhooks.
type FunctionType struct {
	RID              string                    `json:"rid,omitempty"`
	APIName          string                    `json:"apiName"`
	SourceOntology   string                    `json:"sourceOntology,omitempty"`
	ImportAlias      string                    `json:"importAlias,omitempty"`
	RemoteAPIName    string                    `json:"remoteApiName,omitempty"`
	Kind             FunctionKind              `json:"kind,omitempty"`
	DisplayName      string                    `json:"displayName"`
	Description      string                    `json:"description,omitempty"`
	I18n             I18nMap                   `json:"i18n,omitempty"`
	Status           SemanticStatus            `json:"status,omitempty"`
	DeprecatedReason string                    `json:"deprecatedReason,omitempty"`
	ReplacedBy       string                    `json:"replacedBy,omitempty"`
	SunsetAt         string                    `json:"sunsetAt,omitempty"`
	Parameters       map[string]*FunctionParam `json:"parameters"`
	ParamOrder       []string                  `json:"paramOrder"`
	Output           FunctionOutput            `json:"output"`
	Function         ActionFunction            `json:"function,omitempty"`
	Expression       string                    `json:"expression,omitempty"` // optional declarative CEL expression
	LLM              *LLMFunctionSpec          `json:"llm,omitempty"`        // optional read-only AIP Logic specification
	Webhooks         []string                  `json:"webhooks,omitempty"`
	AI               FunctionAI                `json:"ai"`
	Pos              SourcePos                 `json:"-"`
}

// EffectiveKind returns FunctionKindLLM when kind is llm or llm spec is set, else FunctionKindRuntime.
func (ft *FunctionType) EffectiveKind() FunctionKind {
	if ft != nil && (ft.Kind == FunctionKindLLM || ft.LLM != nil) {
		return FunctionKindLLM
	}
	return FunctionKindRuntime
}

// IsLLM reports whether ft is a declarative read-only AIP Logic (kind: llm) function.
func (ft *FunctionType) IsLLM() bool { return ft.EffectiveKind() == FunctionKindLLM }

// IsFederated reports whether ft is a cross-ontology FunctionType imported from an upstream ontology (FD004).
func (ft *FunctionType) IsFederated() bool { return ft != nil && ft.SourceOntology != "" }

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
