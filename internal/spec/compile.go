package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxPropertiesPerObjectType is the MVP limit (OT004).
const MaxPropertiesPerObjectType = 500

var knownKinds = []string{"ontology", "cipherChannel", "cipherChannels", "codeRule", "codeRules", "valueTypes", "sharedProperties", "objectType", "objectTypes", "linkTypes",
	"actionType", "actionTypes", "functionType", "functionTypes", "functionTest", "functionTests", "skillType", "skillTypes", "agentType", "agentTypes", "webhooks", "migrations", "interfaceType", "interfaceTypes",
	"automationType", "automationTypes", "objectView", "objectViews", "workshopApp", "workshopApps", "writebackSink", "writebackSinks", "eventSubscription", "eventSubscriptions"}

type located[T any] struct {
	v    T
	node *yaml.Node
	file string
}

type rawOntology struct {
	APIName        string               `yaml:"apiName"`
	DisplayName    string               `yaml:"displayName"`
	Description    string               `yaml:"description"`
	I18n           I18nMap              `yaml:"i18n"`
	ActionLogs     bool                 `yaml:"actionLogs"`
	Connectors     map[string]Connector `yaml:"connectors"`
	CipherChannels []CipherChannel      `yaml:"cipherChannels"`
	Exports        *OntologyExports     `yaml:"exports"`
	Imports        []OntologyImport     `yaml:"imports"`
}

type rawValueType struct {
	APIName     string      `yaml:"apiName"`
	BaseType    string      `yaml:"baseType"`
	Dimension   string      `yaml:"dimension"`
	Unit        string      `yaml:"unit"`
	Constraints Constraints `yaml:"constraints"`
}

type rawProperty struct {
	DisplayName       string                 `yaml:"displayName"`
	Description       string                 `yaml:"description"`
	I18n              I18nMap                `yaml:"i18n"`
	Status            string                 `yaml:"status"`
	DeprecatedReason  string                 `yaml:"deprecatedReason"`
	ReplacedBy        string                 `yaml:"replacedBy"`
	SunsetAt          string                 `yaml:"sunsetAt"`
	Aliases           []string               `yaml:"aliases"`
	AIHints           string                 `yaml:"aiHints"`
	Type              string                 `yaml:"type"`
	Required          bool                   `yaml:"required"`
	Unique            bool                   `yaml:"unique"`
	CodeRule          string                 `yaml:"codeRule"`
	SharedProperty    string                 `yaml:"sharedProperty"`
	ValueType         string                 `yaml:"valueType"`
	Constraints       Constraints            `yaml:"constraints"`
	Sensitivity       string                 `yaml:"sensitivity"`
	Markings          []string               `yaml:"markings"`
	VisibleToRelation string                 `yaml:"visibleToRelation"`
	DerivedFrom       string                 `yaml:"derivedFrom"`
	Derived           *DerivedSpec           `yaml:"derived"`
	RenderHints       *PropertyRenderHints   `yaml:"renderHints"`
	MediaConstraint   *MediaConstraint       `yaml:"mediaConstraint"`
	Cipher            *PropertyCipherConfig  `yaml:"cipher"`
	MaskingPolicy     *PropertyMaskingPolicy `yaml:"maskingPolicy"`
	RequirePurpose    *bool                  `yaml:"requirePurpose"`
	AllowedPurposes   []string               `yaml:"allowedPurposes"`
	TimeSeries        *TimeSeriesConfig      `yaml:"timeseries"`
}

type rawDatasource struct {
	ID                     string            `yaml:"id"`
	Connector              string            `yaml:"connector"`
	Table                  string            `yaml:"table"`
	Dataset                string            `yaml:"dataset"`
	DatasetBranch          string            `yaml:"datasetBranch"`
	PrimaryKeyColumn       string            `yaml:"primaryKeyColumn"`
	Lifecycle              string            `yaml:"lifecycle"`
	Priority               int               `yaml:"priority"`
	Mode                   string            `yaml:"mode"`
	SyncMode               string            `yaml:"syncMode"`
	FullReconcileEveryRuns int               `yaml:"fullReconcileEveryRuns"`
	ReplicationSlot        string            `yaml:"replicationSlot"`
	Publication            string            `yaml:"publication"`
	Endpoint               string            `yaml:"endpoint"`
	ItemsPath              string            `yaml:"itemsPath"`
	ColumnMapping          map[string]string `yaml:"columnMapping"`
	ConflictStrategy       string            `yaml:"conflictStrategy"`
	TimestampColumn        string            `yaml:"timestampColumn"`
	TransformSQL           string            `yaml:"transformSql"`
	SchemaDriftPolicy      string            `yaml:"schemaDriftPolicy"`
}

// properties are read directly from the YAML node to keep per-key positions.
type rawObjectType struct {
	APIName            string                    `yaml:"apiName"`
	DisplayName        string                    `yaml:"displayName"`
	Description        string                    `yaml:"description"`
	I18n               I18nMap                   `yaml:"i18n"`
	Status             string                    `yaml:"status"`
	DeprecatedReason   string                    `yaml:"deprecatedReason"`
	ReplacedBy         string                    `yaml:"replacedBy"`
	SunsetAt           string                    `yaml:"sunsetAt"`
	Aliases            []string                  `yaml:"aliases"`
	AIHints            string                    `yaml:"aiHints"`
	Retention          *ObjectRetentionPolicy    `yaml:"retention"`
	PrimaryKey         string                    `yaml:"primaryKey"`
	PrimaryKeyStrategy *PrimaryKeyStrategy       `yaml:"primaryKeyStrategy"`
	TitleProperty      string                    `yaml:"titleProperty"`
	Datasource         *rawDatasource            `yaml:"datasource"`
	Datasources        []rawDatasource           `yaml:"datasources"`
	Authz              *ObjectAuthz              `yaml:"authz"`
	RestrictedView     *RestrictedViewPolicy     `yaml:"restrictedView"`
	Markings           []string                  `yaml:"markings"`
	RequirePurpose     *bool                     `yaml:"requirePurpose"`
	AllowedPurposes    []string                  `yaml:"allowedPurposes"`
	MarkingInheritance *MarkingInheritancePolicy `yaml:"markingInheritance"`
	WritePolicy        *WritePolicy              `yaml:"writePolicy"`
	EntityResolution   *EntityResolutionPolicy   `yaml:"entityResolution"`
	StateMachine       *StateMachineSpec         `yaml:"stateMachine"`
	TenantScope        string                    `yaml:"tenantScope"`
	PKReuse            string                    `yaml:"pkReuse"`
	Search             *SearchConfig             `yaml:"search"`
	HealthChecks       *HealthChecksConfig       `yaml:"healthChecks"`
	Indexes            []ObjectIndex             `yaml:"indexes"`
	// Implements lists the interface types (Spec 7.2) this object type satisfies.
	Implements []string `yaml:"implements"`
}

// rawInterfaceType is the YAML shape of an `interfaceType`/`interfaceTypes` block.
type rawInterfaceType struct {
	APIName          string          `yaml:"apiName"`
	DisplayName      string          `yaml:"displayName"`
	Description      string          `yaml:"description"`
	I18n             I18nMap         `yaml:"i18n"`
	Status           string          `yaml:"status"`
	DeprecatedReason string          `yaml:"deprecatedReason"`
	ReplacedBy       string          `yaml:"replacedBy"`
	SunsetAt         string          `yaml:"sunsetAt"`
	Extends          []string        `yaml:"extends"`
	Links            []InterfaceLink `yaml:"links"`
}

type rawLinkSide struct {
	ObjectType  string `yaml:"objectType"`
	APIName     string `yaml:"apiName"`
	Cardinality string `yaml:"cardinality"`
}

type rawLinkType struct {
	APIName          string         `yaml:"apiName"`
	DisplayName      string         `yaml:"displayName"`
	I18n             I18nMap        `yaml:"i18n"`
	Status           string         `yaml:"status"`
	DeprecatedReason string         `yaml:"deprecatedReason"`
	ReplacedBy       string         `yaml:"replacedBy"`
	SunsetAt         string         `yaml:"sunsetAt"`
	TargetOntology   string         `yaml:"targetOntology"`
	From             rawLinkSide    `yaml:"from"`
	To               rawLinkSide    `yaml:"to"`
	ForeignKey       *ForeignKey    `yaml:"foreignKey"`
	JoinTable        *JoinTable     `yaml:"joinTable"`
	ViaObjectType    *ViaObjectType `yaml:"viaObjectType"`
}

type compiler struct {
	diags            Diagnostics
	upstream         map[string]*CompiledOntology
	importByAlias    map[string]*CompiledOntology
	importByName     map[string]OntologyImport
	ontologies       []located[rawOntology]
	cipherChannels   []located[CipherChannel]
	codeRules        []located[CodeRule]
	valueTypes       []located[rawValueType]
	sharedProperties []located[rawSharedProperty]
	objectTypes      []located[rawObjectType]
	linkTypes        []located[rawLinkType]
	actionTypes      []located[rawActionType]
	webhooks         []located[Webhook]
	migrations       []located[Migration]
	linkNames        map[string]map[string]string // objectType -> navigation name -> link apiName
	reverseLinkNames map[string]map[string]string // "<providerOnt>.<targetOT>" -> reverseNavName -> link apiName
	out              *CompiledOntology
	// interfaceTypes holds interfaceType/interfaceTypes blocks, compiled before object types so
	// that an object type's `implements` list can be checked against known interfaces.
	interfaceTypes []located[rawInterfaceType]
	// automationTypes holds automationType/automationTypes blocks, compiled last (after action
	// types) so action.type can be checked against known action types.
	automationTypes []located[rawAutomationType]
	// functionTypes holds read-only functionType/functionTypes blocks.
	functionTypes []located[rawFunctionType]
	// functionTests holds declarative contract regression tests for functionTypes (FT010).
	functionTests []located[rawFunctionTest]
	// objectViews and workshopApps hold declarative UI views compiled after actions/links/objects.
	objectViews        []located[ObjectView]
	workshopApps       []located[WorkshopApp]
	writebackSinks     []located[rawWritebackSink]
	eventSubscriptions []located[rawEventSubscription]
	skillTypes         []located[rawSkillType]
	agentTypes         []located[rawAgentType]
}

// Compile turns loaded files into a CompiledOntology, collecting all diagnostics.
// The returned ontology may be partial when diagnostics contain errors.
func Compile(files []*File) (*CompiledOntology, Diagnostics) {
	return CompileWithOptions(files, CompileOptions{})
}

