package codegen

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
)

// SubsetSpec declares the exact ontology assets an application-scoped SDK requests.
// Transitive dependencies (types referenced by selected actions, functions, links, or interfaces)
// are automatically closed so generated code always compiles cleanly while excluding unselected assets.
type SubsetSpec struct {
	AppID            string   `yaml:"appId" json:"appId,omitempty"`
	DisplayName      string   `yaml:"displayName" json:"displayName,omitempty"`
	SDKVersion       string   `yaml:"sdkVersion" json:"sdkVersion,omitempty"`
	OAuthClientID    string   `yaml:"oauthClientId" json:"oauthClientId,omitempty"`
	ObjectTypes      []string `yaml:"objectTypes" json:"objectTypes,omitempty"`
	Interfaces       []string `yaml:"interfaces" json:"interfaces,omitempty"`
	LinkTypes        []string `yaml:"linkTypes" json:"linkTypes,omitempty"`
	ActionTypes      []string `yaml:"actionTypes" json:"actionTypes,omitempty"`
	FunctionTypes    []string `yaml:"functionTypes" json:"functionTypes,omitempty"`
	AgentTypes       []string `yaml:"agentTypes" json:"agentTypes,omitempty"`
	IncludeMediaSets bool     `yaml:"includeMediaSets" json:"includeMediaSets,omitempty"`
}

// IsEmpty reports whether no explicit asset filters are requested (full ontology mode).
func (s *SubsetSpec) IsEmpty() bool {
	if s == nil {
		return true
	}
	return len(s.ObjectTypes) == 0 &&
		len(s.Interfaces) == 0 &&
		len(s.LinkTypes) == 0 &&
		len(s.ActionTypes) == 0 &&
		len(s.FunctionTypes) == 0 &&
		len(s.AgentTypes) == 0 &&
		!s.IncludeMediaSets
}

// SubsetReport describes what was explicitly selected vs automatically inferred into the transitive closure.
type SubsetReport struct {
	ExplicitObjectTypes   []string     `json:"explicitObjectTypes"`
	InferredObjectTypes   []string     `json:"inferredObjectTypes"`
	ExplicitInterfaces    []string     `json:"explicitInterfaces"`
	InferredInterfaces    []string     `json:"inferredInterfaces"`
	ExplicitLinkTypes     []string     `json:"explicitLinkTypes"`
	InferredLinkTypes     []string     `json:"inferredLinkTypes"`
	ExplicitActionTypes   []string     `json:"explicitActionTypes"`
	ExplicitFunctionTypes []string     `json:"explicitFunctionTypes"`
	ExplicitAgentTypes    []string     `json:"explicitAgentTypes"`
	IncludeMediaSets      bool         `json:"includeMediaSets"`
	Drift                 []DriftIssue `json:"drift,omitempty"`
}

// DriftIssue reports a mismatch between an application's declared SDK scope and the active ontology version.
type DriftIssue struct {
	Kind      string `json:"kind"`      // MISSING_ASSET | BROKEN_REFERENCE
	AssetKind string `json:"assetKind"` // objectType | interface | linkType | actionType | functionType | agentType
	AssetName string `json:"assetName"`
	Message   string `json:"message"`
}

// ParseAppManifest parses a YAML or JSON application SDK manifest file.
// Supports both flat SubsetSpec documents and wrapped `application:` / `sdkApplication:` blocks.
func ParseAppManifest(raw []byte) (*SubsetSpec, error) {
	type appEnvelope struct {
		Application    *SubsetSpec `yaml:"application" json:"application"`
		SDKApplication *SubsetSpec `yaml:"sdkApplication" json:"sdkApplication"`
		APIName        string      `yaml:"apiName" json:"apiName"`
		SubsetSpec     `yaml:",inline"`
	}
	var env appEnvelope
	if err := yaml.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("parse sdk app manifest: %w", err)
	}
	var m SubsetSpec
	switch {
	case env.Application != nil:
		m = *env.Application
		if m.AppID == "" {
			var sub struct {
				Application struct {
					APIName string `yaml:"apiName" json:"apiName"`
				} `yaml:"application" json:"application"`
			}
			_ = yaml.Unmarshal(raw, &sub)
			m.AppID = sub.Application.APIName
		}
	case env.SDKApplication != nil:
		m = *env.SDKApplication
		if m.AppID == "" {
			var sub struct {
				SDKApplication struct {
					APIName string `yaml:"apiName" json:"apiName"`
				} `yaml:"sdkApplication" json:"sdkApplication"`
			}
			_ = yaml.Unmarshal(raw, &sub)
			m.AppID = sub.SDKApplication.APIName
		}
	default:
		m = env.SubsetSpec
		if m.AppID == "" {
			m.AppID = env.APIName
		}
	}
	if m.IsEmpty() {
		return nil, fmt.Errorf("sdk app manifest must declare at least one of objectTypes, interfaces, linkTypes, actionTypes, functionTypes, agentTypes, or includeMediaSets")
	}
	return &m, nil
}

