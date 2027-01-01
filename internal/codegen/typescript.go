// Package codegen generates typed client SDKs from a compiled ontology.
package codegen

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

//go:embed runtime.ts
var runtimeTS string

//go:embed runtime_mediasets.ts
var runtimeMediaSetsTS string

//go:embed runtime_agents.ts
var runtimeAgentsTS string

// Options controls generation.
type Options struct {
	// Header is a free-form line added to the file comment (e.g. the source commit).
	Header string

	// AppID, SDKVersion, and OAuthClientID annotate application-scoped SDKs.
	AppID         string
	SDKVersion    string
	OAuthClientID string

	// Subset restricts generated types, interfaces, links, actions, functions, agents, and Media Sets to an application closure.
	Subset *SubsetSpec

	// includeMediaSetsOverride preserves the resolved Media Sets flag across internal delegates (e.g. ReactPackage).
	includeMediaSetsOverride *bool

	// ClientImportPath, when set in React(), imports client types from that path instead of inlining runtime.ts.
	ClientImportPath string

	// JavaPackage and JavaClass name the generated Java file's package and class (Java only).
	JavaPackage string
	JavaClass   string

	// GoPackage names the generated Go package (Go only; default derived from ontology apiName).
	GoPackage string
}

var reIdent = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// tsReserved lists identifiers that cannot be used as TypeScript type or member names.
var tsReserved = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields("break case catch class const continue debugger default delete do else enum export extends false finally for function if import in instanceof new null return super switch this throw true try typeof var void while with") {
		m[w] = true
	}
	return m
}()

func quote(s string) string { return strconv.Quote(s) } // Go and JSON/TS escaping agree for the strings we emit

// key renders an object property key, quoting it when it is not a plain identifier.
func key(s string) string {
	if reIdent.MatchString(s) {
		return s
	}
	return quote(s)
}

func typeName(apiName string) string {
	n := apiName
	if !reIdent.MatchString(n) || tsReserved[n] {
		n = "T_" + regexp.MustCompile(`[^A-Za-z0-9_$]`).ReplaceAllString(n, "_")
	}
	return n
}

func union(values []string) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = quote(v)
	}
	return strings.Join(parts, " | ")
}

// tsType maps a property or parameter base type to TypeScript. Decimals are strings (exact),
// dates/timestamps are ISO strings, geopoints are GeoPoint, and typed structs render inline fields.
func tsType(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, valueType string) string {
	return tsTypeWithFields(ont, t, c, valueType, nil, nil, false)
}

func tsTypeWithFields(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, valueType string,
	fields map[string]*spec.StructField, fieldOrder []string, isInput bool) string {

	if len(c.Enum) == 0 && valueType != "" {
		if vt := ont.ValueTypes[valueType]; vt != nil {
			c = vt.Constraints
		}
	}
	switch t.Base {
	case spec.TString:
		if len(c.Enum) > 0 {
			return union(c.Enum)
		}
		return "string"
	case spec.TInteger, spec.TLong:
		if len(c.Enum) > 0 {
			return strings.Join(c.Enum, " | ")
		}
		return "number"
	case spec.TDouble:
		return "number"
	case spec.TUUID, spec.TDecimal, spec.TDate, spec.TTimestamp, spec.TAttachment, spec.TTimeSeries:
		return "string"
	case spec.TBoolean:
		return "boolean"
	case spec.TGeoPoint:
		return "GeoPoint"
	case spec.TGeoShape:
		return "GeoShape"
	case spec.TMediaReference:
		return "MediaReference"
	case spec.TStruct:
		if len(fields) == 0 {
			return "Record<string, unknown>"
		}
		order := fieldOrder
		if len(order) == 0 {
			order = sortedKeys(fields)
		}
		var parts []string
		for _, fn := range order {
			sf := fields[fn]
			if sf == nil {
				continue
			}
			ft := tsTypeWithFields(ont, sf.Type, sf.Constraints, sf.ValueType, sf.Fields, sf.FieldOrder, isInput)
			if sf.Required {
				parts = append(parts, fmt.Sprintf("%s: %s", key(fn), ft))
			} else if isInput {
				parts = append(parts, fmt.Sprintf("%s?: %s", key(fn), ft))
			} else {
				parts = append(parts, fmt.Sprintf("%s?: %s | null", key(fn), ft))
			}
		}
		return "{ " + strings.Join(parts, "; ") + " }"
	case spec.TArray:
		if t.Elem != nil {
			var el string
			if t.Elem.Base == spec.TStruct && len(fields) > 0 {
				el = tsTypeWithFields(ont, *t.Elem, spec.Constraints{}, "", fields, fieldOrder, isInput)
			} else {
				el = tsType(ont, *t.Elem, spec.Constraints{}, "")
			}
			if strings.Contains(el, "|") || strings.Contains(el, "{") {
				el = "(" + el + ")"
			}
			return el + "[]"
		}
		return "unknown[]"
	case spec.TVector:
		return "number[]"
	}
	return "unknown"
}