// CompileWithOptions compiles loaded files with optional same-organization upstream ontologies
// for cross-ontology federation (FD001/FD002).
func CompileWithOptions(files []*File, opts CompileOptions) (*CompiledOntology, Diagnostics) {
	up := opts.Upstream
	if up == nil {
		up = map[string]*CompiledOntology{}
	}
	c := &compiler{
		upstream:         up,
		importByAlias:    map[string]*CompiledOntology{},
		importByName:     map[string]OntologyImport{},
		linkNames:        map[string]map[string]string{},
		reverseLinkNames: map[string]map[string]string{},
		out: &CompiledOntology{
			Connectors:         map[string]Connector{},
			CipherChannels:     map[string]*CipherChannel{},
			CodeRules:          map[string]*CodeRule{},
			ValueTypes:         map[string]*ValueType{},
			SharedProperties:   map[string]*SharedProperty{},
			ObjectTypes:        map[string]*ObjectType{},
			InterfaceTypes:     map[string]*InterfaceType{},
			LinkTypes:          map[string]*LinkType{},
			ActionTypes:        map[string]*ActionType{},
			FunctionTypes:      map[string]*FunctionType{},
			FunctionTests:      map[string]*FunctionTest{},
			Webhooks:           map[string]*Webhook{},
			Automations:        map[string]*AutomationType{},
			ObjectViews:        map[string]*ObjectView{},
			WorkshopApps:       map[string]*WorkshopApp{},
			WritebackSinks:     map[string]*WritebackSink{},
			EventSubscriptions: map[string]*EventSubscription{},
			SkillTypes:         map[string]*SkillType{},
			AgentTypes:         map[string]*AgentType{},
		},
	}
	for _, f := range files {
		c.collect(f)
	}
	c.compileOntology()
	c.compileImports()
	for _, l := range c.cipherChannels {
		c.compileCipherChannel(l)
	}
	for _, l := range c.codeRules {
		c.compileCodeRule(l)
	}
	for _, l := range c.valueTypes {
		c.compileValueType(l)
	}
	for _, l := range c.sharedProperties {
		c.compileSharedProperty(l)
	}
	for _, l := range c.interfaceTypes {
		c.compileInterfaceType(l)
	}
	for _, l := range c.objectTypes {
		c.compileObjectType(l)
	}
	c.compileTypeExports()
	for _, l := range c.linkTypes {
		c.compileLinkType(l)
	}
	for _, l := range c.objectTypes {
		if ot := c.out.ObjectTypes[l.v.APIName]; ot != nil {
			c.checkHealthChecks(l.file, l.node, "objectTypes."+l.v.APIName, ot)
			c.checkRestrictedView(l.file, l.node, "objectTypes."+l.v.APIName, ot)
			c.checkPropertyMaskingPolicies(l.file, l.node, "objectTypes."+l.v.APIName, ot)
			c.checkObjectTypePurposeBinding(l.file, l.node, "objectTypes."+l.v.APIName, ot, l.v.RequirePurpose)
			c.checkMarkingInheritanceAndWritePolicy(l.file, l.node, "objectTypes."+l.v.APIName, ot)
			c.checkIndexes(l.file, l.node, "objectTypes."+l.v.APIName, ot)
		}
	}
	c.resolveInterfaceInheritance()
	c.checkInterfaceLinks()
	c.checkExportedInterfaceContracts()
	for _, l := range c.objectTypes {
		if ot := c.out.ObjectTypes[l.v.APIName]; ot != nil {
			c.checkImplements(l.file, l.node, "objectTypes."+l.v.APIName, ot, ot.Implements)
		}
	}
	for _, l := range c.webhooks {
		c.compileWebhook(l)
	}
	c.materializeExportedFunctions()
	for _, l := range c.functionTypes {
		c.compileFunctionType(l)
	}
	for _, l := range c.functionTests {
		c.compileFunctionTest(l)
	}
	c.checkDerivedProperties()
	c.checkTimeSeriesProperties()
	for _, l := range c.actionTypes {
		c.compileActionType(l)
	}
	c.compileKineticExports()
	c.materializeExportedActions()
	for _, l := range c.objectTypes {
		if ot := c.out.ObjectTypes[l.v.APIName]; ot != nil {
			c.checkStateMachine(l.file, l.node, "objectTypes."+l.v.APIName, ot)
		}
	}
	c.synthesizeActionLogs()
	for _, l := range c.skillTypes {
		c.compileSkillType(l)
	}
	for _, l := range c.agentTypes {
		c.compileAgentType(l)
	}
	c.checkAgentDelegationDAG()
	for _, l := range c.automationTypes {
		c.compileAutomationType(l)
	}
	for _, l := range c.objectViews {
		c.compileObjectView(l)
	}
	for _, l := range c.workshopApps {
		c.compileWorkshopApp(l)
	}
	c.checkWorkshopCrossAppNavigation()
	c.checkWorkshopEmbeddedModules()
	for _, l := range c.writebackSinks {
		c.compileWritebackSink(l)
	}
	for _, l := range c.eventSubscriptions {
		c.compileEventSubscription(l)
	}
	for i, l := range c.migrations {
		c.compileMigration(l, i)
	}
	c.validateLifecycleAndSunsets()
	c.out.Lineage = BuildLineage(c.out)
	if !c.diags.HasErrors(false) {
		sum, err := checksum(c.out)
		if err != nil {
			c.errf("G000", SourcePos{}, "", "checksum: %v", err)
		} else {
			c.out.Checksum = sum
		}
	}
	c.diags.Sort()
	return c.out, c.diags
}

// ---------- diagnostics helpers ----------

func (c *compiler) errf(code string, pos SourcePos, p, format string, args ...any) {
	c.diags = append(c.diags, Diagnostic{Code: code, Severity: SevError, Message: fmt.Sprintf(format, args...), Path: p, Pos: pos})
}

func (c *compiler) warnf(code string, pos SourcePos, p, format string, args ...any) {
	c.diags = append(c.diags, Diagnostic{Code: code, Severity: SevWarning, Message: fmt.Sprintf(format, args...), Path: p, Pos: pos})
}

func (c *compiler) decode(file string, n *yaml.Node, out any, p string) bool {
	if err := n.Decode(out); err != nil {
		c.errf("G005", posOf(file, n), p, "invalid structure: %v", err)
		return false
	}
	return true
}

// checkKeys reports unknown fields (G005) so typos are never silently ignored.
func (c *compiler) checkKeys(file string, n *yaml.Node, p string, allowed ...string) {
	set := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		set[a] = true
	}
	for _, e := range mapEntries(n) {
		if !set[e.key.Value] {
			c.errf("G005", posOf(file, e.key), p, "unknown field %q%s", e.key.Value, didYouMean(e.key.Value, allowed))
		}
	}
}

// ---------- collection ----------

func (c *compiler) collect(f *File) {
	root := f.Root
	if root.Kind != yaml.MappingNode || len(root.Content) != 2 {
		c.errf("G006", posOf(f.Path, root), "", "a file must contain exactly one top-level kind key (one of %s)", strings.Join(knownKinds, ", "))
		return
	}
	key, val := root.Content[0], root.Content[1]
	switch key.Value {
	case "ontology":
		var r rawOntology
		if c.decode(f.Path, val, &r, "ontology") {
			c.ontologies = append(c.ontologies, located[rawOntology]{r, val, f.Path})
		}
	case "cipherChannel":
		var r CipherChannel
		if c.decode(f.Path, val, &r, "cipherChannel") {
			c.cipherChannels = append(c.cipherChannels, located[CipherChannel]{r, val, f.Path})
		}
	case "cipherChannels":
		c.eachItem(f, val, "cipherChannels", func(n *yaml.Node) {
			var r CipherChannel
			if c.decode(f.Path, n, &r, "cipherChannels") {
				c.cipherChannels = append(c.cipherChannels, located[CipherChannel]{r, n, f.Path})
			}
		})
	case "codeRule":
		var r CodeRule
		if c.decode(f.Path, val, &r, "codeRule") {
			c.codeRules = append(c.codeRules, located[CodeRule]{r, val, f.Path})
		}
	case "codeRules":
		c.eachItem(f, val, "codeRules", func(n *yaml.Node) {
			var r CodeRule
			if c.decode(f.Path, n, &r, "codeRules") {
				c.codeRules = append(c.codeRules, located[CodeRule]{r, n, f.Path})
			}
		})
	case "valueTypes":
		c.eachItem(f, val, "valueTypes", func(n *yaml.Node) {
			var r rawValueType
			if c.decode(f.Path, n, &r, "valueTypes") {
				c.valueTypes = append(c.valueTypes, located[rawValueType]{r, n, f.Path})
			}
		})
	case "sharedProperties":
		c.eachItem(f, val, "sharedProperties", func(n *yaml.Node) {
			var r rawSharedProperty
			if c.decode(f.Path, n, &r, "sharedProperties") {
				c.sharedProperties = append(c.sharedProperties, located[rawSharedProperty]{r, n, f.Path})
			}
		})
	case "objectType":
		c.addObjectType(f, val)
	case "objectTypes":
		c.eachItem(f, val, "objectTypes", func(n *yaml.Node) { c.addObjectType(f, n) })
	case "interfaceType":
		c.addInterfaceType(f, val)
	case "interfaceTypes":
		c.eachItem(f, val, "interfaceTypes", func(n *yaml.Node) { c.addInterfaceType(f, n) })
	case "automationType":
		c.addAutomationType(f, val)
	case "automationTypes":
		c.eachItem(f, val, "automationTypes", func(n *yaml.Node) { c.addAutomationType(f, n) })
	case "objectView":
		c.addObjectView(f, val)
	case "objectViews":
		c.eachItem(f, val, "objectViews", func(n *yaml.Node) { c.addObjectView(f, n) })
	case "workshopApp":
		c.addWorkshopApp(f, val)
	case "workshopApps":
		c.eachItem(f, val, "workshopApps", func(n *yaml.Node) { c.addWorkshopApp(f, n) })
	case "writebackSink":
		c.addWritebackSink(f, val)
	case "writebackSinks":
		c.eachItem(f, val, "writebackSinks", func(n *yaml.Node) { c.addWritebackSink(f, n) })
	case "eventSubscription":
		c.addEventSubscription(f, val)
	case "eventSubscriptions":
		c.eachItem(f, val, "eventSubscriptions", func(n *yaml.Node) { c.addEventSubscription(f, n) })
	case "functionType":
		c.addFunctionType(f, val)
	case "functionTypes":
		c.eachItem(f, val, "functionTypes", func(n *yaml.Node) { c.addFunctionType(f, n) })
	case "functionTest":
		c.addFunctionTest(f, val)
	case "functionTests":
		c.eachItem(f, val, "functionTests", func(n *yaml.Node) { c.addFunctionTest(f, n) })
	case "skillType":
		c.addSkillType(f, val)
	case "skillTypes":
		c.eachItem(f, val, "skillTypes", func(n *yaml.Node) { c.addSkillType(f, n) })
	case "agentType":
		c.addAgentType(f, val)
	case "agentTypes":
		c.eachItem(f, val, "agentTypes", func(n *yaml.Node) { c.addAgentType(f, n) })
	case "linkTypes":
		c.eachItem(f, val, "linkTypes", func(n *yaml.Node) {
			var r rawLinkType
			if c.decode(f.Path, n, &r, "linkTypes") {
				c.linkTypes = append(c.linkTypes, located[rawLinkType]{r, n, f.Path})
			}
		})
	case "actionType":
		var r rawActionType
		if c.decode(f.Path, val, &r, "actionType") {
			c.actionTypes = append(c.actionTypes, located[rawActionType]{r, val, f.Path})
		}
	case "actionTypes":
		c.eachItem(f, val, "actionTypes", func(n *yaml.Node) {
			var r rawActionType
			if c.decode(f.Path, n, &r, "actionTypes") {
				c.actionTypes = append(c.actionTypes, located[rawActionType]{r, n, f.Path})
			}
		})
	case "webhooks":
		c.eachItem(f, val, "webhooks", func(n *yaml.Node) {
			var w Webhook
			if c.decode(f.Path, n, &w, "webhooks") {
				c.webhooks = append(c.webhooks, located[Webhook]{w, n, f.Path})
			}
		})
	case "migrations":
		c.eachItem(f, val, "migrations", func(n *yaml.Node) {
			var m Migration
			if c.decode(f.Path, n, &m, "migrations") {
				c.migrations = append(c.migrations, located[Migration]{m, n, f.Path})
			}
		})
	default:
		c.errf("G007", posOf(f.Path, key), key.Value, "unknown top-level kind %q%s", key.Value, didYouMean(key.Value, knownKinds))
	}
}