// DetectDrift reports assets declared in s that no longer exist in ont.
func DetectDrift(ont *spec.CompiledOntology, s SubsetSpec) []DriftIssue {
	var issues []DriftIssue
	if ont == nil {
		return issues
	}
	for _, name := range cleanNames(s.ObjectTypes) {
		if ont.ObjectTypes[name] == nil {
			issues = append(issues, DriftIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: "objectType",
				AssetName: name,
				Message:   fmt.Sprintf("object type %q is not present in ontology %s v%d", name, ont.APIName, ont.Version),
			})
		}
	}
	for _, name := range cleanNames(s.Interfaces) {
		if ont.InterfaceTypes[name] == nil {
			issues = append(issues, DriftIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: "interface",
				AssetName: name,
				Message:   fmt.Sprintf("interface %q is not present in ontology %s v%d", name, ont.APIName, ont.Version),
			})
		}
	}
	for _, name := range cleanNames(s.LinkTypes) {
		if ont.LinkTypes[name] == nil {
			issues = append(issues, DriftIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: "linkType",
				AssetName: name,
				Message:   fmt.Sprintf("link type %q is not present in ontology %s v%d", name, ont.APIName, ont.Version),
			})
		}
	}
	for _, name := range cleanNames(s.ActionTypes) {
		if ont.ActionTypes[name] == nil {
			issues = append(issues, DriftIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: "actionType",
				AssetName: name,
				Message:   fmt.Sprintf("action type %q is not present in ontology %s v%d", name, ont.APIName, ont.Version),
			})
		}
	}
	for _, name := range cleanNames(s.FunctionTypes) {
		if ont.FunctionTypes[name] == nil {
			issues = append(issues, DriftIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: "functionType",
				AssetName: name,
				Message:   fmt.Sprintf("function type %q is not present in ontology %s v%d", name, ont.APIName, ont.Version),
			})
		}
	}
	for _, name := range cleanNames(s.AgentTypes) {
		if ont.AgentTypes[name] == nil {
			issues = append(issues, DriftIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: "agentType",
				AssetName: name,
				Message:   fmt.Sprintf("agent type %q is not present in ontology %s v%d", name, ont.APIName, ont.Version),
			})
		}
	}
	return issues
}

