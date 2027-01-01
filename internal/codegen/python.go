package codegen

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

//go:embed runtime.py
var runtimePy string

//go:embed runtime_mediasets.py
var runtimeMediaSetsPy string

//go:embed runtime_agents.py
var runtimeAgentsPy string

var rePyIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// pyReserved lists Python keywords and soft keywords, plus names the generated code itself uses.
var pyReserved = func() map[string]bool {
	r := map[string]bool{}
	for _, w := range strings.Fields("False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield match case type _ self from_json to_json") {
		r[w] = true
	}
	return r
}()

// pyName makes a Python identifier for an API name (attribute, field or keyword argument).
func pyName(apiName string, taken map[string]bool) string {
	n := apiName
	if !rePyIdent.MatchString(n) {
		n = regexp.MustCompile(`[^A-Za-z0-9_]`).ReplaceAllString(n, "_")
		if n == "" || (n[0] >= '0' && n[0] <= '9') {
			n = "_" + n
		}
	}
	for pyReserved[n] || taken[n] {
		n += "_"
	}
	return n
}

// pyClassName makes a class name (object types, actions) that cannot clash with the runtime.
func pyClassName(apiName string) string {
	n := regexp.MustCompile(`[^A-Za-z0-9_]`).ReplaceAllString(apiName, "_")
	if n == "" || (n[0] >= '0' && n[0] <= '9') {
		n = "T_" + n
	}
	switch n {
	case "Where", "OrderBy", "Metric", "RangeBucket", "GroupBucket", "Page", "SearchHit", "SearchResultPage", "Transport", "ObjectSet", "InterfaceSet",
		"ObjectSetHandle", "ObjectSetExpr", "ObjectSetsAPI", "SavedObjectSet", "SavedObjectSetsAPI", "GeoPoint", "GeoShape", "MediaReference", "MediaReferenceMetadata",
		"ObjectSnapshot", "ObjectHistoryResult", "TimeSeriesPoint", "TimeSeriesPointsResult",
		"TimeSeriesFormulaRef", "TimeSeriesFormulaStep", "TimeSeriesFormulaPoint", "TimeWindow", "TimeSeriesFormulaSeries", "TimeSeriesFormulaResult",
		"TimeSeriesRollupBucket", "TimeSeriesRollupGroup", "TimeSeriesRollupResult", "TimeSeriesBatchPointsItem", "TimeSeriesBatchPointsResult", "ObjectSuggestion", "SuggestObjectsResult", "TimeSeriesAPI",
		"WatchEvent",
		"ApprovalDecision", "ApprovalRequest", "ApprovalDecisionResult", "ApprovalsAPI",
		"Scenario", "ScenarioActionEntry", "ScenarioDetail", "ScenarioCompareMetricSpec", "ScenarioMetricValue",
		"ScenarioCompareColumn", "ScenarioObjectCell", "ScenarioObjectDiffRow", "CompareScenariosResult",
		"ComposeScenarioSource", "ComposeConflictResolution", "ComposeScenariosResult",
		"ScenarioSweepAxis", "ScenarioSweepObjective", "ScenarioSweepVariant", "ScenarioSweepResult", "ScenariosAPI",
		"Attachment", "AttachmentDownload", "AttachmentsAPI",
		"MediaSet", "MediaDocument", "MediaChunkHit", "MediaSearchResponse", "MediaSetsAPI", "MediaAPI",
		"AgentContentBlock", "AgentSession", "AgentMessage", "AgentFeedback", "AgentSendResult", "AgentSessionDetail", "TypedAgentClient", "Agents",
		"UndoActionResult", "ActionRunsAPI", "ReturnedObject", "ActionJob", "ActionJobsAPI",
		"CipherDecryptResult", "CipherAPI",
		"ScheduledAction", "ScheduledActionsAPI",
		"ObjectWritebackSinkStatus", "ObjectWritebackStatus", "BatchWritebackStatusResult",
		"SecurityExplainLayer", "SecurityExplainProperty", "SecurityExplainAction", "SecurityExplainResult", "SecurityAPI",
		"ProcessFlowNode", "ProcessFlowEdge", "ProcessFlowVariant", "ProcessFlowSummary", "ProcessAnalyzeResponse", "ProcessAPI",
		"DuplicateFieldScore", "DuplicateScanResult", "DuplicateCandidateRecord", "DuplicateCandidateListResult",
		"DismissDuplicateCandidateResult", "MergePreviewField", "DuplicateMergePreviewResult", "EntityResolutionAPI",
		"FunctionResult", "QueryFunction",
		"ContextCitation", "ContextResult",
		"Action", "OntologyObject", "OntologyError", "ActionResult", "AggregateResult", "AggregateGroup", "ObjectRef",
		"LinkEdit", "EditSummary", "CriterionResult", "BatchItem", "ObjectSets", "Interfaces", "Functions", "Actions", "OntologyClient":
		n = "T_" + n
	}
	return n
}