func (c *compiler) addObjectType(f *File, n *yaml.Node) {
	var r rawObjectType
	if c.decode(f.Path, n, &r, "objectType") {
		c.objectTypes = append(c.objectTypes, located[rawObjectType]{r, n, f.Path})
	}
}

func (c *compiler) addInterfaceType(f *File, n *yaml.Node) {
	var r rawInterfaceType
	if c.decode(f.Path, n, &r, "interfaceType") {
		c.interfaceTypes = append(c.interfaceTypes, located[rawInterfaceType]{r, n, f.Path})
	}
}

func (c *compiler) addAutomationType(f *File, n *yaml.Node) {
	var r rawAutomationType
	if c.decode(f.Path, n, &r, "automationType") {
		c.automationTypes = append(c.automationTypes, located[rawAutomationType]{r, n, f.Path})
	}
}

func (c *compiler) eachItem(f *File, n *yaml.Node, p string, fn func(*yaml.Node)) {
	if n.Kind != yaml.SequenceNode {
		c.errf("G005", posOf(f.Path, n), p, "%s must be a list", p)
		return
	}
	for _, item := range n.Content {
		fn(item)
	}
}

// ---------- ontology ----------

func (c *compiler) compileOntology() {
	if len(c.ontologies) == 0 {
		c.errf("G001", SourcePos{}, "ontology", "exactly one `ontology` definition is required, found none")
		return
	}
	first := c.ontologies[0]
	for _, o := range c.ontologies[1:] {
		c.errf("G001", posOf(o.file, o.node), "ontology", "duplicate `ontology` definition (first defined at %s)", posOf(first.file, first.node))
	}
	c.checkKeys(first.file, first.node, "ontology", "apiName", "displayName", "description", "i18n", "actionLogs", "connectors", "cipherChannels", "exports", "imports")
	if len(first.v.CipherChannels) > 0 {
		ccNode := fieldNode(first.node, "cipherChannels")
		for i, ch := range first.v.CipherChannels {
			var itemNode *yaml.Node
			if ccNode != nil && i < len(ccNode.Content) {
				itemNode = ccNode.Content[i]
			}
			c.cipherChannels = append(c.cipherChannels, located[CipherChannel]{ch, itemNode, first.file})
		}
	}
	if !reOntologyName.MatchString(first.v.APIName) {
		c.errf("G003", fieldPos(first.file, first.node, "apiName"), "ontology.apiName", "ontology apiName %q must match %s", first.v.APIName, reOntologyName)
	}
	c.out.APIName = first.v.APIName
	c.out.DisplayName = first.v.DisplayName
	c.out.Description = first.v.Description
	c.out.I18n = first.v.I18n
	c.out.ActionLogs = first.v.ActionLogs
	for k, v := range first.v.Connectors {
		kind := strings.ToLower(strings.TrimSpace(v.Kind))
		cp := "ontology.connectors." + k
		if kind == "sftp" && strings.TrimSpace(v.HostKeyFingerprint) == "" {
			c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".hostKeyFingerprint",
				"sftp connector %q must declare hostKeyFingerprint (SHA256:...) to prevent MITM attacks", k)
		}
		if kind == "webhook_push" {
			ref := strings.TrimSpace(v.HMACSecretRef)
			if !strings.HasPrefix(ref, "vault://") && !strings.HasPrefix(ref, "env://") {
				c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".hmacSecretRef",
					"webhook_push connector %q must declare hmacSecretRef starting with vault:// or env://", k)
			}
		}
		if v.OAuth2 != nil {
			if strings.TrimSpace(v.OAuth2.TokenURL) == "" {
				c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".oauth2.tokenUrl",
					"connector %q oauth2.tokenUrl is required", k)
			}
			if strings.TrimSpace(v.OAuth2.ClientID) == "" {
				c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".oauth2.clientId",
					"connector %q oauth2.clientId is required", k)
			}
			ref := strings.TrimSpace(v.OAuth2.ClientSecretRef)
			if !strings.HasPrefix(ref, "vault://") && !strings.HasPrefix(ref, "env://") {
				c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".oauth2.clientSecretRef",
					"connector %q oauth2.clientSecretRef must start with vault:// or env://", k)
			}
		}
		if v.TLS != nil {
			c.checkTLSSpec(fieldPos(first.file, first.node, "connectors"), cp+".tls", v.TLS)
		}
		if v.Pagination != nil {
			mode := strings.TrimSpace(v.Pagination.Mode)
			switch mode {
			case "", "none", "cursor", "page", "offset", "linkHeader":
			default:
				c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".pagination.mode",
					"connector %q pagination.mode must be none, cursor, page, offset, or linkHeader; got %q", k, mode)
			}
			if v.Pagination.PageSize < 0 || v.Pagination.MaxPages < 0 {
				c.errf("OT036", fieldPos(first.file, first.node, "connectors"), cp+".pagination",
					"connector %q pagination pageSize and maxPages must be >= 0", k)
			}
		}
		c.out.Connectors[k] = v
	}
}

// ---------- code rules ----------

func (c *compiler) compileCodeRule(l located[CodeRule]) {
	r, f, n := l.v, l.file, l.node
	p := "codeRules." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "resetPolicy", "timezone", "scopeFields", "segments", "enabled")
	if !reCodeRuleName.MatchString(r.APIName) {
		c.errf("CR001", fieldPos(f, n, "apiName"), p+".apiName", "code rule apiName %q must match %s", r.APIName, reCodeRuleName)
	}
	if prev, ok := c.out.CodeRules[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate code rule %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	if r.ResetPolicy == "" {
		r.ResetPolicy = "NEVER"
	}
	switch strings.ToUpper(r.ResetPolicy) {
	case "NEVER", "DAILY", "MONTHLY", "YEARLY":
		r.ResetPolicy = strings.ToUpper(r.ResetPolicy)
	default:
		c.errf("CR001", fieldPos(f, n, "resetPolicy"), p+".resetPolicy", "resetPolicy must be NEVER, DAILY, MONTHLY or YEARLY; got %q", r.ResetPolicy)
	}
	if r.Timezone != "" && !validTimezone(r.Timezone) {
		c.errf("CR001", fieldPos(f, n, "timezone"), p+".timezone", "unknown IANA time zone %q", r.Timezone)
	}
	if len(r.Segments) == 0 {
		c.errf("CR001", fieldPos(f, n, "segments"), p+".segments", "code rule %q must declare at least one segment", r.APIName)
	}
	for i, seg := range r.Segments {
		sp := fmt.Sprintf("%s.segments[%d]", p, i)
		switch seg.Kind {
		case "const":
			if seg.Value == "" {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "const segment requires non-empty value")
			}
		case "field":
			if strings.TrimSpace(seg.Field) == "" {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "field segment requires field name")
			}
		case "date":
			if strings.TrimSpace(seg.Format) == "" {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "date segment requires format (e.g. YYYYMMDD, YYYYMM, YYYY)")
			}
		case "seq":
			if seg.Width < 0 || seg.Width > 16 {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "seq width must be between 0 and 16; got %d", seg.Width)
			}
			if seg.Step < 0 {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "seq step must be >= 0; got %d", seg.Step)
			}
		case "rand":
			if seg.Width < 0 || seg.Width > 32 {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "rand width must be between 0 and 32; got %d", seg.Width)
			}
		case "checksum":
			if seg.Format != "" && seg.Format != "mod36" && seg.Format != "luhn" {
				c.errf("CR001", fieldPos(f, n, "segments"), sp, "checksum format must be mod36 or luhn; got %q", seg.Format)
			}
		default:
			c.errf("CR001", fieldPos(f, n, "segments"), sp, "unknown segment kind %q (must be const, field, date, seq, rand, or checksum)", seg.Kind)
		}
	}
	if r.DisplayName == "" {
		r.DisplayName = r.APIName
	}
	r.Pos = posOf(f, n)
	cp := r
	c.out.CodeRules[r.APIName] = &cp
}

// ---------- value types ----------

func (c *compiler) compileValueType(l located[rawValueType]) {
	r, f, n := l.v, l.file, l.node
	p := "valueTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "baseType", "dimension", "unit", "constraints")
	if !reTypeName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "value type apiName %q must match %s", r.APIName, reTypeName)
	}
	if prev, ok := c.out.ValueTypes[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate value type %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	base := BaseType(r.BaseType)
	if !base.IsScalar() {
		c.errf("VT001", fieldPos(f, n, "baseType"), p+".baseType", "baseType must be a scalar type (string, integer, long, double, decimal, boolean, date, timestamp); got %q", r.BaseType)
	} else {
		for _, is := range checkConstraints(base, r.Constraints) {
			c.errf(is.code, fieldPos(f, n, "constraints"), p+".constraints", "%s", is.msg)
		}
	}
	dim := strings.TrimSpace(r.Dimension)
	unit := strings.TrimSpace(r.Unit)
	if dim != "" || unit != "" {
		if !base.IsNumeric() {
			c.errf("VT004", fieldPos(f, n, "dimension"), p+".dimension", "valueType physical dimension/unit is only supported on numeric baseTypes (integer, long, double, decimal); got %s", base)
		}
		if dim == "" || unit == "" {
			c.errf("VT004", posOf(f, n), p, "valueType must declare both dimension and unit together")
		} else if !ValidDimension(dim) {
			c.errf("VT004", fieldPos(f, n, "dimension"), p+".dimension", "unsupported physical dimension %q (expected length, mass, temperature, pressure, speed, volume, or duration)", dim)
		} else if !ValidUnitForDimension(dim, unit) {
			c.errf("VT004", fieldPos(f, n, "unit"), p+".unit", "unit %q does not belong to physical dimension %q (allowed: %v)", unit, dim, UnitsForDimension(dim))
		}
	}
	c.out.ValueTypes[r.APIName] = &ValueType{APIName: r.APIName, BaseType: base, Dimension: dim, Unit: unit, Constraints: r.Constraints, Pos: posOf(f, n)}
}

// ---------- object types ----------