// Subset returns a shallow-cloned CompiledOntology restricted to the transitive closure of s,
// along with a report distinguishing explicit selections from inferred closure dependencies.
// When s is nil or empty, ont is returned unchanged.
func Subset(ont *spec.CompiledOntology, s *SubsetSpec) (*spec.CompiledOntology, SubsetReport, error) {
	if ont == nil {
		return nil, SubsetReport{}, fmt.Errorf("nil compiled ontology")
	}
	if s.IsEmpty() {
		return ont, SubsetReport{
			ExplicitObjectTypes:   sortedKeys(ont.ObjectTypes),
			ExplicitInterfaces:    sortedKeys(ont.InterfaceTypes),
			ExplicitLinkTypes:     sortedKeys(ont.LinkTypes),
			ExplicitActionTypes:   sortedKeys(ont.ActionTypes),
			ExplicitFunctionTypes: sortedKeys(ont.FunctionTypes),
			ExplicitAgentTypes:    sortedKeys(ont.AgentTypes),
			IncludeMediaSets:      true,
		}, nil
	}

	drift := DetectDrift(ont, *s)

	explicitOT := map[string]bool{}
	explicitIF := map[string]bool{}
	explicitLT := map[string]bool{}
	explicitAT := map[string]bool{}
	explicitFT := map[string]bool{}
	explicitAG := map[string]bool{}

	keepOT := map[string]bool{}
	keepIF := map[string]bool{}
	keepLT := map[string]bool{}
	keepAT := map[string]bool{}
	keepFT := map[string]bool{}
	keepAG := map[string]bool{}
	keepVT := map[string]bool{}
	keepSP := map[string]bool{}

	var addInterface func(name string)
	var addObjectType func(name string)
	var addLinkType func(name string)

	addValueType := func(vt string) {
		if vt != "" && ont.ValueTypes[vt] != nil {
			keepVT[vt] = true
		}
	}

	addSharedProp := func(sp string) {
		if sp != "" && ont.SharedProperties[sp] != nil {
			keepSP[sp] = true
			addValueType(ont.SharedProperties[sp].ValueType)
		}
	}

	addInterface = func(name string) {
		it := ont.InterfaceTypes[name]
		if it == nil || keepIF[name] {
			return
		}
		keepIF[name] = true
		for _, p := range it.Properties {
			if p != nil {
				addValueType(p.ValueType)
				addSharedProp(p.SharedProperty)
			}
		}
		for _, parent := range it.Extends {
			addInterface(parent)
		}
		for _, anc := range it.Ancestors {
			addInterface(anc)
		}
	}

	addObjectType = func(name string) {
		ot := ont.ObjectTypes[name]
		if ot == nil || keepOT[name] {
			return
		}
		keepOT[name] = true
		for _, p := range ot.Properties {
			if p != nil {
				addValueType(p.ValueType)
				addSharedProp(p.SharedProperty)
			}
		}
		for _, iface := range ot.Implements {
			addInterface(iface)
		}
	}

	addLinkType = func(name string) {
		lt := ont.LinkTypes[name]
		if lt == nil || keepLT[name] {
			return
		}
		keepLT[name] = true
		addObjectType(lt.From.ObjectType)
		addObjectType(lt.To.ObjectType)
		if lt.ViaObjectType != nil && lt.ViaObjectType.ObjectType != "" {
			addObjectType(lt.ViaObjectType.ObjectType)
		}
		for _, p := range lt.Properties {
			if p != nil {
				addValueType(p.ValueType)
				addSharedProp(p.SharedProperty)
			}
		}
	}

	// 1. Seed explicit selections.
	for _, n := range cleanNames(s.ObjectTypes) {
		if ont.ObjectTypes[n] != nil {
			explicitOT[n] = true
			addObjectType(n)
		}
	}
	for _, n := range cleanNames(s.Interfaces) {
		if ont.InterfaceTypes[n] != nil {
			explicitIF[n] = true
			addInterface(n)
		}
	}
	for _, n := range cleanNames(s.LinkTypes) {
		if ont.LinkTypes[n] != nil {
			explicitLT[n] = true
			addLinkType(n)
		}
	}

	// 2. Close Actions -> parameter objectRefs, rule target types, and rule link types.
	for _, n := range cleanNames(s.ActionTypes) {
		at := ont.ActionTypes[n]
		if at == nil {
			continue
		}
		explicitAT[n] = true
		keepAT[n] = true
		for _, p := range at.Parameters {
			if p == nil {
				continue
			}
			addValueType(p.ValueType)
			if p.Type.ObjectType != "" {
				addObjectType(p.Type.ObjectType)
			}
		}
		for _, r := range at.Rules {
			if r.ObjectType != "" {
				addObjectType(r.ObjectType)
			}
			if r.LinkType != "" {
				addLinkType(r.LinkType)
			}
		}
	}

	// 3. Close Functions -> parameter & output objectRefs/objectSets/interfaces + value types.
	for _, n := range cleanNames(s.FunctionTypes) {
		ft := ont.FunctionTypes[n]
		if ft == nil {
			continue
		}
		explicitFT[n] = true
		keepFT[n] = true
		for _, p := range ft.Parameters {
			if p == nil {
				continue
			}
			addValueType(p.ValueType)
			if p.Type.ObjectType != "" {
				addObjectType(p.Type.ObjectType)
			}
			if p.Type.Interface != "" {
				addInterface(p.Type.Interface)
			}
		}
		if ft.Output.Type.ObjectType != "" {
			addObjectType(ft.Output.Type.ObjectType)
		}
		if ft.Output.Type.Interface != "" {
			addInterface(ft.Output.Type.Interface)
		}
	}

	// 4. Select explicitly authorized AgentTypes (strict least-privilege: zero agent code when omitted).
	for _, n := range cleanNames(s.AgentTypes) {
		if ont.AgentTypes[n] != nil {
			explicitAG[n] = true
			keepAG[n] = true
		}
	}

	cloned := &spec.CompiledOntology{
		APIName:          ont.APIName,
		DisplayName:      ont.DisplayName,
		Description:      ont.Description,
		I18n:             ont.I18n,
		Version:          ont.Version,
		GitCommit:        ont.GitCommit,
		ActionLogs:       ont.ActionLogs,
		Checksum:         ont.Checksum,
		Connectors:       map[string]spec.Connector{},
		ValueTypes:       map[string]*spec.ValueType{},
		SharedProperties: map[string]*spec.SharedProperty{},
		ObjectTypes:      map[string]*spec.ObjectType{},
		InterfaceTypes:   map[string]*spec.InterfaceType{},
		LinkTypes:        map[string]*spec.LinkType{},
		ActionTypes:      map[string]*spec.ActionType{},
		FunctionTypes:    map[string]*spec.FunctionType{},
		AgentTypes:       map[string]*spec.AgentType{},
		Webhooks:         map[string]*spec.Webhook{},
	}
	for k := range keepVT {
		cloned.ValueTypes[k] = ont.ValueTypes[k]
	}
	for k := range keepSP {
		cloned.SharedProperties[k] = ont.SharedProperties[k]
	}
	for k := range keepOT {
		cloned.ObjectTypes[k] = ont.ObjectTypes[k]
	}
	for k := range keepIF {
		cloned.InterfaceTypes[k] = ont.InterfaceTypes[k]
	}
	for k := range keepLT {
		cloned.LinkTypes[k] = ont.LinkTypes[k]
	}
	for k := range keepAT {
		cloned.ActionTypes[k] = ont.ActionTypes[k]
	}
	for k := range keepFT {
		cloned.FunctionTypes[k] = ont.FunctionTypes[k]
	}
	for k := range keepAG {
		cloned.AgentTypes[k] = ont.AgentTypes[k]
	}

	report := SubsetReport{
		ExplicitObjectTypes:   sortedMapKeys(explicitOT),
		InferredObjectTypes:   diffKeys(keepOT, explicitOT),
		ExplicitInterfaces:    sortedMapKeys(explicitIF),
		InferredInterfaces:    diffKeys(keepIF, explicitIF),
		ExplicitLinkTypes:     sortedMapKeys(explicitLT),
		InferredLinkTypes:     diffKeys(keepLT, explicitLT),
		ExplicitActionTypes:   sortedMapKeys(explicitAT),
		ExplicitFunctionTypes: sortedMapKeys(explicitFT),
		ExplicitAgentTypes:    sortedMapKeys(explicitAG),
		IncludeMediaSets:      s.IncludeMediaSets,
		Drift:                 drift,
	}
	return cloned, report, nil
}