// pyDoc renders a docstring body (no triple quotes inside).
func pyDoc(lines ...string) string {
	var keep []string
	for _, l := range lines {
		l = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(l, `\`, `\\`), `"""`, `\"\"\"`))
		if l != "" {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, " ")
}

func pyLiteral(values []string, numeric bool) string {
	parts := make([]string, len(values))
	for i, v := range values {
		if numeric {
			parts[i] = v
		} else {
			parts[i] = quote(v)
		}
	}
	return "Literal[" + strings.Join(parts, ", ") + "]"
}

// pyType maps a property or parameter type to a Python annotation (without Optional).
func pyType(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, valueType string) string {
	if len(c.Enum) == 0 && valueType != "" {
		if vt := ont.ValueTypes[valueType]; vt != nil {
			c = vt.Constraints
		}
	}
	switch t.Base {
	case spec.TString, spec.TAttachment:
		if len(c.Enum) > 0 {
			return pyLiteral(c.Enum, false)
		}
		return "str"
	case spec.TInteger, spec.TLong:
		if len(c.Enum) > 0 {
			return pyLiteral(c.Enum, true)
		}
		return "int"
	case spec.TDouble:
		return "float"
	case spec.TUUID, spec.TDecimal, spec.TDate, spec.TTimestamp, spec.TTimeSeries:
		return "str"
	case spec.TBoolean:
		return "bool"
	case spec.TGeoPoint:
		return "GeoPoint"
	case spec.TGeoShape:
		return "GeoShape"
	case spec.TMediaReference:
		return "MediaReference"
	case spec.TArray:
		if t.Elem != nil {
			return "List[" + pyType(ont, *t.Elem, spec.Constraints{}, "") + "]"
		}
		return "List[Any]"
	case spec.TVector:
		return "List[float]"
	}
	return "JSONObject"
}

// emitPyStruct emits a TypedDict (and any nested TypedDicts) when fields is non-empty, returning the annotation name.
func emitPyStruct(b *bytes.Buffer, ont *spec.CompiledOntology, typePrefix string,
	fields map[string]*spec.StructField, fieldOrder []string, seen map[string]string) string {

	if len(fields) == 0 {
		return "JSONObject"
	}
	order := fieldOrder
	if len(order) == 0 {
		order = sortedKeys(fields)
	}
	for _, fn := range order {
		if !rePyIdent.MatchString(fn) || pyReserved[fn] {
			return "JSONObject"
		}
	}
	tdName := pyClassName(typePrefix)
	for seen[tdName] != "" || seen["_"+tdName+"Req"] != "" {
		tdName += "_"
	}
	seen[tdName] = typePrefix

	type subEntry struct {
		name, typ string
		required  bool
	}
	var subs []subEntry
	var hasReq, hasOpt bool
	for _, fn := range order {
		sf := fields[fn]
		if sf == nil {
			continue
		}
		var st string
		if sf.Type.Base == spec.TStruct && len(sf.Fields) > 0 {
			st = emitPyStruct(b, ont, tdName+upperFirst(fn), sf.Fields, sf.FieldOrder, seen)
		} else if sf.Type.Base == spec.TArray && sf.Type.Elem != nil && sf.Type.Elem.Base == spec.TStruct && len(sf.Fields) > 0 {
			st = "List[" + emitPyStruct(b, ont, tdName+upperFirst(fn)+"Item", sf.Fields, sf.FieldOrder, seen) + "]"
		} else {
			st = pyType(ont, sf.Type, sf.Constraints, sf.ValueType)
		}
		subs = append(subs, subEntry{name: fn, typ: st, required: sf.Required})
		if sf.Required {
			hasReq = true
		} else {
			hasOpt = true
		}
	}
	if len(subs) == 0 {
		return "JSONObject"
	}
	switch {
	case hasReq && !hasOpt:
		fmt.Fprintf(b, "\n\nclass %s(TypedDict):\n", tdName)
		for _, s := range subs {
			fmt.Fprintf(b, "    %s: %s\n", s.name, s.typ)
		}
	case !hasReq && hasOpt:
		fmt.Fprintf(b, "\n\nclass %s(TypedDict, total=False):\n", tdName)
		for _, s := range subs {
			fmt.Fprintf(b, "    %s: Optional[%s]\n", s.name, s.typ)
		}
	default:
		reqBase := "_" + tdName + "Req"
		seen[reqBase] = typePrefix + "_req"
		fmt.Fprintf(b, "\n\nclass %s(TypedDict):\n", reqBase)
		for _, s := range subs {
			if s.required {
				fmt.Fprintf(b, "    %s: %s\n", s.name, s.typ)
			}
		}
		fmt.Fprintf(b, "\n\nclass %s(%s, total=False):\n", tdName, reqBase)
		for _, s := range subs {
			if !s.required {
				fmt.Fprintf(b, "    %s: Optional[%s]\n", s.name, s.typ)
			}
		}
	}
	return tdName
}

func pyFunctionDataType(b *bytes.Buffer, ont *spec.CompiledOntology, typePrefix string, dt spec.FunctionDataType,
	c spec.Constraints, valueType string, fields map[string]*spec.StructField, fieldOrder []string,
	seen map[string]string, isInput bool) string {

	switch dt.Kind {
	case spec.FKindObjectRef:
		if dt.Interface != "" {
			if isInput {
				return "Union[ObjectRef, JSONObject]"
			}
			return "ObjectRef"
		}
		return "str"
	case spec.FKindObjectRefList:
		if dt.Interface != "" {
			if isInput {
				return "Sequence[Union[ObjectRef, JSONObject]]"
			}
			return "List[ObjectRef]"
		}
		if isInput {
			return "Sequence[str]"
		}
		return "List[str]"
	case spec.FKindObjectSet:
		return "Union[ObjectSetExpr, JSONObject]"
	default:
		if dt.Value.Base == spec.TStruct && len(fields) > 0 {
			return emitPyStruct(b, ont, typePrefix, fields, fieldOrder, seen)
		}
		if dt.Value.Base == spec.TArray && dt.Value.Elem != nil && dt.Value.Elem.Base == spec.TStruct && len(fields) > 0 {
			return "List[" + emitPyStruct(b, ont, typePrefix+"Item", fields, fieldOrder, seen) + "]"
		}
		return pyType(ont, dt.Value, c, valueType)
	}
}

type pyParam struct {
	api, name, typ string
	required       bool
}

// Python renders a single self-contained Python module (standard library only) for the ontology.
func Python(ont *spec.CompiledOntology, opts Options) ([]byte, error) {
	sub, err := resolveSubset(ont, &opts)
	if err != nil {
		return nil, err
	}
	ont = sub
	withMedia := mediaSetsEnabled(opts)
	agents := sortedKeys(ont.AgentTypes)

	var b bytes.Buffer
	b.WriteString("# Code generated by ontoctl sdk generate; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "# Ontology %q version %d, checksum %s.\n", ont.APIName, ont.Version, ont.Checksum)
	if opts.AppID != "" {
		fmt.Fprintf(&b, "# Application %q SDK %s.\n", opts.AppID, opts.SDKVersion)
	}
	if opts.Header != "" {
		fmt.Fprintf(&b, "# %s\n", strings.ReplaceAll(opts.Header, "\n", " "))
	}
	fmt.Fprintf(&b, "\"\"\"Typed client for ontology %s (query-service and action-service).\"\"\"\n", pyDoc(ont.APIName))
	b.WriteString("\nfrom __future__ import annotations\n\n")
	b.WriteString(runtimePy)
	if withMedia {
		b.WriteString("\n\n")
		b.WriteString(runtimeMediaSetsPy)
	}
	if len(agents) > 0 {
		b.WriteString("\n\n")
		b.WriteString(runtimeAgentsPy)
	}

	b.WriteString("\n\n# ---------------------------------------------------------------------------\n")
	b.WriteString("# Ontology types\n")
	b.WriteString("# ---------------------------------------------------------------------------\n\n")
	fmt.Fprintf(&b, "ONTOLOGY = %s\nONTOLOGY_VERSION = %d\nONTOLOGY_CHECKSUM = %s\nDEFAULT_CLIENT_ID = %s\n",
		quote(ont.APIName), ont.Version, quote(ont.Checksum), quote(sdkClientID("python", ont, opts)))
	if opts.SDKVersion != "" {
		fmt.Fprintf(&b, "SDK_VERSION = %s\n", quote(opts.SDKVersion))
	}

	types := sortedKeys(ont.ObjectTypes)
	classOf := map[string]string{}
	seen := map[string]string{}
	for _, name := range types {
		cn := pyClassName(name)
		if prev, dup := seen[cn]; dup {
			return nil, fmt.Errorf("object types %q and %q map to the same Python name %q", prev, name, cn)
		}
		seen[cn] = name
		classOf[name] = cn
	}

	// Properties, field and link literals, object aliases.
	for _, name := range types {
		cn := classOf[name]
		ot := ont.ObjectTypes[name]
		var fields []string
		var literalFields []string
		structTypes := map[string]string{}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base != spec.TVector {
				fields = append(fields, pn)
				literalFields = append(literalFields, pn)
				literalFields = appendFieldNames(literalFields, pn, p.Fields, p.FieldOrder)
				if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
					structTypes[pn] = emitPyStruct(&b, ont, cn+upperFirst(pn), p.Fields, p.FieldOrder, seen)
				} else if p.Type.Base == spec.TArray && p.Type.Elem != nil && p.Type.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					structTypes[pn] = "List[" + emitPyStruct(&b, ont, cn+upperFirst(pn)+"Item", p.Fields, p.FieldOrder, seen) + "]"
				}
			}
		}
		fmt.Fprintf(&b, "\n%sField = %s\n", cn, pyLiteral(literalFields, false))
		linked := linkedFieldsOf(ont, name)
		if len(linked) > 0 {
			lpaths := make([]string, len(linked))
			for i, lf := range linked {
				lpaths[i] = lf.Path
			}
			fmt.Fprintf(&b, "%sLinkedField = %s\n", cn, pyLiteral(lpaths, false))
			fmt.Fprintf(&b, "%sOrderField = Union[%sField, %sLinkedField]\n", cn, cn, cn)
		} else {
			fmt.Fprintf(&b, "%sOrderField = %sField\n", cn, cn)
		}
		navs := ont.NavigationNames(name)
		if len(navs) == 0 {
			navs = []string{"__no_links__"}
		}
		fmt.Fprintf(&b, "%sLink = %s\n\n\n", cn, pyLiteral(navs, false))

		b.WriteString("@dataclass(frozen=True)\n")
		fmt.Fprintf(&b, "class %sProperties:\n", cn)
		otDocParts := []string{ot.DisplayName, "Primary key: " + ot.PrimaryKey + "."}
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			otDocParts = append(otDocParts, "Deprecated: "+dep)
		}
		fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n\n", pyDoc(otDocParts...))
		taken := map[string]bool{}
		type pyField struct{ api, name, typ string }
		var pf []pyField
		for _, pn := range fields {
			p := ot.Properties[pn]
			fname := pyName(pn, taken)
			taken[fname] = true
			typ := structTypes[pn]
			if typ == "" {
				typ = pyType(ont, p.Type, p.Constraints, p.ValueType)
			}
			pf = append(pf, pyField{pn, fname, typ})
			fmt.Fprintf(&b, "    %s: Optional[%s] = None\n", fname, typ)
			var notes []string
			if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
				notes = append(notes, fmt.Sprintf("%s: None when your clearance is lower.", p.Sensitivity))
			}
			if p.Type.Base == spec.TDecimal {
				notes = append(notes, "Exact decimal as a string.")
			}
			if p.Type.Base == spec.TTimestamp {
				notes = append(notes, "RFC 3339 timestamp.")
			}
			if dep := deprecationNote(p.Status, p.DeprecatedReason, p.ReplacedBy, p.SunsetAt); dep != "" {
				notes = append(notes, "Deprecated: "+dep)
			}
			if fname != pn {
				notes = append(notes, "API name: "+pn+".")
			}
			if len(notes) > 0 {
				fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n", pyDoc(notes...))
			}
		}
		b.WriteString("\n    @staticmethod\n")
		fmt.Fprintf(&b, "    def from_json(d: Mapping[str, Any]) -> %sProperties:\n", cn)
		fmt.Fprintf(&b, "        return %sProperties(\n", cn)
		for _, f := range pf {
			fmt.Fprintf(&b, "            %s=cast(Optional[%s], d.get(%s)),\n", f.name, f.typ, quote(f.api))
		}
		b.WriteString("        )\n\n\n")
		fmt.Fprintf(&b, "%s = OntologyObject[%sProperties]\n", cn, cn)
		if sm := ot.StateMachine; sm != nil {
			states := sm.AllStates()
			if len(states) > 0 {
				fmt.Fprintf(&b, "%sState = %s\n", cn, pyLiteral(states, false))
			}
			var termParts []string
			for _, ts := range sm.TerminalStates {
				termParts = append(termParts, quote(ts))
			}
			termTuple := "()"
			if len(termParts) == 1 {
				termTuple = "(" + termParts[0] + ",)"
			} else if len(termParts) > 1 {
				termTuple = "(" + strings.Join(termParts, ", ") + ")"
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
				trParts = append(trParts, fmt.Sprintf("{\"from\": (%s%s), \"to\": %s, \"allowedActions\": (%s%s)}",
					strings.Join(fromParts, ", "), func() string {
						if len(fromParts) == 1 {
							return ","
						}
						return ""
					}(),
					quote(tr.To),
					strings.Join(actParts, ", "), func() string {
						if len(actParts) == 1 {
							return ","
						}
						return ""
					}(),
				))
			}
			trTuple := "()"
			if len(trParts) == 1 {
				trTuple = "(" + trParts[0] + ",)"
			} else if len(trParts) > 1 {
				trTuple = "(" + strings.Join(trParts, ", ") + ")"
			}
			fmt.Fprintf(&b, "%s_STATE_MACHINE: Dict[str, Any] = {\n    \"property\": %s,\n    \"initial\": %s,\n    \"terminalStates\": %s,\n    \"enforceOnSync\": %s,\n    \"transitions\": %s,\n}\n",
				strings.ToUpper(cn), quote(sm.Property), quote(sm.Initial), termTuple, quote(sm.EffectiveEnforceOnSync()), trTuple)
		}
	}

	// Object sets with typed link helpers and compile-time typed link() filters.
	for _, name := range types {
		cn := classOf[name]
		fmt.Fprintf(&b, "\n\nclass %sSet(ObjectSet[%sProperties, %sField, %sLink, %sOrderField]):\n", cn, cn, cn, cn, cn)
		fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n", pyDoc("Object set of "+name+"."))
		taken := map[string]bool{"link": true, "link_path": true, "text_search": true, "semantic_search": true, "hybrid_search": true, "as_expr": true, "get_at": true, "history": true, "timeseries": true, "date_histogram": true, "range_bucket": true, "writeback_status": true, "batch_writeback_status": true}
		type linkPair struct{ nav, target string }
		var validLinks []linkPair
		for _, nav := range ont.NavigationNames(name) {
			n, ok := ont.Navigate(name, nav)
			if !ok {
				continue
			}
			if n.TargetOntology != "" {
				mname := pyName("links_"+nav, taken)
				taken[mname] = true
				ldep := ""
				if n.Link != nil {
					ldep = deprecationNote(n.Link.Status, n.Link.DeprecatedReason, n.Link.ReplacedBy, n.Link.SunsetAt)
				}
				fmt.Fprintf(&b, "\n    def %s(self, pk: str, page_size: Optional[int] = None, *, as_of: Optional[str] = None) -> Page[OntologyObject[Dict[str, Any]]]:\n", mname)
				if ldep != "" {
					fmt.Fprintf(&b, "        \"\"\"%s\"\"\"\n", pyDoc("Federated "+n.TargetOntology+"."+n.Target+" objects linked through "+nav+".", "Deprecated: "+ldep))
					fmt.Fprintf(&b, "        warnings.warn(%s, DeprecationWarning, stacklevel=2)\n", quote(nav+" is deprecated: "+ldep))
				} else {
					fmt.Fprintf(&b, "        \"\"\"%s\"\"\"\n", pyDoc("Federated "+n.TargetOntology+"."+n.Target+" objects linked through "+nav+"."))
				}
				fmt.Fprintf(&b, "        return self._links(pk, %s, lambda raw: dict(raw) if isinstance(raw, dict) else {}, page_size, as_of=as_of)\n", quote(nav))
				continue
			}
			target := classOf[n.Target]
			if target == "" {
				continue
			}
			validLinks = append(validLinks, linkPair{nav: nav, target: target})
			mname := pyName("links_"+nav, taken)
			taken[mname] = true
			ldep := ""
			if n.Link != nil {
				ldep = deprecationNote(n.Link.Status, n.Link.DeprecatedReason, n.Link.ReplacedBy, n.Link.SunsetAt)
			}
			fmt.Fprintf(&b, "\n    def %s(self, pk: str, page_size: Optional[int] = None, *, as_of: Optional[str] = None) -> Page[%s]:\n", mname, target)
			if ldep != "" {
				fmt.Fprintf(&b, "        \"\"\"%s\"\"\"\n", pyDoc(n.Target+" objects linked through "+nav+".", "Deprecated: "+ldep))
				fmt.Fprintf(&b, "        warnings.warn(%s, DeprecationWarning, stacklevel=2)\n", quote(nav+" is deprecated: "+ldep))
			} else {
				fmt.Fprintf(&b, "        \"\"\"%s\"\"\"\n", pyDoc(n.Target+" objects linked through "+nav+"."))
			}
			fmt.Fprintf(&b, "        return self._links(pk, %s, %sProperties.from_json, page_size, as_of=as_of)\n", quote(nav), target)
		}
		switch len(validLinks) {
		case 0:
			b.WriteString("\n    pass\n")
		case 1:
			lp := validLinks[0]
			fmt.Fprintf(&b, "\n    def link(self, nav: Literal[%s], where: Optional[Where[%sField]] = None) -> Where[%sField]:\n",
				quote(lp.nav), lp.target, cn)
			b.WriteString("        \"\"\"Objects with at least one linked object (through nav) matching where.\"\"\"\n")
			b.WriteString("        return self.link_path(nav, where)\n")
		default:
			for _, lp := range validLinks {
				fmt.Fprintf(&b, "\n    @overload\n    def link(self, nav: Literal[%s], where: Optional[Where[%sField]] = None) -> Where[%sField]: ...\n",
					quote(lp.nav), lp.target, cn)
			}
			fmt.Fprintf(&b, "\n    def link(self, nav: %sLink, where: Optional[Where[Any]] = None) -> Where[%sField]:\n", cn, cn)
			b.WriteString("        \"\"\"Objects with at least one linked object (through nav) matching where.\"\"\"\n")
			b.WriteString("        return self.link_path(nav, where)\n")
		}
	}

	// Interface types.
	ifaces := sortedKeys(ont.InterfaceTypes)
	ifaceClassOf := map[string]string{}
	for _, iname := range ifaces {
		it := ont.InterfaceTypes[iname]
		icn := pyClassName(iname)
		if _, dup := seen[icn]; dup {
			icn = pyClassName("Interface_" + iname)
		}
		if prev, dup := seen[icn]; dup {
			return nil, fmt.Errorf("interface types %q and %q map to the same Python name %q", prev, iname, icn)
		}
		seen[icn] = iname
		ifaceClassOf[iname] = icn

		var fields []string
		var literalFields []string
		ifStructTypes := map[string]string{}
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			if p.Type.Base != spec.TVector {
				fields = append(fields, pn)
				literalFields = append(literalFields, pn)
				literalFields = appendFieldNames(literalFields, pn, p.Fields, p.FieldOrder)
				if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
					ifStructTypes[pn] = emitPyStruct(&b, ont, icn+upperFirst(pn), p.Fields, p.FieldOrder, seen)
				} else if p.Type.Base == spec.TArray && p.Type.Elem != nil && p.Type.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					ifStructTypes[pn] = "List[" + emitPyStruct(&b, ont, icn+upperFirst(pn)+"Item", p.Fields, p.FieldOrder, seen) + "]"
				}
			}
		}
		fieldLit := `Literal["__no_fields__"]`
		if len(literalFields) > 0 {
			fieldLit = pyLiteral(literalFields, false)
		}
		fmt.Fprintf(&b, "\n\n%sField = %s\n\n\n", icn, fieldLit)
		b.WriteString("@dataclass(frozen=True)\n")
		fmt.Fprintf(&b, "class %sProperties:\n", icn)
		itDocParts := []string{it.DisplayName, "Interface " + iname + "."}
		if dep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); dep != "" {
			itDocParts = append(itDocParts, "Deprecated: "+dep)
		}
		fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n\n", pyDoc(itDocParts...))
		taken := map[string]bool{}
		type pyField struct{ api, name, typ string }
		var pf []pyField
		for _, pn := range fields {
			p := it.Properties[pn]
			fname := pyName(pn, taken)
			taken[fname] = true
			typ := ifStructTypes[pn]
			if typ == "" {
				typ = pyType(ont, p.Type, p.Constraints, p.ValueType)
			}
			pf = append(pf, pyField{pn, fname, typ})
			fmt.Fprintf(&b, "    %s: Optional[%s] = None\n", fname, typ)
		}
		if len(pf) == 0 {
			b.WriteString("    pass\n")
		}
		b.WriteString("\n    @staticmethod\n")
		fmt.Fprintf(&b, "    def from_json(d: Mapping[str, Any]) -> %sProperties:\n", icn)
		fmt.Fprintf(&b, "        return %sProperties(\n", icn)
		for _, f := range pf {
			fmt.Fprintf(&b, "            %s=cast(Optional[%s], d.get(%s)),\n", f.name, f.typ, quote(f.api))
		}
		b.WriteString("        )\n\n\n")
		fmt.Fprintf(&b, "%s = OntologyObject[%sProperties]\n", icn, icn)
	}

	// Read-only FunctionTypes.
	functions := sortedKeys(ont.FunctionTypes)
	fnClassOf := map[string]string{}
	for _, fname := range functions {
		ft := ont.FunctionTypes[fname]
		fcn := pyClassName("Fn_" + strings.ToUpper(fname[:1]) + fname[1:])
		if prev, dup := seen[fcn+"Function"]; dup {
			return nil, fmt.Errorf("function types %q and %q map to the same Python name %q", prev, fname, fcn)
		}
		seen[fcn+"Function"] = fname
		fnClassOf[fname] = fcn

		taken := map[string]bool{"ontology_version": true, "provider_mode": true}
		var params []pyParam
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			typ := pyFunctionDataType(&b, ont, fcn+upperFirst(pn), fp.Type, fp.Constraints, fp.ValueType, fp.Fields, fp.FieldOrder, seen, true)
			pname := pyName(pn, taken)
			taken[pname] = true
			params = append(params, pyParam{api: pn, name: pname, typ: typ, required: fp.Required && fp.Default == nil})
		}
		sort.SliceStable(params, func(i, j int) bool { return params[i].required && !params[j].required })
		outTyp := pyFunctionDataType(&b, ont, fcn+"Output", ft.Output.Type, spec.Constraints{}, "", ft.Output.Fields, ft.Output.FieldOrder, seen, false)

		sigParts := []string{"self", "*"}
		for _, p := range params {
			if p.required {
				sigParts = append(sigParts, p.name+": "+p.typ)
			}
		}
		for _, p := range params {
			if !p.required {
				sigParts = append(sigParts, p.name+": Optional["+p.typ+"] = None")
			}
		}
		sigParts = append(sigParts, "ontology_version: Optional[int] = None", "provider_mode: Optional[str] = None")

		fdocParts := []string{ft.DisplayName + ".", ft.Description}
		if dep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); dep != "" {
			fdocParts = append(fdocParts, "Deprecated: "+dep)
		}
		fdoc := pyDoc(fdocParts...)
		if fdoc == "" {
			fdoc = "Read-only FunctionType " + fname + "."
		}
		fmt.Fprintf(&b, "\n\nclass %sFunction(QueryFunction):\n", fcn)
		fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n", fdoc)
		fmt.Fprintf(&b, "\n    def execute(%s) -> FunctionResult[%s]:\n", strings.Join(sigParts, ", "), outTyp)
		if len(params) == 0 {
			b.WriteString("        params: JSONObject = {}\n")
		} else {
			b.WriteString("        params = _drop_none({\n")
			for _, p := range params {
				fmt.Fprintf(&b, "            %s: %s,\n", quote(p.api), p.name)
			}
			b.WriteString("        })\n")
		}
		switch {
		case ft.Output.Type.Kind == spec.FKindObjectRef && ft.Output.Type.Interface != "":
			b.WriteString("        return self._execute(params, _ref, ontology_version, provider_mode)\n")
		case ft.Output.Type.Kind == spec.FKindObjectRefList && ft.Output.Type.Interface != "":
			b.WriteString("        return self._execute(params, lambda v: [_ref(x) for x in _list(v)], ontology_version, provider_mode)\n")
		default:
			fmt.Fprintf(&b, "        return self._execute(params, lambda v: cast(%s, v), ontology_version, provider_mode)\n", outTyp)
		}
	}

	// Actions.
	actions := sortedKeys(ont.ActionTypes)
	actionClass := map[string]string{}
	for _, name := range actions {
		at := ont.ActionTypes[name]
		an := pyClassName(strings.ToUpper(name[:1]) + name[1:])
		if prev, dup := seen[an+"Params"]; dup {
			return nil, fmt.Errorf("action types %q and %q map to the same Python name %q", prev, name, an)
		}
		seen[an+"Params"] = name
		actionClass[name] = an

		taken := map[string]bool{"ontology_version": true, "idempotency_key": true, "scheduled_at": true, "return_edits": true, "params": true, "items": true}
		var params []pyParam
		objectSetParam := map[string]bool{}
		for _, pn := range at.ParamOrder {
			p := at.Parameters[pn]
			var typ string
			switch p.Type.Kind {
			case spec.KindObjectRef:
				if p.Type.Interface != "" {
					typ = "Union[ObjectRef, JSONObject]"
				} else {
					typ = "str"
				}
			case spec.KindObjectRefList:
				if p.Type.Interface != "" {
					typ = "Sequence[Union[ObjectRef, JSONObject]]"
				} else {
					typ = "Sequence[str]"
				}
			case spec.KindObjectSet:
				typ = "Union[ObjectSetExpr, JSONObject]"
			default:
				tr := p.Type.ToTypeRef()
				if tr.Base == spec.TStruct && len(p.Fields) > 0 {
					typ = emitPyStruct(&b, ont, an+upperFirst(pn), p.Fields, p.FieldOrder, seen)
				} else if tr.Base == spec.TArray && tr.Elem != nil && tr.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					typ = "Sequence[" + emitPyStruct(&b, ont, an+upperFirst(pn)+"Item", p.Fields, p.FieldOrder, seen) + "]"
				} else {
					typ = pyType(ont, tr, p.Constraints, p.ValueType)
				}
			}
			pname := pyName(pn, taken)
			taken[pname] = true
			if p.Type.Kind == spec.KindObjectSet {
				objectSetParam[pname] = true
			}
			params = append(params, pyParam{api: pn, name: pname, typ: typ, required: p.Required && p.Default == nil})
		}
		// Required parameters first: Python needs them before the ones with defaults.
		sort.SliceStable(params, func(i, j int) bool { return params[i].required && !params[j].required })

		lines := []string{at.DisplayName + ".", at.Description}
		for _, c := range at.SubmissionCriteria {
			if c.Message != "" {
				lines = append(lines, "Precondition: "+c.Message+".")
			}
		}
		if dep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); dep != "" {
			lines = append(lines, "Deprecated: "+dep)
		}
		doc := pyDoc(lines...)
		if doc == "" {
			doc = "Parameters of " + name + "."
		}

		fmt.Fprintf(&b, "\n\n@dataclass(frozen=True)\nclass %sParams:\n", an)
		fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n\n", doc)
		for _, p := range params {
			if p.required {
				fmt.Fprintf(&b, "    %s: %s\n", p.name, p.typ)
			} else {
				fmt.Fprintf(&b, "    %s: Optional[%s] = None\n", p.name, p.typ)
			}
		}
		if len(params) == 0 {
			b.WriteString("    pass\n")
		}
		b.WriteString("\n    def to_json(self) -> JSONObject:\n")
		if len(params) == 0 {
			b.WriteString("        return {}\n")
		} else {
			b.WriteString("        return _drop_none({\n")
			for _, p := range params {
				if objectSetParam[p.name] {
					fmt.Fprintf(&b, "            %s: self.%s.to_json() if isinstance(self.%s, ObjectSetExpr) else self.%s,\n", quote(p.api), p.name, p.name, p.name)
				} else {
					fmt.Fprintf(&b, "            %s: self.%s,\n", quote(p.api), p.name)
				}
			}
			b.WriteString("        })\n")
		}

		sig := func(extra ...string) string {
			parts := []string{"self", "*"}
			for _, p := range params {
				if p.required {
					parts = append(parts, p.name+": "+p.typ)
				}
			}
			for _, p := range params {
				if !p.required {
					parts = append(parts, p.name+": Optional["+p.typ+"] = None")
				}
			}
			parts = append(parts, extra...) // always non-empty, so the bare "*" is valid
			return strings.Join(parts, ", ")
		}
		build := func() string {
			args := make([]string, len(params))
			for i, p := range params {
				args[i] = p.name + "=" + p.name
			}
			return an + "Params(" + strings.Join(args, ", ") + ")"
		}
		fmt.Fprintf(&b, "\n\nclass %sAction(Action):\n", an)
		fmt.Fprintf(&b, "    \"\"\"%s\"\"\"\n", doc)
		fmt.Fprintf(&b, "\n    def validate(%s) -> ActionResult:\n", sig("ontology_version: Optional[int] = None"))
		b.WriteString("        \"\"\"Checks parameters, permissions and preconditions without writing anything.\"\"\"\n")
		fmt.Fprintf(&b, "        return self._call(\"validate\", %s.to_json(), ontology_version, None)\n", build())
		fmt.Fprintf(&b, "\n    def apply(%s) -> ActionResult:\n", sig("idempotency_key: Optional[str] = None", "ontology_version: Optional[int] = None", "return_edits: bool = False"))
		b.WriteString("        \"\"\"Runs the action; raises OntologyError on rejection (422 criteria, 403 permission, 409 conflict).\"\"\"\n")
		fmt.Fprintf(&b, "        return self._call(\"apply\", %s.to_json(), ontology_version, idempotency_key, return_edits=return_edits)\n", build())
		fmt.Fprintf(&b, "\n    def apply_with_edits(%s) -> ActionResult:\n", sig("idempotency_key: Optional[str] = None", "ontology_version: Optional[int] = None"))
		b.WriteString("        \"\"\"Runs the action with return_edits=True to receive security-trimmed object edits inline.\"\"\"\n")
		fmt.Fprintf(&b, "        return self._call(\"apply\", %s.to_json(), ontology_version, idempotency_key, return_edits=True)\n", build())
		fmt.Fprintf(&b, "\n    def schedule(%s) -> ActionResult:\n", sig("scheduled_at: str", "idempotency_key: Optional[str] = None", "ontology_version: Optional[int] = None"))
		b.WriteString("        \"\"\"Schedules the action for deferred execution at an RFC 3339 timestamp.\"\"\"\n")
		fmt.Fprintf(&b, "        return self._call(\"apply\", %s.to_json(), ontology_version, idempotency_key, scheduled_at=scheduled_at)\n", build())
		fmt.Fprintf(&b, "\n    def apply_batch(self, items: Sequence[%sParams], *, atomic: bool = False) -> List[BatchItem]:\n", an)
		b.WriteString("        \"\"\"Runs the action for each parameter set; set atomic=True for a single all-or-nothing transaction.\"\"\"\n")
		b.WriteString("        return self._batch([p.to_json() for p in items], atomic=atomic)\n")
		fmt.Fprintf(&b, "\n    def submit_job(self, items: Sequence[%sParams]) -> ActionJob:\n", an)
		b.WriteString("        \"\"\"Submits an asynchronous bulk action job (/actionJobs) for up to 10,000 parameter sets.\"\"\"\n")
		b.WriteString("        return self._submit_job([p.to_json() for p in items])\n")
	}

	// Client.
	b.WriteString("\n\nclass ObjectSets:\n    \"\"\"Object sets by object type.\"\"\"\n\n    def __init__(self, t: Transport) -> None:\n")
	taken := map[string]bool{}
	type depPyObj struct {
		attr, cn, name, msg string
	}
	var depObjs []depPyObj
	for _, name := range types {
		cn := classOf[name]
		ot := ont.ObjectTypes[name]
		attr := pyName(name, taken)
		taken[attr] = true
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "        self._%s = %sSet(t, %s, %sProperties.from_json)\n", attr, cn, quote(name), cn)
			depObjs = append(depObjs, depPyObj{attr: attr, cn: cn, name: name, msg: dep})
		} else {
			fmt.Fprintf(&b, "        self.%s = %sSet(t, %s, %sProperties.from_json)\n", attr, cn, quote(name), cn)
		}
	}
	if len(types) == 0 {
		b.WriteString("        pass\n")
	}
	for _, d := range depObjs {
		fmt.Fprintf(&b, "\n    @property\n    def %s(self) -> %sSet:\n        \"\"\"Deprecated: %s\"\"\"\n        warnings.warn(%s, DeprecationWarning, stacklevel=2)\n        return self._%s\n",
			d.attr, d.cn, pyDoc(d.msg), quote(d.name+" is deprecated: "+d.msg), d.attr)
	}
	b.WriteString("\n\nclass Interfaces:\n    \"\"\"Interface sets by interface type.\"\"\"\n\n    def __init__(self, t: Transport) -> None:\n")
	taken = map[string]bool{}
	var depIfaces []depPyObj
	for _, iname := range ifaces {
		icn := ifaceClassOf[iname]
		it := ont.InterfaceTypes[iname]
		attr := pyName(iname, taken)
		taken[attr] = true
		if dep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "        self._%s: InterfaceSet[%sProperties, %sField] = InterfaceSet(t, %s, %sProperties.from_json)\n",
				attr, icn, icn, quote(iname), icn)
			depIfaces = append(depIfaces, depPyObj{attr: attr, cn: fmt.Sprintf("InterfaceSet[%sProperties, %sField]", icn, icn), name: iname, msg: dep})
		} else {
			fmt.Fprintf(&b, "        self.%s: InterfaceSet[%sProperties, %sField] = InterfaceSet(t, %s, %sProperties.from_json)\n",
				attr, icn, icn, quote(iname), icn)
		}
	}
	if len(ifaces) == 0 {
		b.WriteString("        pass\n")
	}
	for _, d := range depIfaces {
		fmt.Fprintf(&b, "\n    @property\n    def %s(self) -> %s:\n        \"\"\"Deprecated: %s\"\"\"\n        warnings.warn(%s, DeprecationWarning, stacklevel=2)\n        return self._%s\n",
			d.attr, d.cn, pyDoc(d.msg), quote(d.name+" is deprecated: "+d.msg), d.attr)
	}

	b.WriteString("\n\nclass Functions:\n    \"\"\"Read-only FunctionTypes by apiName.\"\"\"\n\n    def __init__(self, t: Transport) -> None:\n")
	taken = map[string]bool{}
	var depFns []depPyObj
	for _, fname := range functions {
		ft := ont.FunctionTypes[fname]
		attr := pyName(fname, taken)
		taken[attr] = true
		if dep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "        self._%s = %sFunction(t, %s)\n", attr, fnClassOf[fname], quote(fname))
			depFns = append(depFns, depPyObj{attr: attr, cn: fnClassOf[fname] + "Function", name: fname, msg: dep})
		} else {
			fmt.Fprintf(&b, "        self.%s = %sFunction(t, %s)\n", attr, fnClassOf[fname], quote(fname))
		}
	}
	if len(functions) == 0 {
		b.WriteString("        pass\n")
	}
	for _, d := range depFns {
		fmt.Fprintf(&b, "\n    @property\n    def %s(self) -> %s:\n        \"\"\"Deprecated: %s\"\"\"\n        warnings.warn(%s, DeprecationWarning, stacklevel=2)\n        return self._%s\n",
			d.attr, d.cn, pyDoc(d.msg), quote(d.name+" is deprecated: "+d.msg), d.attr)
	}

	b.WriteString("\n\nclass Actions:\n    \"\"\"Actions by action type.\"\"\"\n\n    def __init__(self, t: Transport) -> None:\n")
	taken = map[string]bool{}
	var depActs []depPyObj
	for _, name := range actions {
		at := ont.ActionTypes[name]
		attr := pyName(name, taken)
		taken[attr] = true
		if dep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "        self._%s = %sAction(t, %s)\n", attr, actionClass[name], quote(name))
			depActs = append(depActs, depPyObj{attr: attr, cn: actionClass[name] + "Action", name: name, msg: dep})
		} else {
			fmt.Fprintf(&b, "        self.%s = %sAction(t, %s)\n", attr, actionClass[name], quote(name))
		}
	}
	if len(actions) == 0 {
		b.WriteString("        pass\n")
	}
	for _, d := range depActs {
		fmt.Fprintf(&b, "\n    @property\n    def %s(self) -> %s:\n        \"\"\"Deprecated: %s\"\"\"\n        warnings.warn(%s, DeprecationWarning, stacklevel=2)\n        return self._%s\n",
			d.attr, d.cn, pyDoc(d.msg), quote(d.name+" is deprecated: "+d.msg), d.attr)
	}
	if len(agents) > 0 {
		b.WriteString("\n\nclass Agents:\n    \"\"\"Governed AI AgentTypes by apiName.\"\"\"\n\n    def __init__(self, t: Transport) -> None:\n")
		taken = map[string]bool{}
		for _, agName := range agents {
			attr := pyName(agName, taken)
			taken[attr] = true
			fmt.Fprintf(&b, "        self.%s = TypedAgentClient(t, %s)\n", attr, quote(agName))
		}
	}
	b.WriteString(`

class OntologyClient:
    """Typed client: objects.<ObjectType>, interfaces.<InterfaceType>, object_sets, saved_object_sets, timeseries, scenarios, attachments, functions.<fn> and actions.<actionType>."""

    def __init__(self, t: Transport) -> None:
        self.transport = t
        self.objects = ObjectSets(t)
        self.interfaces = Interfaces(t)
        self.object_sets = ObjectSetsAPI(t)
        self.saved_object_sets = SavedObjectSetsAPI(t)
        self.timeseries = TimeSeriesAPI(t)
        self.scenarios = ScenariosAPI(t)
        self.approvals = ApprovalsAPI(t)
        self.attachments = AttachmentsAPI(t)
        self.action_runs = ActionRunsAPI(t)
        self.action_jobs = ActionJobsAPI(t)
        self.cipher = CipherAPI(t)
        self.scheduled_actions = ScheduledActionsAPI(t)
        self.security = SecurityAPI(t)
        self.process = ProcessAPI(t)
        self.entity_resolution = EntityResolutionAPI(t)
        self.graph = GraphAPI(t)
        self.reports = ReportsAPI(t)
        self.event_subscriptions = EventSubscriptionsAPI(t)
`)
	if withMedia {
		b.WriteString("        self.media_sets = MediaSetsAPI(t)\n        self.media = self.media_sets\n")
	}
	if len(agents) > 0 {
		b.WriteString("        self.agents = Agents(t)\n")
	}
	b.WriteString(`        self.functions = Functions(t)
        self.actions = Actions(t)

    def apply_batch(self, requests: Sequence[Mapping[str, Any]], *, atomic: bool = True) -> JSONObject:
        """Executes a heterogeneous cross-action batch (POST /actions/applyBatch) supporting {{$batch.<stepId>}}."""
        wire_reqs: List[JSONObject] = []
        for raw_step in requests:
            item: JSONObject = {
                "actionType": raw_step["actionType"],
                "parameters": raw_step.get("parameters", {}),
            }
            sid = raw_step.get("stepId") or raw_step.get("id")
            if sid:
                item["stepId"] = sid
            if raw_step.get("returnEdits"):
                item["returnEdits"] = True
            wire_reqs.append(item)
        return self.transport.request("action", "POST", "/actions/applyBatch", {
            "atomic": atomic,
            "requests": wire_reqs,
        })

    def undo_action(self, action_rid: str, *, reason: Optional[str] = None, force: bool = False,
                    skip_writeback: bool = False) -> UndoActionResult:
        """Reverts a previously committed action run by RID with optimistic concurrency checks."""
        return self.action_runs.undo(action_rid, reason=reason, force=force, skip_writeback=skip_writeback)

    def objects_context(self, seeds: Sequence[Union[ObjectRef, JSONObject]], *, max_hops: Optional[int] = None,
                        max_tokens: Optional[int] = None, max_objects: Optional[int] = None,
                        include_logs: Optional[bool] = None, include_attachments: Optional[bool] = None,
                        ontology_version: Optional[int] = None) -> ContextResult:
        """Assembles a deterministic, permission-filtered, token-budgeted subgraph around anchor objects."""
        return _objects_context(
            self.transport,
            seeds,
            max_hops=max_hops,
            max_tokens=max_tokens,
            max_objects=max_objects,
            include_logs=include_logs,
            include_attachments=include_attachments,
            ontology_version=ontology_version,
        )

    def multi_object_hybrid_search(
        self,
        query: str,
        *,
        object_types: Sequence[str] = (),
        mode: Optional[str] = None,
        where: Optional[Where[Any]] = None,
        page_size: Optional[int] = None,
        page_token: Optional[str] = None,
        k: Optional[int] = None,
        text_weight: Optional[float] = None,
        vector_weight: Optional[float] = None,
        facets: Sequence[JSONObject] = (),
        rerank: Optional[bool] = None,
        rerank_top_n: Optional[int] = None,
        highlight: Optional[bool] = None,
        ontology_version: Optional[int] = None,
    ) -> SearchResultPage[JSONObject]:
        """Global cross-type hybrid search across multiple or all search-capable object types."""
        body: JSONObject = {"query": query}
        if object_types:
            body["objectTypes"] = list(object_types)
        if mode:
            body["mode"] = mode
        if where is not None:
            body["where"] = where.to_json()
        if page_size is not None:
            body["pageSize"] = page_size
        if page_token:
            body["pageToken"] = page_token
        if k is not None:
            body["k"] = k
        if text_weight is not None:
            body["textWeight"] = text_weight
        if vector_weight is not None:
            body["vectorWeight"] = vector_weight
        if facets:
            body["facets"] = list(facets)
        if rerank is not None:
            body["rerank"] = rerank
        if rerank_top_n is not None:
            body["rerankTopN"] = rerank_top_n
        if highlight is not None:
            body["highlight"] = highlight
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        return _search_page(self.transport.request("query", "POST", "/objects/search/hybrid", body), _dict)

    def suggest_objects(
        self,
        prefix: str,
        *,
        object_type: Optional[str] = None,
        object_types: Optional[Sequence[str]] = None,
        interface_type: Optional[str] = None,
        where: Optional[JSONObject] = None,
        fuzzy: Optional[bool] = None,
        limit: Optional[int] = None,
        ontology_version: Optional[int] = None,
    ) -> SuggestObjectsResult:
        """Security-trimmed prefix and fuzzy autocomplete across authorized object types."""
        body: JSONObject = {"prefix": prefix}
        if object_types is not None:
            body["objectTypes"] = list(object_types)
        if interface_type:
            body["interfaceType"] = interface_type
        if where is not None:
            body["where"] = dict(where)
        if fuzzy is not None:
            body["fuzzy"] = fuzzy
        if limit is not None:
            body["limit"] = limit
        if ontology_version is not None:
            body["ontologyVersion"] = ontology_version
        path = f"/objects/{urllib.parse.quote(object_type, safe='')}/suggest" if object_type else "/objects/suggest"
        d = self.transport.request("query", "POST", path, body)
        suggestions: List[ObjectSuggestion] = []
        for raw in (_dict(x) for x in _list(d.get("suggestions"))):
            suggestions.append(ObjectSuggestion(
                object_type=str(raw.get("objectType", "")),
                pk=str(raw.get("pk", "")),
                rid=str(raw.get("rid", "")),
                title=str(raw.get("title", "")),
                score=_float(raw.get("score")),
                subtitle=_str(raw.get("subtitle")),
                matched_field=_str(raw.get("matchedField")),
                markings=tuple(str(m) for m in _list(raw.get("markings"))),
            ))
        return SuggestObjectsResult(
            ontology_version=_int(d.get("ontologyVersion")),
            suggestions=suggestions,
        )

    def with_scenario(self, scenario_id: str) -> OntologyClient:
        """Returns a client whose reads, function executions, and action applies run inside Copy-on-Write scenario_id."""
        return OntologyClient(self.transport.with_scenario(scenario_id))

    def with_branch(self, branch: str) -> OntologyClient:
        """Returns a client whose reads and action applies target global branch (X-Onto-Branch)."""
        return OntologyClient(self.transport.with_branch(branch))

    def with_purpose(self, purpose: str) -> OntologyClient:
        """Returns a client whose reads, reports, and action applies carry PBAC purpose header (X-Onto-Purpose)."""
        return OntologyClient(self.transport.with_purpose(purpose))

    def with_context(self, *, scenario_id: Optional[str] = None, branch: Optional[str] = None,
                     purpose: Optional[str] = None) -> OntologyClient:
        """Returns a client scoped to the given scenario_id, branch, and/or purpose headers."""
        return OntologyClient(self.transport.with_context(scenario_id=scenario_id, branch=branch, purpose=purpose))


def create_client(query_url: str, action_url: Optional[str] = None, token: Optional[Callable[[], str]] = None,
                  headers: Optional[Mapping[str, str]] = None, timeout: float = 30.0,
                  scenario_id: Optional[str] = None, branch: Optional[str] = None,
                  agent_url: Optional[str] = None, client_id: Optional[str] = None,
                  purpose: Optional[str] = None, token_file: Optional[str] = None) -> OntologyClient:
    """Creates a client. token returns a bearer token per request (or token_file hot-reloads an auto-rotated JWT file);
    headers are added to every request (e.g. {"X-Actor": "alice"} for a development backend); client_id overrides X-Onto-Client."""
    return OntologyClient(Transport(ONTOLOGY, query_url, action_url, token, headers, timeout, scenario_id, branch, agent_url, client_id or DEFAULT_CLIENT_ID, purpose, token_file))
`)
	return b.Bytes(), nil
}