func (c *compiler) compileObjectType(l located[rawObjectType]) {
	r, f, n := l.v, l.file, l.node
	p := "objectTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "aliases", "aiHints", "retention", "primaryKey", "primaryKeyStrategy", "titleProperty", "properties", "datasource", "datasources", "authz", "restrictedView", "markings", "requirePurpose", "allowedPurposes", "markingInheritance", "writePolicy", "entityResolution", "stateMachine", "tenantScope", "pkReuse", "search", "healthChecks", "indexes", "implements")
	if !reTypeName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "object type apiName %q must match %s", r.APIName, reTypeName)
	}
	if prev, ok := c.out.ObjectTypes[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate object type %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	ot := &ObjectType{
		APIName:            r.APIName,
		DisplayName:        r.DisplayName,
		Description:        r.Description,
		I18n:               r.I18n,
		Status:             SemanticStatus(strings.ToUpper(strings.TrimSpace(r.Status))),
		DeprecatedReason:   strings.TrimSpace(r.DeprecatedReason),
		ReplacedBy:         strings.TrimSpace(r.ReplacedBy),
		SunsetAt:           strings.TrimSpace(r.SunsetAt),
		Aliases:            normalizeAliases(r.Aliases),
		AIHints:            strings.TrimSpace(r.AIHints),
		Retention:          r.Retention,
		PrimaryKey:         r.PrimaryKey,
		PrimaryKeyStrategy: r.PrimaryKeyStrategy,
		TitleProperty:      r.TitleProperty,
		Properties:         map[string]*Property{},
		Authz:              r.Authz,
		RestrictedView:     r.RestrictedView,
		Markings:           c.compileMarkings(f, n, p+".markings", r.Markings),
		RequirePurpose:     r.RequirePurpose != nil && *r.RequirePurpose,
		AllowedPurposes:    r.AllowedPurposes,
		MarkingInheritance: r.MarkingInheritance,
		WritePolicy:        r.WritePolicy,
		EntityResolution:   r.EntityResolution,
		StateMachine:       r.StateMachine,
		TenantScope:        TenantScope(strings.ToUpper(strings.TrimSpace(r.TenantScope))),
		PKReuse:            PKReuse(r.PKReuse),
		Search:             r.Search,
		HealthChecks:       r.HealthChecks,
		Indexes:            r.Indexes,
		TableName:          ObjectTableName(c.out.APIName, r.APIName),
		Pos:                posOf(f, n),
		// Implements is also kept on raw r so checkImplements can report precise field positions.
		Implements: r.Implements,
	}
	if ot.DisplayName == "" {
		ot.DisplayName = r.APIName
	}
	switch ot.PKReuse {
	case "", PKReuseAllow, PKReuseForbid:
	default:
		c.errf("OT016", fieldPos(f, n, "pkReuse"), p+".pkReuse", "pkReuse must be allow or forbid; got %q", ot.PKReuse)
	}
	if !ot.TenantScope.Valid() {
		c.errf("OT027", fieldPos(f, n, "tenantScope"), p+".tenantScope", "tenantScope must be TENANT_ISOLATED or SHARED; got %q", ot.TenantScope)
	}
	if !ot.Status.Valid() {
		c.errf("OT034", fieldPos(f, n, "status"), p+".status", "object type status must be EXPERIMENTAL, ACTIVE, or DEPRECATED; got %q", r.Status)
	}
	c.out.ObjectTypes[r.APIName] = ot

	c.compileProperties(f, n, p, ot)
	c.compileDatasources(f, n, p, ot, r.Datasource, r.Datasources)
	c.checkRetention(f, n, p, ot)
	c.assignColumns(p, ot)
	c.checkPrimaryKeyAndTitle(f, n, p, ot)
	c.checkCipherProperties(f, n, p, ot)
	c.checkAuthz(f, n, p, ot)
	c.checkSearch(f, n, p, ot)
	c.checkEntityResolution(f, n, p, ot)
}

// checkSearch validates search.textFields (Spec 4.2): each must be an existing string property
// that is not excluded from the index by sensitivity (see Property.Indexable), and a disabled
// search block (or none at all) must not declare them — a leftover textFields entry would
// silently do nothing, which is exactly the kind of mistake OT017 exists to catch.
func (c *compiler) checkSearch(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot.Search == nil {
		return
	}
	sp := p + ".search"
	pos := fieldPos(f, n, "search")
	if !ot.Search.Enabled && len(ot.Search.TextFields) > 0 {
		c.errf("OT017", pos, sp+".textFields", "textFields is set but search.enabled is false")
		return
	}
	seen := map[string]bool{}
	for _, name := range ot.Search.TextFields {
		if seen[name] {
			c.errf("OT017", pos, sp+".textFields", "textFields lists %q more than once", name)
			continue
		}
		seen[name] = true
		prop := ot.Properties[name]
		switch {
		case prop == nil:
			c.errf("OT017", pos, sp+".textFields", "%s has no property %q%s", ot.APIName, name, didYouMean(name, ot.PropertyOrder))
		case prop.Type.Base != TString:
			c.errf("OT017", pos, sp+".textFields", "%s.%s is %s, not string; only string properties can be full-text indexed", ot.APIName, name, prop.Type.Base)
		case !prop.Indexable():
			if prop.Cipher != nil {
				c.errf("OT043", pos, sp+".textFields", "%s.%s is a Cipher encrypted property and cannot be full-text indexed", ot.APIName, name)
			} else {
				c.errf("OT017", pos, sp+".textFields", "%s.%s has sensitivity %s, which is never indexed (max is %s)", ot.APIName, name, prop.Sensitivity, IndexSensitivityMax)
			}
		}
	}
}

func (c *compiler) compileProperties(f string, n *yaml.Node, p string, ot *ObjectType) {
	propsNode := fieldNode(n, "properties")
	if propsNode == nil || propsNode.Kind != yaml.MappingNode || len(propsNode.Content) == 0 {
		c.errf("OT013", fieldPos(f, n, "properties"), p+".properties", "properties must be a non-empty mapping of propertyName -> definition")
		return
	}
	entries := mapEntries(propsNode)
	if len(entries) > MaxPropertiesPerObjectType {
		c.errf("OT004", posOf(f, propsNode), p+".properties", "object type has %d properties; the limit is %d", len(entries), MaxPropertiesPerObjectType)
	}
	for _, e := range entries {
		name := e.key.Value
		pp := p + ".properties." + name
		if strings.HasPrefix(name, "_") {
			c.errf("G004", posOf(f, e.key), pp, "property name %q is reserved: names starting with '_' are system columns", name)
			continue
		}
		if !reMemberName.MatchString(name) {
			c.errf("G003", posOf(f, e.key), pp, "property name %q must match %s", name, reMemberName)
		}
		if _, dup := ot.Properties[name]; dup {
			c.errf("G002", posOf(f, e.key), pp, "duplicate property %q", name)
			continue
		}
		var rp rawProperty
		if e.val.Kind == yaml.ScalarNode { // shorthand: `name: string`
			rp.Type = e.val.Value
		} else {
			c.checkKeys(f, e.val, pp, "displayName", "description", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "aliases", "aiHints", "type", "required", "unique", "codeRule", "sharedProperty", "valueType", "constraints", "mediaConstraint", "cipher", "maskingPolicy", "requirePurpose", "allowedPurposes", "sensitivity", "markings", "visibleToRelation", "derivedFrom", "derived", "renderHints", "fields", "timeseries")
			if !c.decode(f, e.val, &rp, pp) {
				continue
			}
		}
		prop := &Property{
			APIName:           name,
			DisplayName:       rp.DisplayName,
			Description:       rp.Description,
			I18n:              rp.I18n,
			Status:            SemanticStatus(strings.ToUpper(strings.TrimSpace(rp.Status))),
			DeprecatedReason:  strings.TrimSpace(rp.DeprecatedReason),
			ReplacedBy:        strings.TrimSpace(rp.ReplacedBy),
			SunsetAt:          strings.TrimSpace(rp.SunsetAt),
			Aliases:           normalizeAliases(rp.Aliases),
			AIHints:           strings.TrimSpace(rp.AIHints),
			Required:          rp.Required,
			Unique:            rp.Unique,
			CodeRule:          rp.CodeRule,
			ValueType:         rp.ValueType,
			Constraints:       rp.Constraints,
			MediaConstraint:   rp.MediaConstraint,
			Cipher:            rp.Cipher,
			MaskingPolicy:     rp.MaskingPolicy,
			RequirePurpose:    rp.RequirePurpose != nil && *rp.RequirePurpose,
			AllowedPurposes:   rp.AllowedPurposes,
			Sensitivity:       Sensitivity(rp.Sensitivity),
			Markings:          c.compileMarkings(f, e.val, pp+".markings", rp.Markings),
			VisibleToRelation: rp.VisibleToRelation,
			DerivedFrom:       rp.DerivedFrom,
			Derived:           rp.Derived,
			RenderHints:       rp.RenderHints,
			TimeSeries:        rp.TimeSeries,
			Pos:               posOf(f, e.key),
		}
		hasSharedType := c.resolveSharedProperty(f, e.val, pp, &rp, prop)
		if prop.Sensitivity == "" {
			prop.Sensitivity = SensInternal
		} else if !prop.Sensitivity.Valid() {
			c.errf("OT012", fieldPos(f, e.val, "sensitivity"), pp+".sensitivity", "sensitivity must be one of PUBLIC, INTERNAL, CONFIDENTIAL, RESTRICTED; got %q", prop.Sensitivity)
		}
		if !prop.Status.Valid() {
			c.errf("OT034", fieldPos(f, e.val, "status"), pp+".status", "property status must be EXPERIMENTAL, ACTIVE, or DEPRECATED; got %q", rp.Status)
		}
		if prop.VisibleToRelation != "" {
			if ot.Authz == nil {
				c.errf("OT018", fieldPos(f, e.val, "visibleToRelation"), pp+".visibleToRelation",
					"visibleToRelation %q requires an authz block on object type %q", prop.VisibleToRelation, ot.APIName)
			} else if strings.TrimSpace(prop.VisibleToRelation) != prop.VisibleToRelation {
				c.errf("OT018", fieldPos(f, e.val, "visibleToRelation"), pp+".visibleToRelation",
					"visibleToRelation %q must not contain leading or trailing whitespace", prop.VisibleToRelation)
			}
		}
		if !hasSharedType {
			tr, err := ParseTypeRef(rp.Type)
			if err != nil {
				c.errf("OT011", fieldPos(f, e.val, "type"), pp+".type", "invalid property type: %v", err)
			} else {
				prop.Type = tr
			}
		}
		if prop.Type.Base != "" {
			if prop.ValueType != "" {
				vt, ok := c.out.ValueTypes[prop.ValueType]
				switch {
				case !ok:
					if !c.checkImportedAssetRef(fieldPos(f, e.val, "valueType"), pp+".valueType", "valueType", prop.ValueType) {
						c.errf("OT003", fieldPos(f, e.val, "valueType"), pp, "valueType %q not found%s", prop.ValueType, didYouMean(prop.ValueType, keys(c.out.ValueTypes)))
					}
				case vt.BaseType != prop.Type.Base:
					c.errf("OT003", fieldPos(f, e.val, "valueType"), pp, "valueType %q has baseType %s but the property type is %s", prop.ValueType, vt.BaseType, prop.Type)
				}
			}
			for _, is := range checkConstraints(prop.Type.Base, prop.Constraints) {
				c.errf(is.code, fieldPos(f, e.val, "constraints"), pp+".constraints", "%s", is.msg)
			}
			c.validateRenderHints(f, e.val, pp+".renderHints", prop.Type, prop.RenderHints)
			c.validateMediaConstraint(f, e.val, pp+".mediaConstraint", prop.Type, prop.MediaConstraint)
			if e.val.Kind == yaml.MappingNode && fieldNode(e.val, "fields") != nil {
				prop.Fields, prop.FieldOrder = c.compileStructFields(f, e.val, pp, prop.Type, 1)
			}
			if prop.CodeRule != "" {
				if prop.IsDerived() {
					c.errf("OT019", fieldPos(f, e.val, "codeRule"), pp+".codeRule", "derived property %q cannot use codeRule", name)
				} else if prop.Type.Base != TString {
					c.errf("CR002", fieldPos(f, e.val, "codeRule"), pp+".codeRule", "codeRule property %q must have type string; got %s", name, prop.Type)
				} else if _, ok := c.out.CodeRules[prop.CodeRule]; !ok {
					c.errf("CR002", fieldPos(f, e.val, "codeRule"), pp+".codeRule", "codeRule %q is not declared%s", prop.CodeRule, didYouMean(prop.CodeRule, keys(c.out.CodeRules)))
				}
			}
			if prop.Unique && prop.IsDerived() {
				c.errf("OT019", fieldPos(f, e.val, "unique"), pp+".unique", "derived property %q cannot declare unique: true", name)
			}
			if prop.TimeSeries != nil && prop.Type.Base != TTimeSeries {
				c.errf("OT029", fieldPos(f, e.val, "timeseries"), pp+".timeseries", "timeseries config can only be declared on type timeseries; got %s", prop.Type)
			}
			if prop.Type.Base == TTimeSeries && prop.TimeSeries != nil && prop.TimeSeries.Connector != "" {
				if _, ok := c.out.Connectors[prop.TimeSeries.Connector]; !ok {
					c.errf("OT029", fieldPos(f, e.val, "timeseries"), pp+".timeseries.connector", "timeseries connector %q is not declared in ontology.connectors%s", prop.TimeSeries.Connector, didYouMean(prop.TimeSeries.Connector, keys(c.out.Connectors)))
				}
			}
		} else if e.val.Kind == yaml.MappingNode && fieldNode(e.val, "fields") != nil {
			c.errf("OT020", fieldPos(f, e.val, "fields"), pp+".fields", "fields can only be declared when type is struct")
		}
		ot.Properties[name] = prop
		ot.PropertyOrder = append(ot.PropertyOrder, name)
	}

	for _, name := range ot.PropertyOrder {
		prop := ot.Properties[name]
		if prop.DerivedFrom == "" {
			continue
		}
		src, ok := ot.Properties[prop.DerivedFrom]
		if ok && src.Cipher != nil {
			c.errf("OT043", prop.Pos, p+".properties."+name+".derivedFrom",
				"vector derivedFrom cannot reference Cipher encrypted property %q", prop.DerivedFrom)
			continue
		}
		if prop.Type.Base != TVector || !ok || (src.Type.Base != TString && src.Type.Base != TAttachment) {
			c.errf("OT008", prop.Pos, p+".properties."+name+".derivedFrom",
				"derivedFrom requires a vector property referencing a string or attachment property of the same object type; got %q%s",
				prop.DerivedFrom, didYouMean(prop.DerivedFrom, ot.PropertyOrder))
		}
	}
}