func tsFunctionDataType(ont *spec.CompiledOntology, dt spec.FunctionDataType, c spec.Constraints, valueType string,
	fields map[string]*spec.StructField, fieldOrder []string, ifaceImplUnion map[string]string, isInput bool) string {

	switch dt.Kind {
	case spec.FKindObjectRef:
		if dt.Interface != "" {
			u := ifaceImplUnion[dt.Interface]
			if u == "" {
				u = "string"
			}
			return "ObjectRef<" + u + ">"
		}
		return "PK"
	case spec.FKindObjectRefList:
		if dt.Interface != "" {
			u := ifaceImplUnion[dt.Interface]
			if u == "" {
				u = "string"
			}
			return "Array<ObjectRef<" + u + ">>"
		}
		return "PK[]"
	case spec.FKindObjectSet:
		return "ObjectSetDef | ObjectSetExpr<any, any>"
	default:
		return tsTypeWithFields(ont, dt.Value, c, valueType, fields, fieldOrder, isInput)
	}
}

func deprecationNote(status spec.SemanticStatus, reason, replacedBy string, sunsetAt ...string) string {
	if status != spec.StatusDeprecated {
		return ""
	}
	msg := strings.TrimSpace(reason)
	if rb := strings.TrimSpace(replacedBy); rb != "" {
		if msg != "" {
			msg += " (replaced by " + rb + ")"
		} else {
			msg = "Use " + rb + " instead."
		}
	}
	if msg == "" {
		msg = "Deprecated in ontology schema."
	}
	if len(sunsetAt) > 0 {
		if s := strings.TrimSpace(sunsetAt[0]); s != "" {
			msg += " [sunset: " + s + "]"
		}
	}
	return msg
}

func sdkClientID(lang string, ont *spec.CompiledOntology, opts Options) string {
	target := strings.TrimSpace(opts.AppID)
	if target == "" {
		target = strings.TrimSpace(ont.APIName)
	}
	if target == "" {
		target = "ontology"
	}
	return "osdk/" + lang + "/" + target
}

