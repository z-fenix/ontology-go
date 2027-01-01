package codegen

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

//go:embed runtime_java.txt
var runtimeJava string

//go:embed runtime_mediasets_java.txt
var runtimeMediaSetsJava string

//go:embed runtime_agents_java.txt
var runtimeAgentsJava string

var reJavaIdent = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// javaReserved lists Java keywords and literals, plus member names that a record component or enum
// constant must not take (they clash with java.lang.Object, Enum or the generated members).
var javaReserved = func() map[string]bool {
	r := map[string]bool{}
	for _, w := range strings.Fields("abstract assert boolean break byte case catch char class const continue default do double else enum extends final finally float for goto if implements import instanceof int interface long native new package private protected public return short static strictfp super switch synchronized this throw throws transient try void volatile while true false null var yield record sealed permits _ " +
		"hashCode toString equals getClass notify notifyAll wait clone finalize fromJson toJson apiName api$") {
		r[w] = true
	}
	return r
}()

func javaName(apiName string, taken map[string]bool) string {
	n := apiName
	if !reJavaIdent.MatchString(n) {
		n = regexp.MustCompile(`[^A-Za-z0-9_$]`).ReplaceAllString(n, "_")
		if n == "" || (n[0] >= '0' && n[0] <= '9') {
			n = "_" + n
		}
	}
	for javaReserved[n] || taken[n] {
		n += "_"
	}
	return n
}

// javaClassName makes a nested type name that cannot clash with the runtime types.
func javaClassName(apiName string) string {
	n := regexp.MustCompile(`[^A-Za-z0-9_$]`).ReplaceAllString(apiName, "_")
	if n == "" || (n[0] >= '0' && n[0] <= '9') || javaReserved[n] {
		n = "T_" + n
	}
	switch n {
	case "Name", "Params", "OntologyException", "Json", "Where", "OrderBy", "Metric", "RangeBucket", "GroupBucket", "GeoBoundingBox", "OntologyObject", "Page", "SearchHit",
		"SearchResultPage", "AggregateGroup", "AggregateResult", "ObjectSetHandle", "ObjectSetExpr", "ObjectSetApi",
		"SavedObjectSet", "SavedObjectSetApi",
		"ObjectSnapshot", "ObjectHistoryResult", "TimeSeriesPoint", "TimeSeriesPointsResult",
		"TimeSeriesFormulaRef", "TimeSeriesFormulaStep", "TimeSeriesFormulaPoint", "TimeWindow", "TimeSeriesFormulaSeries", "TimeSeriesFormulaResult",
		"TimeSeriesRollupRequest", "TimeSeriesRollupBucket", "TimeSeriesRollupGroup", "TimeSeriesRollupResult",
		"TimeSeriesBatchItemRequest", "TimeSeriesBatchPointsRequest", "TimeSeriesBatchPointsItem", "TimeSeriesBatchPointsResult",
		"ObjectSuggestion", "SuggestObjectsResult", "TimeSeriesApi",
		"WatchEvent",
		"ApprovalDecision", "ApprovalRequest", "ApprovalDecisionResult", "ApprovalApi",
		"GeoPoint", "GeoShape", "MediaReference", "Scenario", "ScenarioActionEntry", "ScenarioDetail", "ScenarioCompareMetricSpec", "ScenarioMetricValue",
		"ScenarioCompareColumn", "ScenarioObjectCell", "ScenarioObjectDiffRow", "CompareScenariosResult",
		"ComposeScenarioSource", "ComposeConflictResolution", "ComposeScenariosResult",
		"ScenarioSweepAxis", "ScenarioSweepObjective", "ScenarioSweepVariant", "ScenarioSweepResult", "ScenarioApi",
		"Attachment", "AttachmentDownload", "AttachmentApi",
		"MediaSet", "MediaDocument", "MediaChunkHit", "MediaSearchResponse", "MediaSetsApi", "MediaApi",
		"AgentContentBlock", "AgentSession", "AgentMessage", "AgentFeedback", "AgentSendResult", "AgentSessionDetail", "TypedAgentClient", "Agents",
		"UndoActionResult", "ActionRunsApi", "ReturnedObject", "ActionJob", "ActionJobsApi",
		"CipherDecryptResult", "CipherApi",
		"ScheduledAction", "ScheduledActionApi",
		"ObjectWritebackSinkStatus", "ObjectWritebackStatus", "BatchWritebackStatusResult",
		"SecurityExplainRequest", "SecurityExplainLayer", "SecurityExplainProperty", "SecurityExplainAction", "SecurityExplainResult", "SecurityApi",
		"ProcessAnalyzeRequest", "ProcessFlowNode", "ProcessFlowEdge", "ProcessFlowVariant", "ProcessFlowSummary", "ProcessAnalyzeResponse", "ProcessApi",
		"DuplicateFieldScore", "DuplicateScanRequest", "DuplicateScanResult", "DuplicateCandidateListOptions", "DuplicateCandidateRecord", "DuplicateCandidateListResult",
		"DismissDuplicateCandidateRequest", "DismissDuplicateCandidateResult", "DuplicateMergePreviewRequest", "MergePreviewField", "DuplicateMergePreviewResult", "EntityResolutionApi",
		"FunctionResult", "QueryFunction",
		"PropertyProvenance", "ObjectProvenanceResponse",
		"ContextCitation", "ContextResult",
		"CloudEventEnvelope", "EventSubscriptionPullResponse", "EventSubscriptionConsumerCursor", "EventSubscriptionsApi",
		"ObjectRef", "ActionResult", "BatchItem", "ClientOptions",
		"Transport", "Conv", "ObjectSet", "InterfaceSet", "Action", "ObjectSets", "Interfaces", "Functions", "Actions", "Client",
		"Map", "List", "String", "Object", "Optional", "Long", "Double", "Boolean":
		n = "T_" + n
	}
	return n
}

// javaDoc renders a one-line Javadoc body.
func javaDoc(lines ...string) string {
	var keep []string
	for _, l := range lines {
		l = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(l, "*/", "* /"), `\u`, `\\u`))
		if l != "" {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, " ")
}