func (c *compiler) compileDatasources(f string, n *yaml.Node, p string, ot *ObjectType, rd *rawDatasource, rds []rawDatasource) {
	if rd != nil && len(rds) > 0 {
		c.errf("OT026", fieldPos(f, n, "datasources"), p+".datasources",
			"object type %q cannot declare both datasource and datasources; use one or the other", ot.APIName)
		return
	}
	if rd == nil && len(rds) == 0 {
		c.warnf("OT009", posOf(f, n), p, "object type %q has no datasource; it will only contain objects created by actions", ot.APIName)
		return
	}
	if rd != nil {
		dn := fieldNode(n, "datasource")
		ot.Datasource = c.compileOneDatasource(f, dn, p+".datasource", ot, rd, false)
		return
	}
	listNode := fieldNode(n, "datasources")
	multi := len(rds) > 1
	seenIDs := map[string]bool{}
	hasPrimary := false
	compiled := make([]*Datasource, 0, len(rds))
	for i := range rds {
		var itemNode *yaml.Node
		if listNode != nil && i < len(listNode.Content) {
			itemNode = listNode.Content[i]
		}
		dp := fmt.Sprintf("%s.datasources[%d]", p, i)
		ds := c.compileOneDatasource(f, itemNode, dp, ot, &rds[i], multi)
		if multi {
			if ds.ID == "" {
				c.errf("OT026", posOf(f, itemNode), dp+".id", "multi-datasource entry requires a unique non-empty id")
			} else if seenIDs[ds.ID] {
				c.errf("OT026", fieldPos(f, itemNode, "id"), dp+".id", "duplicate datasource id %q on object type %q", ds.ID, ot.APIName)
			} else {
				seenIDs[ds.ID] = true
			}
			if ds.Mode == DatasourceModeVirtual {
				c.errf("OT026", fieldPos(f, itemNode, "mode"), dp+".mode", "multi-datasource object types do not support mode VIRTUAL")
			}
		} else if ds.ID == "" {
			ds.ID = "default"
		}
		if ds.Lifecycle.Effective() == DatasourceLifecyclePrimary {
			hasPrimary = true
		}
		compiled = append(compiled, ds)
	}
	if !hasPrimary {
		c.errf("OT026", posOf(f, listNode), p+".datasources", "object type %q must declare at least one PRIMARY datasource", ot.APIName)
	}
	ot.Datasources = compiled

	// OT026: validate property overlap arbitration across datasources.
	if multi {
		type ownerInfo struct {
			idx int
			ds  *Datasource
		}
		owners := map[string][]ownerInfo{}
		for i, ds := range compiled {
			for _, propName := range ot.PropertyOrder {
				if propName == ot.PrimaryKey {
					continue
				}
				if _, ok := ds.ContributesProperty(ot, propName); ok {
					owners[propName] = append(owners[propName], ownerInfo{idx: i, ds: ds})
				}
			}
		}
		for _, propName := range ot.PropertyOrder {
			list := owners[propName]
			if len(list) < 2 {
				continue
			}
			for a := 0; a < len(list); a++ {
				for b := a + 1; b < len(list); b++ {
					dsA, dsB := list[a].ds, list[b].ds
					distinctPriority := dsA.Priority != dsB.Priority
					bothMRV := dsA.ConflictStrategy == MostRecentValue && dsB.ConflictStrategy == MostRecentValue
					if !distinctPriority && !bothMRV {
						c.errf("OT026", posOf(f, listNode), p+".datasources",
							"property %q is mapped by both datasources %q and %q with equal priority (%d); assign distinct priorities or use MOST_RECENT_VALUE on both",
							propName, dsA.ID, dsB.ID, dsA.Priority)
					}
				}
			}
		}
	}
}