// mediaSetsEnabled reports whether multimodal Media Sets code should be emitted.
// Full-ontology generation always emits Media Sets; application-scoped Subsets emit them ONLY when explicitly opted in.
func mediaSetsEnabled(opts Options) bool {
	if opts.includeMediaSetsOverride != nil {
		return *opts.includeMediaSetsOverride
	}
	if opts.Subset == nil || opts.Subset.IsEmpty() {
		return true
	}
	return opts.Subset.IncludeMediaSets
}

type linkedFieldInfo struct {
	NavName    string
	TargetType string
	PropName   string
	Path       string
}

func isLinkedScalarBase(b spec.BaseType) bool {
	switch b {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal,
		spec.TBoolean, spec.TDate, spec.TTimestamp:
		return true
	default:
		return false
	}
}

// linkedFieldsOf returns deterministic 1-hop single-valued FK scalar properties on rootType,
// matching objstore.ResolveLinkedField semantics and respecting any active Subset scope.
func linkedFieldsOf(ont *spec.CompiledOntology, rootType string) []linkedFieldInfo {
	ot := ont.ObjectTypes[rootType]
	if ot == nil {
		return nil
	}
	var out []linkedFieldInfo
	for _, navName := range ont.NavigationNames(rootType) {
		if p := ot.Properties[navName]; p != nil && p.Type.Base == spec.TStruct {
			continue
		}
		nav, ok := ont.Navigate(rootType, navName)
		if !ok || nav.Many || nav.TargetOntology != "" || nav.Link == nil || nav.Link.ForeignKey == nil || nav.Link.IsVirtual() || nav.Link.ViaObjectType != nil {
			continue
		}
		tgtOT := ont.ObjectTypes[nav.Target]
		if tgtOT == nil {
			continue
		}
		for _, pn := range tgtOT.PropertyOrder {
			tp := tgtOT.Properties[pn]
			if tp == nil || tp.IsDerived() || !isLinkedScalarBase(tp.Type.Base) {
				continue
			}
			out = append(out, linkedFieldInfo{
				NavName:    navName,
				TargetType: nav.Target,
				PropName:   pn,
				Path:       navName + "." + pn,
			})
		}
	}
	return out
}