// javaString renders a Java string literal. Non-ASCII characters are written as UTF-8 (compile
// with -encoding UTF-8). Backslashes are doubled, so no Unicode escape can form by accident; other
// control characters become \u escapes (never a line terminator, which javac would process first).
func javaString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// javaType maps a type to its Java type and the Json accessor that converts a decoded JSON value.
func javaType(t spec.TypeRef) (typ, conv string) {
	switch t.Base {
	case spec.TString, spec.TUUID, spec.TAttachment, spec.TDecimal, spec.TDate, spec.TTimestamp, spec.TTimeSeries:
		return "String", "Json.str"
	case spec.TInteger, spec.TLong:
		return "Long", "Json.lng"
	case spec.TDouble:
		return "Double", "Json.dbl"
	case spec.TBoolean:
		return "Boolean", "Json.bool"
	case spec.TGeoPoint:
		return "GeoPoint", "GeoPoint.fromJson"
	case spec.TGeoShape:
		return "GeoShape", "GeoShape.fromJson"
	case spec.TMediaReference:
		return "MediaReference", "MediaReference.fromJson"
	case spec.TArray:
		if t.Elem != nil {
			switch t.Elem.Base {
			case spec.TString, spec.TUUID, spec.TAttachment, spec.TDecimal, spec.TDate, spec.TTimestamp:
				return "List<String>", "Json.strList"
			case spec.TInteger, spec.TLong:
				return "List<Long>", "Json.lngList"
			case spec.TDouble:
				return "List<Double>", "Json.dblList"
			case spec.TGeoPoint:
				return "List<GeoPoint>", "Json.geoList"
			case spec.TMediaReference:
				return "List<MediaReference>", "Json.mediaRefList"
			}
		}
		return "List<Object>", "Json.anyList"
	case spec.TVector:
		return "List<Double>", "Json.dblList"
	}
	return "Map<String, Object>", "Json.anyObj"
}

func emitJavaStruct(b *bytes.Buffer, typePrefix string, fields map[string]*spec.StructField, fieldOrder []string,
	seen map[string]string) (typ, conv string) {

	if len(fields) == 0 {
		return "Map<String, Object>", "Json.anyObj"
	}
	recName := javaClassName(typePrefix)
	for seen[recName] != "" {
		recName += "_"
	}
	seen[recName] = typePrefix

	order := fieldOrder
	if len(order) == 0 {
		order = sortedKeys(fields)
	}
	type subF struct {
		api, name, typ, conv, listElemConv string
		required                           bool
	}
	taken := map[string]bool{}
	var subs []subF
	for _, fn := range order {
		sf := fields[fn]
		if sf == nil {
			continue
		}
		var st, sc, listElem string
		if sf.Type.Base == spec.TStruct && len(sf.Fields) > 0 {
			st, sc = emitJavaStruct(b, recName+upperFirst(fn), sf.Fields, sf.FieldOrder, seen)
		} else if sf.Type.Base == spec.TArray && sf.Type.Elem != nil && sf.Type.Elem.Base == spec.TStruct && len(sf.Fields) > 0 {
			elemTyp, _ := emitJavaStruct(b, recName+upperFirst(fn)+"Item", sf.Fields, sf.FieldOrder, seen)
			st = "List<" + elemTyp + ">"
			listElem = elemTyp + "::fromJson"
		} else {
			st, sc = javaType(sf.Type)
		}
		jn := javaName(fn, taken)
		taken[jn] = true
		subs = append(subs, subF{api: fn, name: jn, typ: st, conv: sc, listElemConv: listElem, required: sf.Required})
	}
	fmt.Fprintf(b, "\n    /** Typed struct %s. */\n", javaDoc(recName))
	fmt.Fprintf(b, "    public record %s(", recName)
	for i, s := range subs {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%s %s", s.typ, s.name)
	}
	b.WriteString(") implements Params {\n")
	b.WriteString("        @Override\n        public Map<String, Object> toJson() {\n")
	b.WriteString("            Map<String, Object> m = new LinkedHashMap<>();\n")
	for _, s := range subs {
		fmt.Fprintf(b, "            if (%s != null) {\n                m.put(%s, %s);\n            }\n", s.name, javaString(s.api), s.name)
	}
	b.WriteString("            return m;\n        }\n\n")
	fmt.Fprintf(b, "        static %s fromJson(Object raw) {\n", recName)
	b.WriteString("            if (!(raw instanceof Map<?, ?>)) {\n                return null;\n            }\n")
	b.WriteString("            Map<String, Object> m = Json.obj(raw);\n")
	fmt.Fprintf(b, "            return new %s(", recName)
	for i, s := range subs {
		if i > 0 {
			b.WriteString(", ")
		}
		if s.listElemConv != "" {
			fmt.Fprintf(b, "Json.typedList(m.get(%s), %s)", javaString(s.api), s.listElemConv)
		} else {
			fmt.Fprintf(b, "%s(m.get(%s))", s.conv, javaString(s.api))
		}
	}
	b.WriteString(");\n        }\n    }\n")
	return recName, recName + ".fromJson"
}

func javaFunctionDataType(b *bytes.Buffer, typePrefix string, dt spec.FunctionDataType,
	fields map[string]*spec.StructField, fieldOrder []string, seen map[string]string) (typ, methodRef string) {

	switch dt.Kind {
	case spec.FKindObjectRef:
		if dt.Interface != "" {
			return "ObjectRef", "Json::refObj"
		}
		return "String", "Json::str"
	case spec.FKindObjectRefList:
		if dt.Interface != "" {
			return "List<ObjectRef>", "Json::refList"
		}
		return "List<String>", "Json::strList"
	case spec.FKindObjectSet:
		return "ObjectSetExpr", ""
	default:
		if dt.Value.Base == spec.TStruct && len(fields) > 0 {
			rec, _ := emitJavaStruct(b, typePrefix, fields, fieldOrder, seen)
			return rec, rec + "::fromJson"
		}
		if dt.Value.Base == spec.TArray && dt.Value.Elem != nil && dt.Value.Elem.Base == spec.TStruct && len(fields) > 0 {
			rec, _ := emitJavaStruct(b, typePrefix+"Item", fields, fieldOrder, seen)
			return "List<" + rec + ">", "raw -> Json.typedList(raw, " + rec + "::fromJson)"
		}
		t, c := javaType(dt.Value)
		return t, strings.Replace(c, ".", "::", 1)
	}
}