func (c *compiler) compileOneDatasource(f string, dn *yaml.Node, dp string, ot *ObjectType, rd *rawDatasource, multi bool) *Datasource {
	c.checkKeys(f, dn, dp, "id", "connector", "table", "dataset", "datasetBranch", "primaryKeyColumn", "lifecycle", "priority", "mode", "syncMode", "fullReconcileEveryRuns", "replicationSlot", "publication", "endpoint", "itemsPath", "columnMapping", "conflictStrategy", "timestampColumn", "transformSql", "schemaDriftPolicy")
	mode := DatasourceMode(strings.ToUpper(strings.TrimSpace(rd.Mode)))
	if mode == "" {
		mode = DatasourceModeMaterialized
	}
	if mode != DatasourceModeMaterialized && mode != DatasourceModeVirtual {
		c.errf("OT028", fieldPos(f, dn, "mode"), dp+".mode", "datasource.mode must be MATERIALIZED or VIRTUAL; got %q", rd.Mode)
		mode = DatasourceModeMaterialized
	}
	syncMode := DatasourceSyncMode(strings.ToLower(strings.TrimSpace(rd.SyncMode)))
	if syncMode == "" {
		syncMode = DatasourceSyncModePolling
	}
	if syncMode != DatasourceSyncModePolling &&
		syncMode != DatasourceSyncModeLogicalReplication &&
		syncMode != DatasourceSyncModeMySQLBinlog &&
		syncMode != DatasourceSyncModeIncrementalFiles {
		c.errf("OT033", fieldPos(f, dn, "syncMode"), dp+".syncMode", "datasource.syncMode must be polling, logical_replication, mysql_binlog, or incremental_files; got %q", rd.SyncMode)
		syncMode = DatasourceSyncModePolling
	}
	if rd.FullReconcileEveryRuns < 0 {
		c.errf("OT033", fieldPos(f, dn, "fullReconcileEveryRuns"), dp+".fullReconcileEveryRuns", "datasource.fullReconcileEveryRuns must be non-negative")
	}
	replSlot := strings.TrimSpace(rd.ReplicationSlot)
	publication := strings.TrimSpace(rd.Publication)
	if replSlot != "" && !validPGReplicationIdent(replSlot) {
		c.errf("OT033", fieldPos(f, dn, "replicationSlot"), dp+".replicationSlot", "replicationSlot %q must contain only lowercase letters, digits, and underscores (starting with a letter or underscore, max 63 chars)", replSlot)
	}
	if publication != "" && !validPGReplicationIdent(publication) {
		c.errf("OT033", fieldPos(f, dn, "publication"), dp+".publication", "publication %q must contain only lowercase letters, digits, and underscores (starting with a letter or underscore, max 63 chars)", publication)
	}
	lifecycle := DatasourceLifecycle(strings.ToUpper(strings.TrimSpace(rd.Lifecycle)))
	if lifecycle == "" {
		lifecycle = DatasourceLifecyclePrimary
	}
	if lifecycle != DatasourceLifecyclePrimary && lifecycle != DatasourceLifecycleEnrichment {
		c.errf("OT026", fieldPos(f, dn, "lifecycle"), dp+".lifecycle", "datasource.lifecycle must be PRIMARY or ENRICHMENT; got %q", rd.Lifecycle)
		lifecycle = DatasourceLifecyclePrimary
	}
	if !multi && lifecycle == DatasourceLifecycleEnrichment {
		c.errf("OT026", fieldPos(f, dn, "lifecycle"), dp+".lifecycle", "a single datasource cannot have lifecycle ENRICHMENT without a PRIMARY datasource")
	}
	driftPolicy := strings.ToUpper(strings.TrimSpace(rd.SchemaDriftPolicy))
	if driftPolicy == "" {
		driftPolicy = "WARN"
	}
	if driftPolicy != "WARN" && driftPolicy != "BLOCK" && driftPolicy != "IGNORE" {
		c.errf("OT030", fieldPos(f, dn, "schemaDriftPolicy"), dp+".schemaDriftPolicy", "schemaDriftPolicy must be WARN, BLOCK, or IGNORE; got %q", rd.SchemaDriftPolicy)
	}
	transformSQL := strings.TrimSpace(rd.TransformSQL)
	if transformSQL != "" {
		if err := ValidateReadOnlyTransformSQL(transformSQL); err != nil {
			c.errf("OT030", fieldPos(f, dn, "transformSql"), dp+".transformSql", "%v", err)
		}
	}
	dataset := strings.TrimSpace(rd.Dataset)
	datasetBranch := strings.TrimSpace(rd.DatasetBranch)
	ds := &Datasource{
		ID:                     strings.TrimSpace(rd.ID),
		Connector:              strings.TrimSpace(rd.Connector),
		Table:                  strings.TrimSpace(rd.Table),
		Dataset:                dataset,
		DatasetBranch:          datasetBranch,
		PrimaryKeyColumn:       strings.TrimSpace(rd.PrimaryKeyColumn),
		Lifecycle:              lifecycle,
		Priority:               rd.Priority,
		Mode:                   mode,
		SyncMode:               syncMode,
		FullReconcileEveryRuns: rd.FullReconcileEveryRuns,
		ReplicationSlot:        replSlot,
		Publication:            publication,
		Endpoint:               strings.TrimSpace(rd.Endpoint),
		ItemsPath:              strings.TrimSpace(rd.ItemsPath),
		ColumnMapping:          rd.ColumnMapping,
		ConflictStrategy:       ConflictStrategy(rd.ConflictStrategy),
		TimestampColumn:        rd.TimestampColumn,
		TransformSQL:           transformSQL,
		SchemaDriftPolicy:      driftPolicy,
	}
	if ds.ConflictStrategy == "" {
		ds.ConflictStrategy = ApplyUserEdits
	}
	if ds.ConflictStrategy != ApplyUserEdits && ds.ConflictStrategy != MostRecentValue {
		c.errf("G005", fieldPos(f, dn, "conflictStrategy"), dp+".conflictStrategy", "conflictStrategy must be APPLY_USER_EDITS or MOST_RECENT_VALUE; got %q", ds.ConflictStrategy)
	}
	if ds.Dataset != "" || ds.DatasetBranch != "" {
		if ds.Mode != DatasourceModeVirtual {
			c.errf("OT042", fieldPos(f, dn, "dataset"), dp+".dataset", "datasource.dataset and datasetBranch are only supported when datasource.mode is VIRTUAL")
		}
		if ds.Dataset == "" && ds.DatasetBranch != "" {
			c.errf("OT042", fieldPos(f, dn, "datasetBranch"), dp+".datasetBranch", "datasource.datasetBranch requires datasource.dataset")
		}
		if ds.Dataset != "" {
			if !reDatasetIdent.MatchString(ds.Dataset) {
				c.errf("OT042", fieldPos(f, dn, "dataset"), dp+".dataset", "datasource.dataset %q must be a valid dataset identifier", ds.Dataset)
			}
			if ds.Connector != "" {
				c.errf("OT042", fieldPos(f, dn, "connector"), dp+".connector", "hosted iceberg virtual datasource with dataset %q cannot also declare connector %q", ds.Dataset, ds.Connector)
			}
			if ds.Endpoint != "" || ds.ItemsPath != "" {
				c.errf("OT042", fieldPos(f, dn, "endpoint"), dp+".endpoint", "hosted iceberg virtual datasource cannot declare endpoint or itemsPath")
			}
			if ds.TransformSQL != "" {
				c.errf("OT042", fieldPos(f, dn, "transformSql"), dp+".transformSql", "hosted iceberg virtual datasource cannot declare transformSql")
			}
			if ds.SyncMode == DatasourceSyncModeLogicalReplication || ds.SyncMode == DatasourceSyncModeMySQLBinlog {
				c.errf("OT042", fieldPos(f, dn, "syncMode"), dp+".syncMode", "hosted iceberg virtual datasource cannot use %s", ds.SyncMode)
			}
		}
	} else {
		conn, connOK := c.out.Connectors[ds.Connector]
		if !connOK {
			c.errf("OT005", fieldPos(f, dn, "connector"), dp+".connector", "connector %q is not declared in ontology.connectors%s", ds.Connector, didYouMean(ds.Connector, keys(c.out.Connectors)))
		} else {
			kind := strings.ToLower(strings.TrimSpace(conn.Kind))
			if ds.Mode == DatasourceModeVirtual {
				switch kind {
				case "postgres", "mysql", "rest":
				case "clickhouse", "mssql":
					if ds.Table == "" {
						c.errf("OT042", fieldPos(f, dn, "table"), dp+".table", "virtual %s datasource requires a non-empty table", kind)
					}
					if ds.Endpoint != "" || ds.ItemsPath != "" {
						c.errf("OT042", fieldPos(f, dn, "endpoint"), dp+".endpoint", "virtual %s datasource does not support endpoint or itemsPath", kind)
					}
				default:
					c.errf("OT028", fieldPos(f, dn, "mode"), dp+".mode", "datasource.mode VIRTUAL only supports postgres, mysql, mssql, clickhouse, or rest connectors (or hosted iceberg dataset); got %q", conn.Kind)
				}
			}
			if ds.SyncMode == DatasourceSyncModeLogicalReplication {
				if kind != "" && kind != "postgres" {
					c.errf("OT033", fieldPos(f, dn, "syncMode"), dp+".syncMode", "datasource.syncMode logical_replication only supports postgres connectors; got %q", conn.Kind)
				}
			}
			if ds.SyncMode == DatasourceSyncModeMySQLBinlog && kind != "mysql" {
				c.errf("OT033", fieldPos(f, dn, "syncMode"), dp+".syncMode", "datasource.syncMode mysql_binlog only supports mysql connectors; got %q", conn.Kind)
			}
			if ds.SyncMode == DatasourceSyncModeIncrementalFiles && kind != "s3_parquet" && kind != "sftp" {
				c.errf("OT033", fieldPos(f, dn, "syncMode"), dp+".syncMode", "datasource.syncMode incremental_files only supports s3_parquet and sftp connectors; got %q", conn.Kind)
			}
		}
		if ds.Table == "" && ds.Endpoint == "" {
			c.errf("G005", posOf(f, dn), dp+".table", "datasource.table is required")
		}
	}
	if ds.SyncMode == DatasourceSyncModeLogicalReplication || ds.SyncMode == DatasourceSyncModeMySQLBinlog {
		if ds.Mode == DatasourceModeVirtual {
			c.errf("OT033", fieldPos(f, dn, "syncMode"), dp+".syncMode", "datasource.syncMode %s cannot be used with mode VIRTUAL", ds.SyncMode)
		}
		if ds.TransformSQL != "" {
			c.errf("OT033", fieldPos(f, dn, "syncMode"), dp+".syncMode", "datasource.syncMode %s cannot be combined with transformSql", ds.SyncMode)
		}
	}
	if ds.ConflictStrategy == MostRecentValue && ds.TimestampColumn == "" {
		c.errf("OT006", fieldPos(f, dn, "conflictStrategy"), dp+".timestampColumn", "timestampColumn is required when conflictStrategy is MOST_RECENT_VALUE")
	}
	for _, prop := range keys(ds.ColumnMapping) {
		pr, ok := ot.Properties[prop]
		switch {
		case !ok:
			c.errf("OT015", fieldPos(f, dn, "columnMapping"), dp+".columnMapping."+prop, "columnMapping references unknown property %q%s", prop, didYouMean(prop, ot.PropertyOrder))
		case pr.IsDerived():
			c.errf("OT019", fieldPos(f, dn, "columnMapping"), dp+".columnMapping."+prop, "derived property %q has no source column", prop)
		}
	}
	return ds
}