func doc(b *bytes.Buffer, indent string, lines ...string) {
	var keep []string
	for _, l := range lines {
		if l = strings.TrimSpace(strings.ReplaceAll(l, "*/", "* /")); l != "" {
			keep = append(keep, l)
		}
	}
	if len(keep) == 0 {
		return
	}
	if len(keep) == 1 {
		fmt.Fprintf(b, "%s/** %s */\n", indent, keep[0])
		return
	}
	fmt.Fprintf(b, "%s/**\n", indent)
	for _, l := range keep {
		fmt.Fprintf(b, "%s * %s\n", indent, l)
	}
	fmt.Fprintf(b, "%s */\n", indent)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TypeScript renders a single self-contained TypeScript module for the ontology.
func TypeScript(ont *spec.CompiledOntology, opts Options) ([]byte, error) {
	sub, err := resolveSubset(ont, &opts)
	if err != nil {
		return nil, err
	}
	ont = sub
	withMedia := mediaSetsEnabled(opts)
	agents := sortedKeys(ont.AgentTypes)

	var b bytes.Buffer
	fmt.Fprintf(&b, "// Code generated by ontoctl sdk generate; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// Ontology %q version %d, checksum %s.\n", ont.APIName, ont.Version, ont.Checksum)
	if opts.AppID != "" {
		fmt.Fprintf(&b, "// Application %q SDK %s.\n", opts.AppID, opts.SDKVersion)
	}
	if opts.Header != "" {
		fmt.Fprintf(&b, "// %s\n", strings.ReplaceAll(opts.Header, "\n", " "))
	}
	b.WriteString("/* eslint-disable */\n\n")
	b.WriteString(runtimeTS)
	if withMedia {
		b.WriteString("\n")
		b.WriteString(runtimeMediaSetsTS)
	}
	if len(agents) > 0 {
		b.WriteString("\n")
		b.WriteString(runtimeAgentsTS)
	}

	b.WriteString("\n// ---------------------------------------------------------------------------\n")
	b.WriteString("// Ontology types\n")
	b.WriteString("// ---------------------------------------------------------------------------\n\n")
	fmt.Fprintf(&b, "export const ONTOLOGY = %s;\nexport const ONTOLOGY_VERSION = %d;\nexport const ONTOLOGY_CHECKSUM = %s;\nexport const DEFAULT_CLIENT_ID = %s;\n",
		quote(ont.APIName), ont.Version, quote(ont.Checksum), quote(sdkClientID("ts", ont, opts)))
	if opts.AppID != "" {
		fmt.Fprintf(&b, "export const APP_ID = %s;\n", quote(opts.AppID))
	}
	if opts.SDKVersion != "" {
		fmt.Fprintf(&b, "export const SDK_VERSION = %s;\n", quote(opts.SDKVersion))
	}
	if opts.OAuthClientID != "" {
		fmt.Fprintf(&b, "export const OAUTH_CLIENT_ID = %s;\n", quote(opts.OAuthClientID))
	}
	b.WriteString("\n")

	seen := map[string]string{}
	typeNameOf := map[string]string{}
	types := sortedKeys(ont.ObjectTypes)
	for _, name := range types {
		tn := typeName(name)
		if prev, dup := seen[tn]; dup {
			return nil, fmt.Errorf("object types %q and %q map to the same TypeScript name %q", prev, name, tn)
		}
		seen[tn] = name
		typeNameOf[name] = tn
	}
	for _, name := range types {
		tn := typeNameOf[name]
		ot := ont.ObjectTypes[name]
		otDocs := []string{ot.DisplayName, "Primary key: " + ot.PrimaryKey + "."}
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			otDocs = append(otDocs, "@deprecated "+dep)
		}
		doc(&b, "", otDocs...)
		fmt.Fprintf(&b, "export interface %sProperties {\n", tn)
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue // vectors are not returned by the query service
			}
			var notes []string
			if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
				notes = append(notes, fmt.Sprintf("%s: null when your clearance is lower.", p.Sensitivity))
			}
			if p.Type.Base == spec.TDecimal {
				notes = append(notes, "Exact decimal as a string.")
			}
			if p.Type.Base == spec.TTimestamp {
				notes = append(notes, "RFC 3339 timestamp.")
			}
			if dep := deprecationNote(p.Status, p.DeprecatedReason, p.ReplacedBy, p.SunsetAt); dep != "" {
				notes = append(notes, "@deprecated "+dep)
			}
			doc(&b, "  ", notes...)
			fmt.Fprintf(&b, "  %s: %s | null;\n", key(pn), tsTypeWithFields(ont, p.Type, p.Constraints, p.ValueType, p.Fields, p.FieldOrder, false))
		}
		b.WriteString("}\n")
		var dottedPaths []string
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			dottedPaths = appendFieldNames(dottedPaths, pn, p.Fields, p.FieldOrder)
		}
		navs := ont.NavigationNames(name)
		linkType := "never"
		if len(navs) > 0 {
			linkType = union(navs)
		}
		var depLinkDocs []string
		for _, nav := range navs {
			if n, ok := ont.Navigate(name, nav); ok && n.Link != nil {
				if dep := deprecationNote(n.Link.Status, n.Link.DeprecatedReason, n.Link.ReplacedBy, n.Link.SunsetAt); dep != "" {
					depLinkDocs = append(depLinkDocs, fmt.Sprintf("@deprecated Link %q: %s", nav, dep))
				}
			}
		}
		doc(&b, "", depLinkDocs...)
		fmt.Fprintf(&b, "export type %sLink = %s;\n", tn, linkType)
		var linkBranches []string
		for _, nav := range navs {
			n, ok := ont.Navigate(name, nav)
			if !ok || n.TargetOntology != "" || typeNameOf[n.Target] == "" {
				continue
			}
			linkBranches = append(linkBranches, fmt.Sprintf("{ path: %s; where?: %sWhere }", quote(nav), typeNameOf[n.Target]))
		}
		fieldExpr := "keyof " + tn + "Properties & string"
		if len(dottedPaths) > 0 {
			fmt.Fprintf(&b, "export type %sField = (%s) | %s;\n", tn, fieldExpr, union(dottedPaths))
			fieldExpr = tn + "Field"
		}
		linked := linkedFieldsOf(ont, name)
		linkedType := "never"
		if len(linked) > 0 {
			paths := make([]string, len(linked))
			for i, lf := range linked {
				paths[i] = lf.Path
			}
			linkedType = union(paths)
		}
		fmt.Fprintf(&b, "export type %sLinkedField = %s;\n", tn, linkedType)
		if len(linked) > 0 {
			fmt.Fprintf(&b, "export type %sOrderField = (%s) | %sLinkedField;\n", tn, fieldExpr, tn)
		} else {
			fmt.Fprintf(&b, "export type %sOrderField = %s;\n", tn, fieldExpr)
		}
		fmt.Fprintf(&b, "export type %sWhere =\n  | ScalarWhere<%s>\n  | { and: %sWhere[] }\n  | { or: %sWhere[] }\n  | { not: %sWhere }",
			tn, fieldExpr, tn, tn, tn)
		if len(linkBranches) > 0 {
			fmt.Fprintf(&b, "\n  | { link: %s }", strings.Join(linkBranches, " | "))
		}
		b.WriteString(";\n")
		fmt.Fprintf(&b, "export type %s = OntologyObject<%s, %sProperties>;\n", tn, quote(name), tn)
		if sm := ot.StateMachine; sm != nil {
			states := sm.AllStates()
			if len(states) > 0 {
				fmt.Fprintf(&b, "export type %sState = %s;\n", tn, union(states))
			}
			var termParts []string
			for _, ts := range sm.TerminalStates {
				termParts = append(termParts, quote(ts))
			}
			var trParts []string
			for _, tr := range sm.Transitions {
				fromParts := make([]string, len(tr.From))
				for i, f := range tr.From {
					fromParts[i] = quote(f)
				}
				actParts := make([]string, len(tr.AllowedActions))
				for i, a := range tr.AllowedActions {
					actParts[i] = quote(a)
				}
				trParts = append(trParts, fmt.Sprintf("{ from: [%s] as const, to: %s as const, allowedActions: [%s] as const }",
					strings.Join(fromParts, ", "), quote(tr.To), strings.Join(actParts, ", ")))
			}
			fmt.Fprintf(&b, "export const %sStateMachine = {\n  property: %s,\n  initial: %s,\n  terminalStates: [%s] as const,\n  enforceOnSync: %s,\n  transitions: [%s] as const,\n} as const;\n",
				tn, quote(sm.Property), quote(sm.Initial), strings.Join(termParts, ", "), quote(sm.EffectiveEnforceOnSync()), strings.Join(trParts, ", "))
		}
		b.WriteString("\n")
	}

	ifaces := sortedKeys(ont.InterfaceTypes)
	ifaceTypeOf := map[string]string{}
	ifaceImplUnion := map[string]string{}
	for _, iname := range ifaces {
		it := ont.InterfaceTypes[iname]
		itn := typeName(iname)
		if _, dup := seen[itn]; dup {
			itn = typeName("Interface_" + iname)
		}
		if prev, dup := seen[itn]; dup {
			return nil, fmt.Errorf("interface types %q and %q map to the same TypeScript name %q", prev, iname, itn)
		}
		seen[itn] = iname
		ifaceTypeOf[iname] = itn
		var impls []string
		for _, otName := range types {
			if ont.ObjectTypes[otName].ImplementsInterface(iname) {
				impls = append(impls, otName)
			}
		}
		if len(impls) > 0 {
			ifaceImplUnion[iname] = union(impls)
		} else {
			ifaceImplUnion[iname] = "string"
		}
		itDocs := []string{it.DisplayName, "Interface " + iname + "."}
		if dep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); dep != "" {
			itDocs = append(itDocs, "@deprecated "+dep)
		}
		doc(&b, "", itDocs...)
		fmt.Fprintf(&b, "export interface %sProperties {\n", itn)
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue
			}
			fmt.Fprintf(&b, "  %s: %s | null;\n", key(pn), tsTypeWithFields(ont, p.Type, p.Constraints, p.ValueType, p.Fields, p.FieldOrder, false))
		}
		b.WriteString("}\n")
		var dottedPaths []string
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			dottedPaths = appendFieldNames(dottedPaths, pn, p.Fields, p.FieldOrder)
		}
		ifFieldExpr := "keyof " + itn + "Properties & string"
		if len(dottedPaths) > 0 {
			fmt.Fprintf(&b, "export type %sField = (%s) | %s;\n", itn, ifFieldExpr, union(dottedPaths))
			ifFieldExpr = itn + "Field"
		}
		fmt.Fprintf(&b, "export type %sWhere =\n  | ScalarWhere<%s>\n  | { and: %sWhere[] }\n  | { or: %sWhere[] }\n  | { not: %sWhere };\n",
			itn, ifFieldExpr, itn, itn, itn)
		fmt.Fprintf(&b, "export type %s = OntologyObject<%s, %sProperties>;\n\n", itn, ifaceImplUnion[iname], itn)
	}

	actions := sortedKeys(ont.ActionTypes)
	for _, name := range actions {
		at := ont.ActionTypes[name]
		an := typeName(strings.ToUpper(name[:1]) + name[1:])
		if prev, dup := seen[an+"Params"]; dup {
			return nil, fmt.Errorf("action types %q and %q map to the same TypeScript name %q", prev, name, an+"Params")
		}
		seen[an+"Params"] = name
		lines := []string{at.DisplayName, at.Description}
		for _, c := range at.SubmissionCriteria {
			if c.Message != "" {
				lines = append(lines, "Precondition: "+c.Message)
			}
		}
		if dep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); dep != "" {
			lines = append(lines, "@deprecated "+dep)
		}
		doc(&b, "", lines...)
		fmt.Fprintf(&b, "export interface %sParams {\n", an)
		for _, pn := range at.ParamOrder {
			p := at.Parameters[pn]
			opt := "?"
			if p.Required && p.Default == nil {
				opt = ""
			}
			var t string
			switch p.Type.Kind {
			case spec.KindObjectRef:
				if p.Type.Interface != "" {
					u := ifaceImplUnion[p.Type.Interface]
					if u == "" {
						u = "string"
					}
					t = "ObjectRef<" + u + ">"
					doc(&b, "  ", "Object reference implementing @"+p.Type.Interface+".")
				} else {
					t = "PK"
					doc(&b, "  ", "Primary key of a "+p.Type.ObjectType+".")
				}
			case spec.KindObjectRefList:
				if p.Type.Interface != "" {
					u := ifaceImplUnion[p.Type.Interface]
					if u == "" {
						u = "string"
					}
					t = "Array<ObjectRef<" + u + ">>"
					doc(&b, "  ", "Object references implementing @"+p.Type.Interface+".")
				} else {
					t = "PK[]"
					doc(&b, "  ", "Primary keys of "+p.Type.ObjectType+" objects.")
				}
			case spec.KindObjectSet:
				t = "ObjectSetDef | ObjectSetExpr<any, any>"
				if p.Type.Interface != "" {
					doc(&b, "  ", "Composable ObjectSet targeting interface @"+p.Type.Interface+".")
				} else {
					doc(&b, "  ", "Composable ObjectSet targeting "+p.Type.ObjectType+".")
				}
			default:
				t = tsTypeWithFields(ont, p.Type.ToTypeRef(), p.Constraints, p.ValueType, p.Fields, p.FieldOrder, true)
			}
			fmt.Fprintf(&b, "  %s%s: %s;\n", key(pn), opt, t)
		}
		b.WriteString("}\n\n")
	}

	functions := sortedKeys(ont.FunctionTypes)
	fnTypeOf := map[string]string{}
	for _, fname := range functions {
		ft := ont.FunctionTypes[fname]
		fn := typeName("Fn_" + strings.ToUpper(fname[:1]) + fname[1:])
		if prev, dup := seen[fn+"Params"]; dup {
			return nil, fmt.Errorf("function types %q and %q map to the same TypeScript name %q", prev, fname, fn+"Params")
		}
		seen[fn+"Params"] = fname
		fnTypeOf[fname] = fn
		fnDocs := []string{ft.DisplayName, ft.Description}
		if dep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); dep != "" {
			fnDocs = append(fnDocs, "@deprecated "+dep)
		}
		doc(&b, "", fnDocs...)
		fmt.Fprintf(&b, "export interface %sParams {\n", fn)
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			opt := "?"
			if fp.Required && fp.Default == nil {
				opt = ""
			}
			t := tsFunctionDataType(ont, fp.Type, fp.Constraints, fp.ValueType, fp.Fields, fp.FieldOrder, ifaceImplUnion, true)
			fmt.Fprintf(&b, "  %s%s: %s;\n", key(pn), opt, t)
		}
		b.WriteString("}\n")
		outT := tsFunctionDataType(ont, ft.Output.Type, spec.Constraints{}, "", ft.Output.Fields, ft.Output.FieldOrder, ifaceImplUnion, false)
		fmt.Fprintf(&b, "export type %sOutput = %s;\n\n", fn, outT)
	}

	b.WriteString("export interface OntologyClient {\n  readonly objects: {\n")
	for _, name := range types {
		tn := typeNameOf[name]
		ot := ont.ObjectTypes[name]
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			doc(&b, "    ", "@deprecated "+dep)
		}
		fmt.Fprintf(&b, "    readonly %s: ObjectSet<%s, %sProperties, %sLink, %sWhere, %sOrderField>;\n", key(name), quote(name), tn, tn, tn, tn)
	}
	b.WriteString("  };\n  readonly interfaces: {\n")
	for _, iname := range ifaces {
		itn := ifaceTypeOf[iname]
		it := ont.InterfaceTypes[iname]
		if dep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); dep != "" {
			doc(&b, "    ", "@deprecated "+dep)
		}
		fmt.Fprintf(&b, "    readonly %s: InterfaceSet<%sProperties, %sWhere, %s>;\n", key(iname), itn, itn, ifaceImplUnion[iname])
	}
	b.WriteString("  };\n  readonly objectSets: ObjectSetClient;\n  readonly savedObjectSets: SavedObjectSetsClient;\n  readonly timeseries: TimeSeriesClient;\n  readonly scenarios: ScenarioClient;\n  readonly approvals: ApprovalClient;\n  readonly attachments: AttachmentClient;\n  readonly actionRuns: ActionRunsClient;\n  readonly actionJobs: ActionJobsClient;\n  readonly cipher: CipherClient;\n  readonly scheduledActions: ScheduledActionsClient;\n  readonly security: SecurityClient;\n  readonly process: ProcessClient;\n  readonly entityResolution: EntityResolutionClient;\n  readonly graph: GraphClient;\n  readonly reports: ReportsClient;\n  readonly eventSubscriptions: EventSubscriptionsClient;\n")
	if withMedia {
		b.WriteString("  readonly mediaSets: MediaSetsClient;\n  readonly media: MediaSetsClient;\n")
	}
	if len(agents) > 0 {
		b.WriteString("  readonly agents: {\n")
		for _, agName := range agents {
			ag := ont.AgentTypes[agName]
			if ag != nil && (ag.DisplayName != "" || ag.Description != "") {
				doc(&b, "    ", ag.DisplayName, ag.Description)
			}
			fmt.Fprintf(&b, "    readonly %s: TypedAgentClient;\n", key(agName))
		}
		b.WriteString("  };\n")
	}
	b.WriteString("  readonly functions: {\n")
	for _, fname := range functions {
		fn := fnTypeOf[fname]
		ft := ont.FunctionTypes[fname]
		if dep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); dep != "" {
			doc(&b, "    ", "@deprecated "+dep)
		}
		fmt.Fprintf(&b, "    readonly %s: QueryFunction<%sParams, %sOutput>;\n", key(fname), fn, fn)
	}
	b.WriteString("  };\n  readonly actions: {\n")
	for _, name := range actions {
		an := typeName(strings.ToUpper(name[:1]) + name[1:])
		at := ont.ActionTypes[name]
		if dep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); dep != "" {
			doc(&b, "    ", "@deprecated "+dep)
		}
		fmt.Fprintf(&b, "    readonly %s: Action<%sParams>;\n", key(name), an)
	}
	b.WriteString("  };\n  /** Executes a heterogeneous cross-action batch (POST /actions/applyBatch) with {{$batch.<stepId>}} references and optional atomicity. */\n  applyBatch(requests: HeterogeneousBatchStep[], opts?: BatchApplyOptions): Promise<HeterogeneousBatchResult>;\n  /** Reverts a previously committed action run by RID with optimistic concurrency checks. */\n  undoAction(actionRid: string, opts?: UndoActionOptions): Promise<UndoActionResult>;\n  /** Assembles a deterministic, permission-filtered, token-budgeted subgraph around anchor objects. */\n  objectsContext(req: ContextRequest): Promise<ContextResult>;\n  /** Global cross-type hybrid search across multiple or all search-capable object types. */\n  multiObjectHybridSearch(req: MultiObjectHybridSearchRequest): Promise<SearchResultPage<string, Record<string, unknown>>>;\n  /** Security-trimmed prefix and fuzzy autocomplete across authorized object types or one scoped type. */\n  suggestObjects(req: SuggestObjectsRequest, objectType?: string): Promise<SuggestObjectsResult>;\n  /** Returns a client whose reads, function executions, and action applies run inside Copy-on-Write scenarioId. */\n  withScenario(scenarioId: string): OntologyClient;\n  /** Returns a client whose reads and action applies target global branch (X-Onto-Branch). */\n  withBranch(branch: string): OntologyClient;\n  /** Returns a client whose reads, reports, and action applies carry PBAC purpose header (X-Onto-Purpose). */\n  withPurpose(purpose: string): OntologyClient;\n  /** Returns a client scoped to the specified scenarioId, branch, and/or purpose headers. */\n  withContext(ctx: RequestContext): OntologyClient;\n}\n\n")

	b.WriteString("function buildClient(t: Transport): OntologyClient {\n")
	if withMedia {
		b.WriteString("  const mediaSets = new MediaSetsClient(t);\n")
	}
	b.WriteString("  const actionRuns = new ActionRunsClient(t);\n  return {\n    objects: {\n")
	for _, name := range types {
		tn := typeNameOf[name]
		fmt.Fprintf(&b, "      %s: new ObjectSet<%s, %sProperties, %sLink, %sWhere, %sOrderField>(t, %s),\n", key(name), quote(name), tn, tn, tn, tn, quote(name))
	}
	b.WriteString("    },\n    interfaces: {\n")
	for _, iname := range ifaces {
		itn := ifaceTypeOf[iname]
		fmt.Fprintf(&b, "      %s: new InterfaceSet<%sProperties, %sWhere, %s>(t, %s),\n", key(iname), itn, itn, ifaceImplUnion[iname], quote(iname))
	}
	b.WriteString("    },\n    objectSets: new ObjectSetClient(t),\n    savedObjectSets: new SavedObjectSetsClient(t),\n    timeseries: new TimeSeriesClient(t),\n    scenarios: new ScenarioClient(t),\n    approvals: new ApprovalClient(t),\n    attachments: new AttachmentClient(t),\n    actionRuns,\n    actionJobs: new ActionJobsClient(t),\n    cipher: new CipherClient(t),\n    scheduledActions: new ScheduledActionsClient(t),\n    security: new SecurityClient(t),\n    process: new ProcessClient(t),\n    entityResolution: new EntityResolutionClient(t),\n    graph: new GraphClient(t),\n    reports: new ReportsClient(t),\n    eventSubscriptions: new EventSubscriptionsClient(t),\n")
	if withMedia {
		b.WriteString("    mediaSets,\n    media: mediaSets,\n")
	}
	if len(agents) > 0 {
		b.WriteString("    agents: {\n")
		for _, agName := range agents {
			fmt.Fprintf(&b, "      %s: new TypedAgentClient(t, %s),\n", key(agName), quote(agName))
		}
		b.WriteString("    },\n")
	}
	b.WriteString("    functions: {\n")
	for _, fname := range functions {
		fn := fnTypeOf[fname]
		fmt.Fprintf(&b, "      %s: new QueryFunction<%sParams, %sOutput>(t, %s),\n", key(fname), fn, fn, quote(fname))
	}
	b.WriteString("    },\n    actions: {\n")
	for _, name := range actions {
		an := typeName(strings.ToUpper(name[:1]) + name[1:])
		fmt.Fprintf(&b, "      %s: new Action<%sParams>(t, %s),\n", key(name), an, quote(name))
	}
	b.WriteString("    },\n    applyBatch: (requests: HeterogeneousBatchStep[], opts?: BatchApplyOptions) => t.request(\"action\", \"POST\", \"/actions/applyBatch\", { atomic: opts?.atomic ?? true, requests: requests.map((s) => ({ ...(s.stepId || s.id ? { stepId: s.stepId || s.id } : {}), actionType: s.actionType, parameters: s.parameters, ...(s.returnEdits ? { returnEdits: true } : {}) })) }),\n    undoAction: (actionRid: string, opts?: UndoActionOptions) => actionRuns.undo(actionRid, opts),\n    objectsContext: (req: ContextRequest) => t.request(\"query\", \"POST\", \"/objects/context\", req),\n    multiObjectHybridSearch: (req: MultiObjectHybridSearchRequest) => t.request(\"query\", \"POST\", \"/objects/search/hybrid\", req),\n    suggestObjects: (req: SuggestObjectsRequest, objectType?: string) => t.request(\"query\", \"POST\", objectType ? `/objects/${encodeURIComponent(objectType)}/suggest` : \"/objects/suggest\", req),\n    withScenario: (scenarioId: string) => buildClient(t.withScenario(scenarioId)),\n    withBranch: (branch: string) => buildClient(t.withBranch(branch)),\n    withPurpose: (purpose: string) => buildClient(t.withPurpose(purpose)),\n    withContext: (ctx: RequestContext) => buildClient(t.withContext(ctx)),\n  };\n}\n\n")

	b.WriteString("/** Creates a typed client for this ontology. */\n")
	b.WriteString("export function createClient(options: ClientOptions): OntologyClient {\n")
	b.WriteString("  return buildClient(new Transport(options, ONTOLOGY, DEFAULT_CLIENT_ID));\n}\n")
	return b.Bytes(), nil
}