var reJavaPackage = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*)*$`)

// JavaClassName is the default outer class name for an ontology: "mro" -> "MroOntology".
func JavaClassName(ont *spec.CompiledOntology) string {
	n := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(ont.APIName, "")
	if n == "" || (n[0] >= '0' && n[0] <= '9') {
		n = "O" + n
	}
	return strings.ToUpper(n[:1]) + n[1:] + "Ontology"
}

// Java renders a single self-contained Java 17 source file (no dependencies) for the ontology:
// one public class (opts.JavaClass, default JavaClassName) in package opts.JavaPackage
// (default com.acme.ontology.<apiName>). Save it as <JavaClass>.java.
func Java(ont *spec.CompiledOntology, opts Options) ([]byte, error) {
	sub, err := resolveSubset(ont, &opts)
	if err != nil {
		return nil, err
	}
	ont = sub
	withMedia := mediaSetsEnabled(opts)
	agents := sortedKeys(ont.AgentTypes)
	pkg := opts.JavaPackage
	if pkg == "" {
		pkg = "com.acme.ontology." + strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9_]`).ReplaceAllString(ont.APIName, "_"))
	}
	if !reJavaPackage.MatchString(pkg) {
		return nil, fmt.Errorf("invalid Java package %q", pkg)
	}
	cls := opts.JavaClass
	if cls == "" {
		cls = JavaClassName(ont)
	}
	if !reJavaIdent.MatchString(cls) || javaReserved[cls] {
		return nil, fmt.Errorf("invalid Java class name %q", cls)
	}

	var b bytes.Buffer
	b.WriteString("// Code generated by ontoctl sdk generate; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// Ontology %q version %d, checksum %s.\n", ont.APIName, ont.Version, ont.Checksum)
	if opts.AppID != "" {
		fmt.Fprintf(&b, "// Application %q SDK %s.\n", opts.AppID, opts.SDKVersion)
	}
	if opts.Header != "" {
		fmt.Fprintf(&b, "// %s\n", strings.ReplaceAll(opts.Header, "\n", " "))
	}
	fmt.Fprintf(&b, "package %s;\n\n", pkg)
	for _, imp := range []string{
		"java.io.BufferedReader", "java.io.IOException", "java.io.InputStream", "java.io.InputStreamReader",
		"java.net.URI", "java.net.URLEncoder", "java.net.http.HttpClient", "java.net.http.HttpRequest",
		"java.net.http.HttpResponse", "java.nio.charset.StandardCharsets", "java.time.Duration", "java.util.ArrayList",
		"java.util.Collection", "java.util.Iterator", "java.util.LinkedHashMap", "java.util.List", "java.util.Map",
		"java.util.NoSuchElementException", "java.util.Optional", "java.util.function.Consumer",
		"java.util.function.Function", "java.util.function.Supplier",
	} {
		fmt.Fprintf(&b, "import %s;\n", imp)
	}
	fmt.Fprintf(&b, "\n/** Typed client for ontology %s (query-service and action-service). */\n", javaDoc(ont.APIName))
	fmt.Fprintf(&b, "public final class %s {\n", cls)
	fmt.Fprintf(&b, "    private %s() {\n    }\n\n", cls)
	fmt.Fprintf(&b, "    public static final String ONTOLOGY = %s;\n", javaString(ont.APIName))
	fmt.Fprintf(&b, "    public static final long ONTOLOGY_VERSION = %dL;\n", ont.Version)
	if opts.SDKVersion != "" {
		fmt.Fprintf(&b, "    public static final String SDK_VERSION = %s;\n", javaString(opts.SDKVersion))
	}
	fmt.Fprintf(&b, "    public static final String ONTOLOGY_CHECKSUM = %s;\n", javaString(ont.Checksum))
	fmt.Fprintf(&b, "    public static final String DEFAULT_CLIENT_ID = %s;\n\n", javaString(sdkClientID("java", ont, opts)))
	b.WriteString(runtimeJava)
	if withMedia {
		b.WriteString("\n")
		b.WriteString(runtimeMediaSetsJava)
	}
	if len(agents) > 0 {
		b.WriteString("\n")
		b.WriteString(runtimeAgentsJava)
	}
	b.WriteString("\n    // -----------------------------------------------------------------------\n")
	b.WriteString("    // Ontology types\n")
	b.WriteString("    // -----------------------------------------------------------------------\n")

	types := sortedKeys(ont.ObjectTypes)
	classOf := map[string]string{}
	seen := map[string]string{cls: "(outer class)"}
	for _, name := range types {
		cn := javaClassName(name)
		for _, suffix := range []string{"Field", "LinkedField", "OrderField", "Link", "Properties", "Set", "State"} {
			if prev, dup := seen[cn+suffix]; dup {
				return nil, fmt.Errorf("object types %q and %q map to the same Java name %q", prev, name, cn+suffix)
			}
			seen[cn+suffix] = name
		}
		classOf[name] = cn
	}

	enumImpl := func(typeName, impls, doc string, names []string) {
		fmt.Fprintf(&b, "\n    /** %s */\n", doc)
		fmt.Fprintf(&b, "    public enum %s implements %s {\n", typeName, impls)
		taken := map[string]bool{}
		for i, n := range names {
			sep := ","
			if i == len(names)-1 {
				sep = ";"
			}
			c := javaName(n, taken)
			taken[c] = true
			fmt.Fprintf(&b, "        %s(%s)%s\n", c, javaString(n), sep)
		}
		if len(names) == 0 {
			b.WriteString("        ;\n")
		}
		b.WriteString("\n        private final String api$;\n\n")
		fmt.Fprintf(&b, "        %s(String apiName) {\n            this.api$ = apiName;\n        }\n\n", typeName)
		b.WriteString("        @Override\n        public String apiName() {\n            return api$;\n        }\n    }\n")
	}
	enum := func(typeName, doc string, names []string) {
		enumImpl(typeName, "Name", doc, names)
	}

	for _, name := range types {
		cn := classOf[name]
		ot := ont.ObjectTypes[name]
		var fields []string
		var enumFields []string
		structTypes := map[string][3]string{}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base != spec.TVector {
				fields = append(fields, pn)
				enumFields = append(enumFields, pn)
				enumFields = appendFieldNames(enumFields, pn, p.Fields, p.FieldOrder)
				if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
					st, sc := emitJavaStruct(&b, cn+upperFirst(pn), p.Fields, p.FieldOrder, seen)
					structTypes[pn] = [3]string{st, sc, ""}
				} else if p.Type.Base == spec.TArray && p.Type.Elem != nil && p.Type.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					st, _ := emitJavaStruct(&b, cn+upperFirst(pn)+"Item", p.Fields, p.FieldOrder, seen)
					structTypes[pn] = [3]string{"List<" + st + ">", "", st + "::fromJson"}
				}
			}
		}
		fmt.Fprintf(&b, "\n    /** Own or 1-hop single-valued FK linked field accepted by %s orderBy and groupBy. */\n", javaDoc(name))
		fmt.Fprintf(&b, "    public interface %sOrderField extends Name {\n    }\n", cn)
		enumImpl(cn+"Field", "Name, "+cn+"OrderField", javaDoc("Properties of "+name+"."), enumFields)
		linked := linkedFieldsOf(ont, name)
		linkedPaths := make([]string, len(linked))
		for i, lf := range linked {
			linkedPaths[i] = lf.Path
		}
		enumImpl(cn+"LinkedField", "Name, "+cn+"OrderField", javaDoc("1-hop single-valued FK linked properties of "+name+"."), linkedPaths)
		enum(cn+"Link", javaDoc("Navigation names of "+name+"."), ont.NavigationNames(name))
		if sm := ot.StateMachine; sm != nil {
			enum(cn+"State", javaDoc("Lifecycle states of "+name+"."+sm.Property+"."), sm.AllStates())
		}

		otDep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt)
		if otDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n", javaDoc(ot.DisplayName, "Primary key: "+ot.PrimaryKey+".", "Hidden properties are null."), javaDoc(otDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n", javaDoc(ot.DisplayName, "Primary key: "+ot.PrimaryKey+".", "Hidden properties are null."))
		}
		fmt.Fprintf(&b, "    public record %sProperties(", cn)
		taken := map[string]bool{}
		type jf struct {
			api, name, typ, conv, listElemConv, dep string
		}
		var jfs []jf
		for _, pn := range fields {
			p := ot.Properties[pn]
			n := javaName(pn, taken)
			taken[n] = true
			var typ, conv, listElem string
			if st, ok := structTypes[pn]; ok {
				typ, conv, listElem = st[0], st[1], st[2]
			} else {
				typ, conv = javaType(p.Type)
			}
			jfs = append(jfs, jf{pn, n, typ, conv, listElem, deprecationNote(p.Status, p.DeprecatedReason, p.ReplacedBy, p.SunsetAt)})
		}
		for i, f := range jfs {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "\n            %s %s", f.typ, f.name)
		}
		b.WriteString(") {\n")
		for _, f := range jfs {
			if f.dep != "" {
				fmt.Fprintf(&b, "\n        /** @deprecated %s */\n        @Deprecated\n        public %s %s() {\n            return this.%s;\n        }\n", javaDoc(f.dep), f.typ, f.name, f.name)
			}
		}
		b.WriteString("\n")
		if otDep != "" {
			b.WriteString("        @SuppressWarnings(\"deprecation\")\n")
		}
		fmt.Fprintf(&b, "        static %sProperties fromJson(Map<String, Object> m) {\n", cn)
		fmt.Fprintf(&b, "            return new %sProperties(", cn)
		for i, f := range jfs {
			if i > 0 {
				b.WriteString(",")
			}
			if f.listElemConv != "" {
				fmt.Fprintf(&b, "\n                    Json.typedList(m.get(%s), %s)", javaString(f.api), f.listElemConv)
			} else {
				fmt.Fprintf(&b, "\n                    %s(m.get(%s))", f.conv, javaString(f.api))
			}
		}
		b.WriteString(");\n        }\n    }\n")
	}

	for _, name := range types {
		cn := classOf[name]
		ot := ont.ObjectTypes[name]
		if otDep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); otDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n    @SuppressWarnings(\"deprecation\")\n", javaDoc("Object set of "+name+"."), javaDoc(otDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n    @SuppressWarnings(\"deprecation\")\n", javaDoc("Object set of "+name+"."))
		}
		fmt.Fprintf(&b, "    public static final class %sSet extends ObjectSet<%sProperties, %sField, %sLink, %sOrderField> {\n", cn, cn, cn, cn, cn)
		fmt.Fprintf(&b, "        %sSet(Transport t) {\n            super(t, %s, %sProperties::fromJson);\n        }\n", cn, javaString(name), cn)
		taken := map[string]bool{
			"get": true, "getAt": true, "history": true, "timeseries": true, "provenance": true,
			"writebackStatus": true, "batchWritebackStatus": true,
			"find": true, "search": true, "all": true, "aggregate": true,
			"textSearch": true, "semanticSearch": true, "hybridSearch": true,
			"links": true, "linksOf": true, "path": true, "asExpr": true,
		}
		for _, nav := range ont.NavigationNames(name) {
			n, ok := ont.Navigate(name, nav)
			if !ok {
				continue
			}
			ldep := ""
			if n.Link != nil {
				ldep = deprecationNote(n.Link.Status, n.Link.DeprecatedReason, n.Link.ReplacedBy, n.Link.SunsetAt)
			}
			if n.TargetOntology != "" {
				up := strings.ToUpper(nav[:1]) + nav[1:]
				mname := javaName("links"+up, taken)
				taken[mname] = true
				if ldep != "" {
					fmt.Fprintf(&b, "\n        /** %s @deprecated %s */\n        @Deprecated\n", javaDoc("Federated "+n.TargetOntology+"."+n.Target+" objects linked through "+nav+"."), javaDoc(ldep))
				} else {
					fmt.Fprintf(&b, "\n        /** %s */\n", javaDoc("Federated "+n.TargetOntology+"."+n.Target+" objects linked through "+nav+"."))
				}
				fmt.Fprintf(&b, "        public Page<OntologyObject<Map<String, Object>>> %s(String pk) {\n", mname)
				fmt.Fprintf(&b, "            return linksOf(pk, %s, m -> m, null, null);\n        }\n", javaString(nav))
				continue
			}
			if classOf[n.Target] == "" {
				continue
			}
			target := classOf[n.Target]
			up := strings.ToUpper(nav[:1]) + nav[1:]
			mname := javaName("links"+up, taken)
			taken[mname] = true
			if ldep != "" {
				fmt.Fprintf(&b, "\n        /** %s @deprecated %s */\n        @Deprecated\n", javaDoc(n.Target+" objects linked through "+nav+"."), javaDoc(ldep))
			} else {
				fmt.Fprintf(&b, "\n        /** %s */\n", javaDoc(n.Target+" objects linked through "+nav+"."))
			}
			fmt.Fprintf(&b, "        public Page<OntologyObject<%sProperties>> %s(String pk) {\n", target, mname)
			fmt.Fprintf(&b, "            return linksOf(pk, %s, %sProperties::fromJson, null, null);\n        }\n", javaString(nav), target)
			if ldep != "" {
				fmt.Fprintf(&b, "\n        /** %s @deprecated %s */\n        @Deprecated\n", javaDoc(n.Target+" objects linked through "+nav+" (optional pageSize and RFC 3339 asOf)."), javaDoc(ldep))
			} else {
				fmt.Fprintf(&b, "\n        /** %s */\n", javaDoc(n.Target+" objects linked through "+nav+" (optional pageSize and RFC 3339 asOf)."))
			}
			fmt.Fprintf(&b, "        public Page<OntologyObject<%sProperties>> %s(String pk, Integer pageSize, String asOf) {\n", target, mname)
			fmt.Fprintf(&b, "            return linksOf(pk, %s, %sProperties::fromJson, pageSize, asOf);\n        }\n", javaString(nav), target)

			wname := javaName("link"+up, taken)
			taken[wname] = true
			if ldep != "" {
				fmt.Fprintf(&b, "\n        /** %s @deprecated %s */\n        @Deprecated\n", javaDoc("Filter matching "+name+" objects with at least one linked "+n.Target+" through "+nav+" matching where (null: any)."), javaDoc(ldep))
			} else {
				fmt.Fprintf(&b, "\n        /** %s */\n", javaDoc("Filter matching "+name+" objects with at least one linked "+n.Target+" through "+nav+" matching where (null: any)."))
			}
			fmt.Fprintf(&b, "        public Where<%sField> %s(Where<%sField> where) {\n", cn, wname, target)
			fmt.Fprintf(&b, "            return Where.linkPath(%s, where);\n        }\n", javaString(nav))
		}
		b.WriteString("    }\n")
	}

	ifaces := sortedKeys(ont.InterfaceTypes)
	ifaceClassOf := map[string]string{}
	for _, iname := range ifaces {
		it := ont.InterfaceTypes[iname]
		icn := javaClassName(iname)
		if seen[icn+"Field"] != "" || seen[icn+"Properties"] != "" || seen[icn+"InterfaceSet"] != "" {
			icn = javaClassName("Interface_" + iname)
		}
		for _, suffix := range []string{"Field", "Properties", "InterfaceSet"} {
			if prev, dup := seen[icn+suffix]; dup {
				return nil, fmt.Errorf("interface types %q and %q map to the same Java name %q", prev, iname, icn+suffix)
			}
			seen[icn+suffix] = iname
		}
		ifaceClassOf[iname] = icn

		var fields []string
		var enumFields []string
		ifStructTypes := map[string][3]string{}
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			if p.Type.Base != spec.TVector {
				fields = append(fields, pn)
				enumFields = append(enumFields, pn)
				enumFields = appendFieldNames(enumFields, pn, p.Fields, p.FieldOrder)
				if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
					st, sc := emitJavaStruct(&b, icn+upperFirst(pn), p.Fields, p.FieldOrder, seen)
					ifStructTypes[pn] = [3]string{st, sc, ""}
				} else if p.Type.Base == spec.TArray && p.Type.Elem != nil && p.Type.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					st, _ := emitJavaStruct(&b, icn+upperFirst(pn)+"Item", p.Fields, p.FieldOrder, seen)
					ifStructTypes[pn] = [3]string{"List<" + st + ">", "", st + "::fromJson"}
				}
			}
		}
		enum(icn+"Field", javaDoc("Properties of interface "+iname+"."), enumFields)

		itDep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt)
		if itDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n", javaDoc(it.DisplayName, "Interface "+iname+"."), javaDoc(itDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n", javaDoc(it.DisplayName, "Interface "+iname+"."))
		}
		fmt.Fprintf(&b, "    public record %sProperties(", icn)
		taken := map[string]bool{}
		type jf struct{ api, name, typ, conv, listElemConv string }
		var jfs []jf
		for _, pn := range fields {
			p := it.Properties[pn]
			n := javaName(pn, taken)
			taken[n] = true
			var typ, conv, listElem string
			if st, ok := ifStructTypes[pn]; ok {
				typ, conv, listElem = st[0], st[1], st[2]
			} else {
				typ, conv = javaType(p.Type)
			}
			jfs = append(jfs, jf{pn, n, typ, conv, listElem})
		}
		for i, f := range jfs {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "\n            %s %s", f.typ, f.name)
		}
		b.WriteString(") {\n\n")
		if itDep != "" {
			b.WriteString("        @SuppressWarnings(\"deprecation\")\n")
		}
		fmt.Fprintf(&b, "        static %sProperties fromJson(Map<String, Object> m) {\n", icn)
		fmt.Fprintf(&b, "            return new %sProperties(", icn)
		for i, f := range jfs {
			if i > 0 {
				b.WriteString(",")
			}
			if f.listElemConv != "" {
				fmt.Fprintf(&b, "\n                    Json.typedList(m.get(%s), %s)", javaString(f.api), f.listElemConv)
			} else {
				fmt.Fprintf(&b, "\n                    %s(m.get(%s))", f.conv, javaString(f.api))
			}
		}
		b.WriteString(");\n        }\n    }\n")

		if itDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n    @SuppressWarnings(\"deprecation\")\n", javaDoc("Interface set of "+iname+"."), javaDoc(itDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n    @SuppressWarnings(\"deprecation\")\n", javaDoc("Interface set of "+iname+"."))
		}
		fmt.Fprintf(&b, "    public static final class %sInterfaceSet extends InterfaceSet<%sProperties, %sField> {\n", icn, icn, icn)
		fmt.Fprintf(&b, "        %sInterfaceSet(Transport t) {\n            super(t, %s, %sProperties::fromJson);\n        }\n    }\n", icn, javaString(iname), icn)
	}

	functions := sortedKeys(ont.FunctionTypes)
	fnClassOf := map[string]string{}
	for _, fname := range functions {
		ft := ont.FunctionTypes[fname]
		fcn := javaClassName("Fn_" + strings.ToUpper(fname[:1]) + fname[1:])
		for _, suffix := range []string{"Params", "Function"} {
			if prev, dup := seen[fcn+suffix]; dup {
				return nil, fmt.Errorf("function types %q and %q map to the same Java name %q", prev, fname, fcn+suffix)
			}
			seen[fcn+suffix] = fname
		}
		fnClassOf[fname] = fcn
		taken := map[string]bool{}
		type jp struct {
			api, name, typ string
			required       bool
		}
		var params []jp
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			pt, _ := javaFunctionDataType(&b, fcn+upperFirst(pn), fp.Type, fp.Fields, fp.FieldOrder, seen)
			n := javaName(pn, taken)
			taken[n] = true
			params = append(params, jp{api: pn, name: n, typ: pt, required: fp.Required && fp.Default == nil})
		}
		outTyp, outRef := javaFunctionDataType(&b, fcn+"Output", ft.Output.Type, ft.Output.Fields, ft.Output.FieldOrder, seen)
		var req []string
		for _, p := range params {
			if p.required {
				req = append(req, p.name)
			}
		}
		fdoc := javaDoc(ft.DisplayName+".", ft.Description)
		if fdoc == "" {
			fdoc = "Parameters of " + fname + "."
		}
		fnDep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt)
		if fnDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n", fdoc, javaDoc(fnDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n", fdoc)
		}
		fmt.Fprintf(&b, "    public record %sParams(", fcn)
		for i, p := range params {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s %s", p.typ, p.name)
		}
		b.WriteString(") implements Params {\n")
		if len(req) > 0 {
			fmt.Fprintf(&b, "        public %sParams {\n", fcn)
			for _, p := range params {
				if p.required {
					fmt.Fprintf(&b, "            java.util.Objects.requireNonNull(%s, %s);\n", p.name, javaString(p.api+" is required"))
				}
			}
			b.WriteString("        }\n\n")
		}
		b.WriteString("        @Override\n        public Map<String, Object> toJson() {\n")
		b.WriteString("            Map<String, Object> m = new LinkedHashMap<>();\n")
		for _, p := range params {
			if p.typ == "ObjectSetExpr" {
				fmt.Fprintf(&b, "            if (%s != null) {\n                m.put(%s, %s.toJson());\n            }\n", p.name, javaString(p.api), p.name)
			} else {
				fmt.Fprintf(&b, "            if (%s != null) {\n                m.put(%s, %s);\n            }\n", p.name, javaString(p.api), p.name)
			}
		}
		b.WriteString("            return m;\n        }\n    }\n")
		if fnDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n    @SuppressWarnings(\"deprecation\")\n", fdoc, javaDoc(fnDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n    @SuppressWarnings(\"deprecation\")\n", fdoc)
		}
		fmt.Fprintf(&b, "    public static final class %sFunction extends QueryFunction<%sParams, %s> {\n", fcn, fcn, outTyp)
		fmt.Fprintf(&b, "        %sFunction(Transport t) {\n            super(t, %s, %s);\n        }\n    }\n", fcn, javaString(fname), outRef)
	}

	actions := sortedKeys(ont.ActionTypes)
	actionClass := map[string]string{}
	for _, name := range actions {
		at := ont.ActionTypes[name]
		an := javaClassName(strings.ToUpper(name[:1]) + name[1:])
		for _, suffix := range []string{"Params", "Action"} {
			if prev, dup := seen[an+suffix]; dup {
				return nil, fmt.Errorf("%q and %q map to the same Java name %q", prev, name, an+suffix)
			}
			seen[an+suffix] = name
		}
		actionClass[name] = an
		lines := []string{at.DisplayName + ".", at.Description}
		for _, c := range at.SubmissionCriteria {
			if c.Message != "" {
				lines = append(lines, "Precondition: "+c.Message+".")
			}
		}
		taken := map[string]bool{}
		type jp struct {
			api, name, typ string
			required       bool
			isObjectSet    bool
		}
		var params []jp
		for _, pn := range at.ParamOrder {
			p := at.Parameters[pn]
			var typ string
			switch p.Type.Kind {
			case spec.KindObjectRef:
				if p.Type.Interface != "" {
					typ = "ObjectRef"
				} else {
					typ = "String"
				}
			case spec.KindObjectRefList:
				if p.Type.Interface != "" {
					typ = "List<ObjectRef>"
				} else {
					typ = "List<String>"
				}
			case spec.KindObjectSet:
				typ = "ObjectSetExpr"
			default:
				tr := p.Type.ToTypeRef()
				if tr.Base == spec.TStruct && len(p.Fields) > 0 {
					typ, _ = emitJavaStruct(&b, an+upperFirst(pn), p.Fields, p.FieldOrder, seen)
				} else if tr.Base == spec.TArray && tr.Elem != nil && tr.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					elemRec, _ := emitJavaStruct(&b, an+upperFirst(pn)+"Item", p.Fields, p.FieldOrder, seen)
					typ = "List<" + elemRec + ">"
				} else {
					typ, _ = javaType(tr)
				}
			}
			n := javaName(pn, taken)
			taken[n] = true
			params = append(params, jp{api: pn, name: n, typ: typ, required: p.Required && p.Default == nil, isObjectSet: p.Type.Kind == spec.KindObjectSet})
		}
		var req []string
		for _, p := range params {
			if p.required {
				req = append(req, p.name)
			}
		}
		doc := javaDoc(lines...)
		if len(req) > 0 {
			doc = javaDoc(doc, "Required: "+strings.Join(req, ", ")+"; the others may be null.")
		}
		actDep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt)
		if actDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n", doc, javaDoc(actDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n", doc)
		}
		fmt.Fprintf(&b, "    public record %sParams(", an)
		for i, p := range params {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s %s", p.typ, p.name)
		}
		b.WriteString(") implements Params {\n")
		if len(req) > 0 {
			fmt.Fprintf(&b, "        public %sParams {\n", an)
			for _, p := range params {
				if p.required {
					fmt.Fprintf(&b, "            java.util.Objects.requireNonNull(%s, %s);\n", p.name, javaString(p.api+" is required"))
				}
			}
			b.WriteString("        }\n\n")
		}
		b.WriteString("        @Override\n        public Map<String, Object> toJson() {\n")
		b.WriteString("            Map<String, Object> m = new LinkedHashMap<>();\n")
		for _, p := range params {
			if p.isObjectSet {
				fmt.Fprintf(&b, "            if (%s != null) {\n                m.put(%s, %s.toJson());\n            }\n", p.name, javaString(p.api), p.name)
			} else {
				fmt.Fprintf(&b, "            if (%s != null) {\n                m.put(%s, %s);\n            }\n", p.name, javaString(p.api), p.name)
			}
		}
		b.WriteString("            return m;\n        }\n    }\n")
		if actDep != "" {
			fmt.Fprintf(&b, "\n    /** %s @deprecated %s */\n    @Deprecated\n    @SuppressWarnings(\"deprecation\")\n", javaDoc(lines...), javaDoc(actDep))
		} else {
			fmt.Fprintf(&b, "\n    /** %s */\n    @SuppressWarnings(\"deprecation\")\n", javaDoc(lines...))
		}
		fmt.Fprintf(&b, "    public static final class %sAction extends Action<%sParams> {\n", an, an)
		fmt.Fprintf(&b, "        %sAction(Transport t) {\n            super(t, %s);\n        }\n    }\n", an, javaString(name))
	}

	b.WriteString("\n    /** Object sets by object type. */\n    @SuppressWarnings(\"deprecation\")\n    public static final class ObjectSets {\n")
	taken := map[string]bool{}
	attrOf := map[string]string{}
	for _, name := range types {
		a := javaName(name, taken)
		taken[a] = true
		attrOf[name] = a
		ot := ont.ObjectTypes[name]
		if otDep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); otDep != "" {
			fmt.Fprintf(&b, "        /** @deprecated %s */\n        @Deprecated\n        public final %sSet %s;\n", javaDoc(otDep), classOf[name], a)
		} else {
			fmt.Fprintf(&b, "        public final %sSet %s;\n", classOf[name], a)
		}
	}
	b.WriteString("\n        ObjectSets(Transport t) {\n")
	for _, name := range types {
		fmt.Fprintf(&b, "            this.%s = new %sSet(t);\n", attrOf[name], classOf[name])
	}
	b.WriteString("        }\n    }\n")

	b.WriteString("\n    /** Interface sets by interface type. */\n    @SuppressWarnings(\"deprecation\")\n    public static final class Interfaces {\n")
	taken = map[string]bool{}
	attrOf = map[string]string{}
	for _, iname := range ifaces {
		a := javaName(iname, taken)
		taken[a] = true
		attrOf[iname] = a
		it := ont.InterfaceTypes[iname]
		if itDep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); itDep != "" {
			fmt.Fprintf(&b, "        /** @deprecated %s */\n        @Deprecated\n        public final %sInterfaceSet %s;\n", javaDoc(itDep), ifaceClassOf[iname], a)
		} else {
			fmt.Fprintf(&b, "        public final %sInterfaceSet %s;\n", ifaceClassOf[iname], a)
		}
	}
	b.WriteString("\n        Interfaces(Transport t) {\n")
	for _, iname := range ifaces {
		fmt.Fprintf(&b, "            this.%s = new %sInterfaceSet(t);\n", attrOf[iname], ifaceClassOf[iname])
	}
	b.WriteString("        }\n    }\n")

	b.WriteString("\n    /** Read-only FunctionTypes by apiName. */\n    @SuppressWarnings(\"deprecation\")\n    public static final class Functions {\n")
	taken = map[string]bool{}
	attrOf = map[string]string{}
	for _, fname := range functions {
		a := javaName(fname, taken)
		taken[a] = true
		attrOf[fname] = a
		ft := ont.FunctionTypes[fname]
		if fnDep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); fnDep != "" {
			fmt.Fprintf(&b, "        /** @deprecated %s */\n        @Deprecated\n        public final %sFunction %s;\n", javaDoc(fnDep), fnClassOf[fname], a)
		} else {
			fmt.Fprintf(&b, "        public final %sFunction %s;\n", fnClassOf[fname], a)
		}
	}
	b.WriteString("\n        Functions(Transport t) {\n")
	for _, fname := range functions {
		fmt.Fprintf(&b, "            this.%s = new %sFunction(t);\n", attrOf[fname], fnClassOf[fname])
	}
	b.WriteString("        }\n    }\n")

	b.WriteString("\n    /** Actions by action type. */\n    @SuppressWarnings(\"deprecation\")\n    public static final class Actions {\n")
	taken = map[string]bool{}
	attrOf = map[string]string{}
	for _, name := range actions {
		a := javaName(name, taken)
		taken[a] = true
		attrOf[name] = a
		at := ont.ActionTypes[name]
		if actDep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); actDep != "" {
			fmt.Fprintf(&b, "        /** @deprecated %s */\n        @Deprecated\n        public final %sAction %s;\n", javaDoc(actDep), actionClass[name], a)
		} else {
			fmt.Fprintf(&b, "        public final %sAction %s;\n", actionClass[name], a)
		}
	}
	b.WriteString("\n        Actions(Transport t) {\n")
	for _, name := range actions {
		fmt.Fprintf(&b, "            this.%s = new %sAction(t);\n", attrOf[name], actionClass[name])
	}
	b.WriteString("        }\n    }\n")

	if len(agents) > 0 {
		b.WriteString("\n    /** Governed AI AgentTypes by apiName. */\n    public static final class Agents {\n")
		taken = map[string]bool{}
		attrOf = map[string]string{}
		for _, agName := range agents {
			a := javaName(agName, taken)
			taken[a] = true
			attrOf[agName] = a
			fmt.Fprintf(&b, "        public final TypedAgentClient %s;\n", a)
		}
		b.WriteString("\n        Agents(Transport t) {\n")
		for _, agName := range agents {
			fmt.Fprintf(&b, "            this.%s = new TypedAgentClient(t, %s);\n", attrOf[agName], javaString(agName))
		}
		b.WriteString("        }\n    }\n")
	}

	b.WriteString(`
    /** Typed client: objects.<ObjectType>, interfaces.<InterfaceType>, objectSets, savedObjectSets, timeseries, scenarios, attachments, functions.<fn> and actions.<actionType>. */
    public static final class Client {
        private final Transport transport;
        public final ObjectSets objects;
        public final Interfaces interfaces;
        public final ObjectSetApi objectSets;
        public final SavedObjectSetApi savedObjectSets;
        public final TimeSeriesApi timeseries;
        public final ScenarioApi scenarios;
        public final ApprovalApi approvals;
        public final AttachmentApi attachments;
        public final ActionRunsApi actionRuns;
        public final ActionJobsApi actionJobs;
        public final CipherApi cipher;
        public final ScheduledActionApi scheduledActions;
        public final SecurityApi security;
        public final ProcessApi process;
        public final EntityResolutionApi entityResolution;
        public final GraphApi graph;
        public final ReportsApi reports;
        public final EventSubscriptionsApi eventSubscriptions;
`)
	if withMedia {
		b.WriteString("        public final MediaSetsApi mediaSets;\n        public final MediaSetsApi media;\n")
	}
	if len(agents) > 0 {
		b.WriteString("        public final Agents agents;\n")
	}
	b.WriteString(`        public final Functions functions;
        public final Actions actions;

        Client(Transport t) {
            this.transport = t;
            this.objects = new ObjectSets(t);
            this.interfaces = new Interfaces(t);
            this.objectSets = new ObjectSetApi(t);
            this.savedObjectSets = new SavedObjectSetApi(t);
            this.timeseries = new TimeSeriesApi(t);
            this.scenarios = new ScenarioApi(t);
            this.approvals = new ApprovalApi(t);
            this.attachments = new AttachmentApi(t);
            this.actionRuns = new ActionRunsApi(t);
            this.actionJobs = new ActionJobsApi(t);
            this.cipher = new CipherApi(t);
            this.scheduledActions = new ScheduledActionApi(t);
            this.security = new SecurityApi(t);
            this.process = new ProcessApi(t);
            this.entityResolution = new EntityResolutionApi(t);
            this.graph = new GraphApi(t);
            this.reports = new ReportsApi(t);
            this.eventSubscriptions = new EventSubscriptionsApi(t);
`)
	if withMedia {
		b.WriteString("            this.mediaSets = new MediaSetsApi(t);\n            this.media = this.mediaSets;\n")
	}
	if len(agents) > 0 {
		b.WriteString("            this.agents = new Agents(t);\n")
	}
	b.WriteString(`            this.functions = new Functions(t);
            this.actions = new Actions(t);
        }

        /** Reverts a previously committed action run by RID with optimistic concurrency checks. */
        public UndoActionResult undoAction(String actionRid, String reason, boolean force, boolean skipWriteback) {
            return this.actionRuns.undo(actionRid, reason, force, skipWriteback);
        }

        /** Accessor for asynchronous bulk action jobs (/actionJobs). */
        public ActionJobsApi actionJobs() {
            return this.actionJobs;
        }

        /** Accessor for audited Cipher property decryption operations. */
        public CipherApi cipher() {
            return this.cipher;
        }

        /** Accessor for deferred scheduled action lifecycle operations. */
        public ScheduledActionApi scheduledActions() {
            return this.scheduledActions;
        }

        /** Accessor for eight-layer security diagnosis operations. */
        public SecurityApi security() {
            return this.security;
        }

        /** Accessor for SQL-pushed state-machine process mining operations. */
        public ProcessApi process() {
            return this.process;
        }

        /** Accessor for scalable master-data entity resolution triage and survivorship preview operations. */
        public EntityResolutionApi entityResolution() {
            return this.entityResolution;
        }

        /** Accessor for security-trimmed graph topology analytics, motif matching, and shortest path operations. */
        public GraphApi graph() {
            return this.graph;
        }

        /** Accessor for parameterized Live Reports and watermarked dossier generation. */
        public ReportsApi reports() {
            return this.reports;
        }

        /** Executes a heterogeneous cross-action batch (POST /actions/applyBatch) supporting {{$batch.<stepId>}} and atomic mode. */
        public Map<String, Object> applyBatch(List<HeterogeneousBatchStep> requests, boolean atomic) {
            List<Object> wire = new ArrayList<>();
            if (requests != null) {
                for (HeterogeneousBatchStep step : requests) {
                    wire.add(step.toJson());
                }
            }
            Map<String, Object> body = new LinkedHashMap<>();
            body.put("atomic", Boolean.valueOf(atomic));
            body.put("requests", wire);
            return transport.request("action", "POST", "/actions/applyBatch", body, null);
        }

        /** Cross-type or interface-scoped hybrid search with global RRF ranking and redaction-safe highlights. */
        public SearchResultPage<Map<String, Object>> multiObjectHybridSearch(String query, List<String> objectTypes,
                String interfaceType, String mode, Integer pageSize, Boolean highlight) {
            Map<String, Object> body = new LinkedHashMap<>();
            body.put("query", java.util.Objects.requireNonNull(query, "query is required"));
            if (objectTypes != null && !objectTypes.isEmpty()) {
                body.put("objectTypes", objectTypes);
            }
            if (interfaceType != null && !interfaceType.isEmpty()) {
                body.put("interfaceType", interfaceType);
            }
            if (mode != null && !mode.isEmpty()) {
                body.put("mode", mode);
            }
            if (pageSize != null) {
                body.put("pageSize", pageSize);
            }
            if (Boolean.TRUE.equals(highlight)) {
                body.put("highlight", true);
            }
            return Conv.searchPage(transport.request("query", "POST", "/objects/search/hybrid", body, null), Json::obj);
        }

        /** Security-trimmed prefix and fuzzy autocomplete across authorized object types or one scoped type. */
        public SuggestObjectsResult suggestObjects(String prefix, String objectType, List<String> objectTypes, Boolean fuzzy, Integer limit) {
            Map<String, Object> body = new LinkedHashMap<>();
            body.put("prefix", java.util.Objects.requireNonNull(prefix, "prefix is required"));
            if (objectTypes != null && !objectTypes.isEmpty()) {
                body.put("objectTypes", objectTypes);
            }
            if (fuzzy != null) {
                body.put("fuzzy", fuzzy);
            }
            if (limit != null && limit > 0) {
                body.put("limit", limit);
            }
            String path = (objectType != null && !objectType.isEmpty())
                    ? "/objects/" + Transport.enc(objectType) + "/suggest"
                    : "/objects/suggest";
            Map<String, Object> d = transport.request("query", "POST", path, body, null);
            List<ObjectSuggestion> suggestions = new ArrayList<>();
            for (Object x : Json.list(d.get("suggestions"))) {
                Map<String, Object> s = Json.obj(x);
                Double sc = Json.dbl(s.get("score"));
                suggestions.add(new ObjectSuggestion(
                        Json.str(s.get("objectType")), Json.str(s.get("pk")), Json.str(s.get("rid")),
                        Json.str(s.get("title")), Json.str(s.get("subtitle")), Json.str(s.get("matchedField")),
                        sc == null ? 0.0 : sc.doubleValue(), Json.strList(s.get("markings"))));
            }
            Long ver = Json.lng(d.get("ontologyVersion"));
            return new SuggestObjectsResult(ver == null ? 0L : ver.longValue(), suggestions);
        }

        /** Assembles a deterministic, permission-filtered, token-budgeted subgraph around anchor objects. */
        public ContextResult objectsContext(List<ObjectRef> seeds, Integer maxHops, Integer maxTokens) {
            Map<String, Object> body = new LinkedHashMap<>();
            body.put("seeds", java.util.Objects.requireNonNull(seeds, "seeds is required"));
            if (maxHops != null) {
                body.put("maxHops", maxHops);
            }
            if (maxTokens != null) {
                body.put("maxTokens", maxTokens);
            }
            return Conv.contextResult(transport.request("query", "POST", "/objects/context", body, null));
        }

        /** Returns a client whose reads, function executions, and action applies run inside Copy-on-Write scenarioId. */
        public Client withScenario(String scenarioId) {
            return new Client(transport.withScenario(scenarioId));
        }

        /** Returns a client whose reads and action applies target global branch (X-Onto-Branch). */
        public Client withBranch(String branch) {
            return new Client(transport.withBranch(branch));
        }

        /** Returns a client whose reads, reports, and action applies carry PBAC purpose header (X-Onto-Purpose). */
        public Client withPurpose(String purpose) {
            return new Client(transport.withPurpose(purpose));
        }

        /** Returns a client scoped to the specified scenarioId and/or branch headers. */
        public Client withContext(String scenarioId, String branch) {
            return new Client(transport.withContext(scenarioId, branch));
        }
    }

    /** Creates a client. */
    public static Client create(ClientOptions options) {
        return new Client(new Transport(ONTOLOGY, options, DEFAULT_CLIENT_ID));
    }
}
`)
	return b.Bytes(), nil
}