var (
	reMediaSetIdent = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	reMimePattern   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+-]*/(\*|[a-zA-Z0-9][a-zA-Z0-9.+-]*)$`)
	reDatasetIdent  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

func (c *compiler) compileCipherChannel(l located[CipherChannel]) {
	r, f, n := l.v, l.file, l.node
	name := strings.TrimSpace(r.APIName)
	p := "cipherChannels." + name
	if n != nil {
		c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "defaultMaskPattern", "requireJustification")
	}
	if !reMemberName.MatchString(name) {
		c.errf("OT043", fieldPos(f, n, "apiName"), p+".apiName", "cipherChannel apiName %q must match %s", r.APIName, reMemberName)
		return
	}
	if prev, dup := c.out.CipherChannels[name]; dup {
		c.errf("OT043", posOf(f, n), p, "duplicate cipherChannel %q (first defined at %s)", name, prev.Pos)
		return
	}
	if !ValidCipherMaskPattern(r.DefaultMaskPattern) {
		c.errf("OT043", fieldPos(f, n, "defaultMaskPattern"), p+".defaultMaskPattern",
			"cipherChannel defaultMaskPattern must be full, last4, or email; got %q", r.DefaultMaskPattern)
	}
	r.APIName = name
	r.DefaultMaskPattern = EffectiveCipherMaskPattern(r.DefaultMaskPattern)
	if r.DisplayName == "" {
		r.DisplayName = name
	}
	r.Pos = posOf(f, n)
	c.out.CipherChannels[name] = &r
}

func (c *compiler) checkCipherProperties(f string, n *yaml.Node, p string, ot *ObjectType) {
	for _, name := range ot.PropertyOrder {
		prop := ot.Properties[name]
		if prop == nil || prop.Cipher == nil {
			continue
		}
		pp := p + ".properties." + name + ".cipher"
		chName := strings.TrimSpace(prop.Cipher.Channel)
		ch := c.out.CipherChannels[chName]
		if chName == "" || ch == nil {
			c.errf("OT043", prop.Pos, pp+".channel",
				"cipher channel %q is not declared in cipherChannels%s", prop.Cipher.Channel, didYouMean(chName, keys(c.out.CipherChannels)))
		} else {
			prop.Cipher.Channel = chName
		}
		if !ValidCipherMaskPattern(prop.Cipher.MaskPattern) {
			c.errf("OT043", prop.Pos, pp+".maskPattern",
				"cipher maskPattern must be full, last4, or email; got %q", prop.Cipher.MaskPattern)
		} else if prop.Cipher.MaskPattern == "" && ch != nil {
			prop.Cipher.MaskPattern = ch.DefaultMaskPattern
		} else {
			prop.Cipher.MaskPattern = EffectiveCipherMaskPattern(prop.Cipher.MaskPattern)
		}
		if prop.Type.Base != TString {
			c.errf("OT043", prop.Pos, pp, "cipher can only be declared on stored string properties; got %s", prop.Type)
		}
		if prop.IsDerived() {
			c.errf("OT043", prop.Pos, pp, "derived property %q cannot declare cipher", name)
		}
		if ot.IsVirtual() || ot.IsVirtualTable() {
			c.errf("OT043", prop.Pos, pp, "virtual object type %q cannot declare cipher properties", ot.APIName)
		}
		if name == ot.PrimaryKey {
			c.errf("OT043", prop.Pos, pp, "primaryKey property %q cannot declare cipher", name)
		}
		if name == ot.TitleProperty {
			c.errf("OT043", prop.Pos, pp, "titleProperty %q cannot declare cipher", name)
		}
		if ot.StateMachine != nil && strings.TrimSpace(ot.StateMachine.Property) == name {
			c.errf("OT043", prop.Pos, pp, "stateMachine property %q cannot declare cipher", name)
		}
		if slices.Contains(TupleProps(ot), name) {
			c.errf("OT043", prop.Pos, pp, "property %q is part of an authz tuple and cannot declare cipher", name)
		}
	}
}

func (c *compiler) validateMediaConstraint(f string, propNode *yaml.Node, path string, tr TypeRef, mc *MediaConstraint) {
	if mc == nil {
		return
	}
	isMediaRef := tr.Base == TMediaReference || (tr.Base == TArray && tr.Elem != nil && tr.Elem.Base == TMediaReference)
	pos := fieldPos(f, propNode, "mediaConstraint")
	if !isMediaRef {
		c.errf("OT041", pos, path, "mediaConstraint can only be declared on mediaReference (or array<mediaReference>) properties; got %s", tr)
		return
	}
	if mn := fieldNode(propNode, "mediaConstraint"); mn != nil {
		c.checkKeys(f, mn, path, "allowedMediaSets", "acceptMimeTypes")
	}
	seenSet := map[string]bool{}
	for i, ms := range mc.AllowedMediaSets {
		s := strings.TrimSpace(ms)
		if s == "" || !reMediaSetIdent.MatchString(s) {
			c.errf("OT041", pos, fmt.Sprintf("%s.allowedMediaSets[%d]", path, i), "allowedMediaSets entry %q must be a valid Media Set identifier", ms)
			continue
		}
		if seenSet[s] {
			c.errf("OT041", pos, fmt.Sprintf("%s.allowedMediaSets[%d]", path, i), "duplicate allowedMediaSets entry %q", s)
			continue
		}
		seenSet[s] = true
		mc.AllowedMediaSets[i] = s
	}
	seenMime := map[string]bool{}
	for i, mt := range mc.AcceptMimeTypes {
		s := strings.ToLower(strings.TrimSpace(mt))
		if s == "" || !reMimePattern.MatchString(s) {
			c.errf("OT041", pos, fmt.Sprintf("%s.acceptMimeTypes[%d]", path, i), "acceptMimeTypes entry %q must be a valid MIME type or wildcard (e.g. application/pdf, image/*)", mt)
			continue
		}
		if seenMime[s] {
			c.errf("OT041", pos, fmt.Sprintf("%s.acceptMimeTypes[%d]", path, i), "duplicate acceptMimeTypes entry %q", s)
			continue
		}
		seenMime[s] = true
		mc.AcceptMimeTypes[i] = s
	}
}

func (c *compiler) checkTimeSeriesProperties() {
	for _, otName := range keys(c.out.ObjectTypes) {
		ot := c.out.ObjectTypes[otName]
		if ot == nil {
			continue
		}
		for _, propName := range ot.PropertyOrder {
			p := ot.Properties[propName]
			if p == nil || p.TimeSeries == nil {
				continue
			}
			pp := "objectTypes." + otName + ".properties." + propName + ".timeseries"
			if p.TimeSeries.FunctionRef != "" {
				if c.out.FunctionTypes[p.TimeSeries.FunctionRef] == nil {
					c.errf("OT029", p.Pos, pp+".functionRef", "timeseries functionRef %q is not a declared functionType%s", p.TimeSeries.FunctionRef, didYouMean(p.TimeSeries.FunctionRef, keys(c.out.FunctionTypes)))
				}
			}
		}
	}
}

func (c *compiler) assignColumns(p string, ot *ObjectType) {
	owner := map[string]string{}
	singleDS := ot.Datasource
	if singleDS == nil && len(ot.Datasources) == 1 {
		singleDS = ot.Datasources[0]
	}
	for _, name := range ot.PropertyOrder {
		prop := ot.Properties[name]
		if prop.IsDerived() {
			continue
		}
		col := ToSnake(name)
		if !ot.IsMultiDatasource() && singleDS != nil {
			if m := singleDS.ColumnMapping[name]; m != "" {
				col = m
			}
		}
		prop.Column = col
		if other, ok := owner[col]; ok {
			c.errf("OT007", prop.Pos, p+".properties."+name, "properties %q and %q both map to column %q", other, name, col)
			continue
		}
		owner[col] = name
	}
}

func (c *compiler) checkPrimaryKeyAndTitle(f string, n *yaml.Node, p string, ot *ObjectType) {
	pkPos := fieldPos(f, n, "primaryKey")
	pk, ok := ot.Properties[ot.PrimaryKey]
	switch {
	case ot.PrimaryKey == "":
		c.errf("OT001", pkPos, p+".primaryKey", "primaryKey is required")
	case !ok:
		c.errf("OT001", pkPos, p+".primaryKey", "primaryKey %q is not a declared property%s", ot.PrimaryKey, didYouMean(ot.PrimaryKey, ot.PropertyOrder))
	case pk.IsDerived():
		c.errf("OT019", pkPos, p+".primaryKey", "primary key property %q cannot be a derived property", ot.PrimaryKey)
	case pk.Type.Base != TString && pk.Type.Base != TUUID && pk.Type.Base != TInteger && pk.Type.Base != TLong:
		c.errf("OT001", pkPos, p+".primaryKey", "primary key property %q must be string, uuid, integer or long; got %s", ot.PrimaryKey, pk.Type)
	case !pk.Required:
		c.errf("OT001", pkPos, p+".primaryKey", "primary key property %q must be declared with required: true", ot.PrimaryKey)
	}

	// Validate primaryKeyStrategy (and harmonize with pk.CodeRule if set).
	if ok && pk != nil {
		if ot.PrimaryKeyStrategy == nil && pk.CodeRule != "" {
			ot.PrimaryKeyStrategy = &PrimaryKeyStrategy{Strategy: PKCodeRule, CodeRule: pk.CodeRule}
		}
		if pks := ot.PrimaryKeyStrategy; pks != nil {
			sPos := fieldPos(f, n, "primaryKeyStrategy")
			sp := p + ".primaryKeyStrategy"
			if sn := fieldNode(n, "primaryKeyStrategy"); sn != nil {
				c.checkKeys(f, sn, sp, "strategy", "codeRule")
			}
			switch pks.Strategy {
			case "", PKManual:
				if pks.CodeRule != "" {
					c.errf("CR002", sPos, sp+".codeRule", "manual primaryKeyStrategy must not set codeRule")
				}
			case PKUUIDv7:
				if pk.Type.Base != TUUID && pk.Type.Base != TString {
					c.errf("OT001", sPos, sp, "uuidv7 primaryKeyStrategy requires uuid or string primaryKey; got %s", pk.Type)
				}
			case PKULID:
				if pk.Type.Base != TString {
					c.errf("OT001", sPos, sp, "ulid primaryKeyStrategy requires string primaryKey; got %s", pk.Type)
				}
			case PKSnowflake:
				if pk.Type.Base != TLong && pk.Type.Base != TString {
					c.errf("OT001", sPos, sp, "snowflake primaryKeyStrategy requires long or string primaryKey; got %s", pk.Type)
				}
			case PKCodeRule:
				if pk.Type.Base != TString {
					c.errf("CR002", sPos, sp, "codeRule primaryKeyStrategy requires string primaryKey; got %s", pk.Type)
				}
				if pks.CodeRule == "" {
					c.errf("CR002", sPos, sp+".codeRule", "codeRule primaryKeyStrategy requires codeRule name")
				} else if _, exists := c.out.CodeRules[pks.CodeRule]; !exists {
					c.errf("CR002", sPos, sp+".codeRule", "codeRule %q is not declared%s", pks.CodeRule, didYouMean(pks.CodeRule, keys(c.out.CodeRules)))
				}
				if pk.CodeRule != "" && pks.CodeRule != "" && pk.CodeRule != pks.CodeRule {
					c.errf("CR002", sPos, sp+".codeRule", "primaryKeyStrategy.codeRule %q conflicts with primaryKey property codeRule %q", pks.CodeRule, pk.CodeRule)
				}
			default:
				c.errf("OT001", sPos, sp+".strategy", "primaryKeyStrategy.strategy must be manual, uuidv7, ulid, snowflake or codeRule; got %q", pks.Strategy)
			}
		}
	}

	tPos := fieldPos(f, n, "titleProperty")
	if ot.TitleProperty == "" {
		c.errf("OT002", tPos, p+".titleProperty", "titleProperty is required")
	} else if tp, ok := ot.Properties[ot.TitleProperty]; !ok {
		c.errf("OT002", tPos, p+".titleProperty", "titleProperty %q is not a declared property%s", ot.TitleProperty, didYouMean(ot.TitleProperty, ot.PropertyOrder))
	} else if tp.Type.Base == TMediaReference {
		c.errf("OT041", tPos, p+".titleProperty", "titleProperty %q cannot be of type mediaReference", ot.TitleProperty)
	}
}

func (c *compiler) checkAuthz(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot.Authz == nil {
		return
	}
	an := fieldNode(n, "authz")
	ap := p + ".authz"
	c.checkKeys(f, an, ap, "fgaType", "tuples")
	if ot.Authz.FGAType == "" {
		c.errf("G005", posOf(f, an), ap+".fgaType", "authz.fgaType is required")
	}
	for i, t := range ot.Authz.Tuples {
		tp := fmt.Sprintf("%s.tuples[%d]", ap, i)
		if t.Relation == "" || t.Target == "" {
			c.errf("G005", posOf(f, an), tp, "authz tuple requires relation and target")
		}
		for _, m := range reTemplate.FindAllStringSubmatch(t.Target, -1) {
			if _, ok := ot.Properties[m[1]]; !ok {
				c.errf("OT010", posOf(f, an), tp+".target", "template references unknown property %q%s", m[1], didYouMean(m[1], ot.PropertyOrder))
			}
		}
	}
}

// ---------- link types ----------

func (c *compiler) compileLinkType(l located[rawLinkType]) {
	r, f, n := l.v, l.file, l.node
	p := "linkTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "targetOntology", "from", "to", "foreignKey", "joinTable", "viaObjectType", "properties")
	if !reMemberName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "link type apiName %q must match %s", r.APIName, reMemberName)
	}
	if prev, ok := c.out.LinkTypes[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate link type %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	lt := &LinkType{
		APIName:          r.APIName,
		DisplayName:      r.DisplayName,
		I18n:             r.I18n,
		Status:           SemanticStatus(strings.ToUpper(strings.TrimSpace(r.Status))),
		DeprecatedReason: strings.TrimSpace(r.DeprecatedReason),
		ReplacedBy:       strings.TrimSpace(r.ReplacedBy),
		SunsetAt:         strings.TrimSpace(r.SunsetAt),
		TargetOntology:   strings.TrimSpace(r.TargetOntology),
		From:             LinkSide{ObjectType: r.From.ObjectType, APIName: r.From.APIName, Cardinality: Cardinality(r.From.Cardinality)},
		To:               LinkSide{ObjectType: r.To.ObjectType, APIName: r.To.APIName, Cardinality: Cardinality(r.To.Cardinality)},
		ForeignKey:       r.ForeignKey,
		JoinTable:        r.JoinTable,
		ViaObjectType:    r.ViaObjectType,
		TableName:        LinkTableName(c.out.APIName, r.APIName),
		Pos:              posOf(f, n),
	}
	c.out.LinkTypes[r.APIName] = lt
	if lt.TargetOntology != "" {
		c.compileCrossOntologyLinkType(l, lt)
		return
	}

	endsOK := true
	sides := []struct {
		key  string
		side LinkSide
	}{{"from", lt.From}, {"to", lt.To}}
	for _, s := range sides {
		sn := fieldNode(n, s.key)
		sp := p + "." + s.key
		c.checkKeys(f, sn, sp, "objectType", "apiName", "cardinality")
		if _, ok := c.out.ObjectTypes[s.side.ObjectType]; !ok {
			c.errf("LT001", fieldPos(f, sn, "objectType"), sp+".objectType", "object type %q not found%s", s.side.ObjectType, didYouMean(s.side.ObjectType, keys(c.out.ObjectTypes)))
			endsOK = false
		}
		if !reMemberName.MatchString(s.side.APIName) {
			c.errf("G003", fieldPos(f, sn, "apiName"), sp+".apiName", "link navigation name %q must match %s", s.side.APIName, reMemberName)
		}
		if s.side.Cardinality != CardOne && s.side.Cardinality != CardMany {
			c.errf("G005", fieldPos(f, sn, "cardinality"), sp+".cardinality", "cardinality must be ONE or MANY; got %q", s.side.Cardinality)
		}
	}
	if !endsOK {
		return
	}

	// LT002: the navigation name lives on the side's object type.
	for _, s := range sides {
		ot := c.out.ObjectTypes[s.side.ObjectType]
		sp := p + "." + s.key + ".apiName"
		pos := fieldPos(f, fieldNode(n, s.key), "apiName")
		if _, isProp := ot.Properties[s.side.APIName]; isProp {
			c.errf("LT002", pos, sp, "navigation name %q conflicts with a property of %s", s.side.APIName, ot.APIName)
			continue
		}
		names := c.linkNames[ot.APIName]
		if names == nil {
			names = map[string]string{}
			c.linkNames[ot.APIName] = names
		}
		if other, ok := names[s.side.APIName]; ok {
			c.errf("LT002", pos, sp, "navigation name %q on %s is already used by link %q", s.side.APIName, ot.APIName, other)
			continue
		}
		names[s.side.APIName] = lt.APIName
	}

	hasFK, hasJT, hasVia := lt.ForeignKey != nil, lt.JoinTable != nil, lt.ViaObjectType != nil
	backingCount := 0
	if hasFK {
		backingCount++
	}
	if hasJT {
		backingCount++
	}
	if hasVia {
		backingCount++
	}
	m2m := lt.From.Cardinality == CardMany && lt.To.Cardinality == CardMany
	switch {
	case backingCount != 1:
		c.errf("LT003", posOf(f, n), p, "exactly one of foreignKey, joinTable, or viaObjectType must be set")
		return
	case m2m && hasFK:
		c.errf("LT003", fieldPos(f, n, "foreignKey"), p+".foreignKey", "many-to-many links must use joinTable or viaObjectType")
		return
	case !m2m && hasJT:
		c.errf("LT003", fieldPos(f, n, "joinTable"), p+".joinTable", "one-to-many / one-to-one links must use foreignKey or viaObjectType")
		return
	}

	if hasVia {
		via := lt.ViaObjectType
		vn := fieldNode(n, "viaObjectType")
		vp := p + ".viaObjectType"
		c.checkKeys(f, vn, vp, "objectType", "fromProperty", "toProperty")
		if fieldNode(n, "properties") != nil {
			c.errf("LT009", fieldPos(f, n, "properties"), p+".properties",
				"viaObjectType links expose properties directly from intermediary object type %q; declare properties there instead", via.ObjectType)
		}
		midOT, ok := c.out.ObjectTypes[via.ObjectType]
		if !ok {
			c.errf("LT009", fieldPos(f, vn, "objectType"), vp+".objectType",
				"viaObjectType %q not found%s", via.ObjectType, didYouMean(via.ObjectType, keys(c.out.ObjectTypes)))
			return
		}
		if !midOT.HasMaterializedTable() {
			c.errf("LT009", fieldPos(f, vn, "objectType"), vp+".objectType",
				"viaObjectType %q must be a materialized object type", via.ObjectType)
			return
		}
		if via.FromProperty == "" || via.ToProperty == "" {
			c.errf("LT009", posOf(f, vn), vp, "viaObjectType requires both fromProperty and toProperty")
			return
		}
		if via.FromProperty == via.ToProperty {
			c.errf("LT009", fieldPos(f, vn, "toProperty"), vp+".toProperty",
				"viaObjectType.fromProperty and toProperty must be distinct properties (both are %q)", via.FromProperty)
			return
		}
		checkEnd := func(propName, fieldKey, endOTName string) {
			pr, exists := midOT.Properties[propName]
			if !exists {
				c.errf("LT009", fieldPos(f, vn, fieldKey), vp+"."+fieldKey,
					"property %q not found on intermediary object type %s%s", propName, midOT.APIName, didYouMean(propName, midOT.PropertyOrder))
				return
			}
			if pr.IsDerived() || !pr.Type.Base.IsScalar() {
				c.errf("LT009", fieldPos(f, vn, fieldKey), vp+"."+fieldKey,
					"intermediary property %s.%s must be a stored scalar property; got %s", midOT.APIName, propName, pr.Type)
				return
			}
			endOT := c.out.ObjectTypes[endOTName]
			if endPK := endOT.Properties[endOT.PrimaryKey]; endPK != nil && pr.Type.Base != endPK.Type.Base {
				c.errf("LT009", fieldPos(f, vn, fieldKey), vp+"."+fieldKey,
					"intermediary property %s.%s is %s but %s.%s (primary key) is %s", midOT.APIName, propName, pr.Type, endOT.APIName, endOT.PrimaryKey, endPK.Type)
			}
		}
		checkEnd(via.FromProperty, "fromProperty", lt.From.ObjectType)
		checkEnd(via.ToProperty, "toProperty", lt.To.ObjectType)
		lt.TableName = midOT.TableName
		return
	}

	if hasJT {
		jt := lt.JoinTable
		jn := fieldNode(n, "joinTable")
		c.checkKeys(f, jn, p+".joinTable", "connector", "table", "fromColumn", "toColumn", "columnMapping")
		if _, ok := c.out.Connectors[jt.Connector]; !ok {
			c.errf("LT005", fieldPos(f, jn, "connector"), p+".joinTable.connector", "connector %q is not declared in ontology.connectors%s", jt.Connector, didYouMean(jt.Connector, keys(c.out.Connectors)))
		}
		if jt.Table == "" || jt.FromColumn == "" || jt.ToColumn == "" {
			c.errf("G005", posOf(f, jn), p+".joinTable", "joinTable requires table, fromColumn and toColumn")
		}
		c.compileLinkProperties(f, n, p, lt)
		return
	}

	if fieldNode(n, "properties") != nil {
		c.errf("LT006", fieldPos(f, n, "properties"), p+".properties", "edge properties are only supported on joinTable (many-to-many) link types")
	}

	fk := lt.ForeignKey
	fn := fieldNode(n, "foreignKey")
	fp := p + ".foreignKey"
	c.checkKeys(f, fn, fp, "on", "property")
	var target string
	switch fk.On {
	case lt.From.ObjectType:
		target = lt.To.ObjectType
	case lt.To.ObjectType:
		target = lt.From.ObjectType
	default:
		c.errf("LT004", fieldPos(f, fn, "on"), fp+".on", "foreignKey.on must be one of the linked object types (%s, %s); got %q", lt.From.ObjectType, lt.To.ObjectType, fk.On)
		return
	}
	if lt.From.ObjectType != lt.To.ObjectType {
		fkSide := lt.From
		if fk.On == lt.To.ObjectType {
			fkSide = lt.To
		}
		if fkSide.Cardinality != CardOne {
			c.errf("LT004", fieldPos(f, fn, "on"), fp+".on", "the object holding the foreign key (%s) must navigate with cardinality ONE", fk.On)
		}
	}
	onOT := c.out.ObjectTypes[fk.On]
	fkProp, ok := onOT.Properties[fk.Property]
	if !ok {
		c.errf("LT004", fieldPos(f, fn, "property"), fp+".property", "property %q not found on %s%s", fk.Property, fk.On, didYouMean(fk.Property, onOT.PropertyOrder))
		return
	}
	tgt := c.out.ObjectTypes[target]
	if tgtPK, ok := tgt.Properties[tgt.PrimaryKey]; ok && fkProp.Type.Base != tgtPK.Type.Base {
		c.errf("LT004", fieldPos(f, fn, "property"), fp+".property", "foreign key %s.%s is %s but %s.%s (primary key) is %s", fk.On, fk.Property, fkProp.Type, tgt.APIName, tgt.PrimaryKey, tgtPK.Type)
	}
}

// ObjectTableName returns the ontology-namespaced PostgreSQL table for an object type so
// distinct ontologies defining identically named object types never collide physically.
func ObjectTableName(ontologyAPIName, objectAPIName string) string {
	if ontologyAPIName == "" {
		return "obj." + ToSnake(objectAPIName)
	}
	return "obj." + ToSnake(ontologyAPIName) + "__" + ToSnake(objectAPIName)
}

// LinkTableName returns the ontology-namespaced PostgreSQL join table for a many-to-many link type.
func LinkTableName(ontologyAPIName, linkAPIName string) string {
	if ontologyAPIName == "" {
		return "obj.link_" + ToSnake(linkAPIName)
	}
	return "obj." + ToSnake(ontologyAPIName) + "__link_" + ToSnake(linkAPIName)
}

// checksum is the sha256 of the canonical JSON (map keys are sorted by encoding/json; positions excluded).
func checksum(o *CompiledOntology) (string, error) {
	cp := *o
	cp.Checksum = ""
	cp.Version = 0
	cp.GitCommit = ""
	b, err := json.Marshal(cp)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

var rePGReplicationIdent = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
var reArchiveDatasetName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func validPGReplicationIdent(s string) bool {
	return rePGReplicationIdent.MatchString(s)
}

func normalizeAliases(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *compiler) checkRetention(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot.Retention == nil {
		return
	}
	rp := p + ".retention"
	pos := fieldPos(f, n, "retention")
	if ot.IsVirtual() || ot.IsVirtualTable() {
		c.errf("OT035", pos, rp, "retention policy is only supported on materialized object types")
		return
	}
	if ot.Retention.TTLDays < 1 {
		c.errf("OT035", pos, rp+".ttlDays", "retention.ttlDays must be >= 1; got %d", ot.Retention.TTLDays)
	}
	ot.Retention.ArchiveDataset = strings.TrimSpace(ot.Retention.ArchiveDataset)
	if !reArchiveDatasetName.MatchString(ot.Retention.ArchiveDataset) {
		c.errf("OT035", pos, rp+".archiveDataset", "retention.archiveDataset %q must match %s", ot.Retention.ArchiveDataset, reArchiveDatasetName)
	}
	mode := strings.ToUpper(strings.TrimSpace(ot.Retention.Mode))
	if mode == "" {
		mode = "SOFT_DELETE"
	}
	if mode != "SOFT_DELETE" && mode != "HARD_DELETE" {
		c.errf("OT035", pos, rp+".mode", "retention.mode must be SOFT_DELETE or HARD_DELETE; got %q", ot.Retention.Mode)
	}
	ot.Retention.Mode = mode
}