// resolveSubset applies opts.Subset when configured and populates opts metadata defaults.
func resolveSubset(ont *spec.CompiledOntology, opts *Options) (*spec.CompiledOntology, error) {
	if opts == nil || opts.Subset == nil || opts.Subset.IsEmpty() {
		return ont, nil
	}
	if opts.AppID == "" && opts.Subset.AppID != "" {
		opts.AppID = opts.Subset.AppID
	}
	if opts.SDKVersion == "" && opts.Subset.SDKVersion != "" {
		opts.SDKVersion = opts.Subset.SDKVersion
	}
	if opts.OAuthClientID == "" && opts.Subset.OAuthClientID != "" {
		opts.OAuthClientID = opts.Subset.OAuthClientID
	}
	incMedia := opts.Subset.IncludeMediaSets
	opts.includeMediaSetsOverride = &incMedia
	sub, _, err := Subset(ont, opts.Subset)
	return sub, err
}

// actionTouchedObjectTypes statically extracts object types modified/created/deleted by an ActionType's rules & params.
func actionTouchedObjectTypes(ont *spec.CompiledOntology, at *spec.ActionType) []string {
	seen := map[string]bool{}
	if at == nil {
		return nil
	}
	for _, r := range at.Rules {
		if r.ObjectType != "" {
			seen[r.ObjectType] = true
		}
		if r.Object != "" {
			ref := spec.ParamRef(r.Object)
			if p := at.Parameters[ref]; p != nil && p.Type.ObjectType != "" {
				seen[p.Type.ObjectType] = true
			}
		}
		if r.LinkType != "" && ont != nil {
			if lt := ont.LinkTypes[r.LinkType]; lt != nil {
				if lt.From.ObjectType != "" {
					seen[lt.From.ObjectType] = true
				}
				if lt.To.ObjectType != "" {
					seen[lt.To.ObjectType] = true
				}
				if lt.ViaObjectType != nil && lt.ViaObjectType.ObjectType != "" {
					seen[lt.ViaObjectType.ObjectType] = true
				}
			}
		}
	}
	for _, p := range at.Parameters {
		if p != nil && p.Type.ObjectType != "" {
			seen[p.Type.ObjectType] = true
		}
	}
	return sortedMapKeys(seen)
}

func cleanNames(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func sortedMapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func diffKeys(all, explicit map[string]bool) []string {
	out := []string{}
	for k, v := range all {
		if v && !explicit[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
