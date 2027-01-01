package codegen

import (
	"bytes"
	_ "embed"
	"fmt"
	"go/format"
	"regexp"
	"strings"
	"unicode"

	"github.com/acme/ontology/internal/spec"
)

//go:embed runtime_go.txt
var runtimeGo string

//go:embed runtime_mediasets_go.txt
var runtimeMediaSetsGo string

//go:embed runtime_agents_go.txt
var runtimeAgentsGo string

var reGoPkg = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

var goRuntimeNames = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(
		"ObjectRef GeoPoint GeoBoundingBox GeoShape SpatialSearchAroundOptions MediaReference MediaReferenceMetadata OntologyError OntologyObject Page SearchHit SearchResultPage Where OrderBy Metric " +
			"FacetBucket RangeBucket FacetRequest GroupBucket " +
			"SearchRequest TextSearchRequest SemanticSearchRequest HybridSearchRequest AggregateRequest AggregateGroup AggregateResult " +
			"ObjectSnapshot ObjectHistoryResult TimeSeriesPoint TimeSeriesPointsOptions TimeSeriesPointsResult " +
			"TimeSeriesFormulaRef TimeSeriesFormulaStep TimeSeriesFormulaRequest TimeSeriesFormulaPoint TimeWindow TimeSeriesFormulaSeries TimeSeriesFormulaResult " +
			"TimeSeriesRollupRequest TimeSeriesRollupBucket TimeSeriesRollupGroup TimeSeriesRollupResult TimeSeriesBatchItemRequest TimeSeriesBatchPointsRequest TimeSeriesBatchPointsItem TimeSeriesBatchPointsResult TimeSeriesCorrelateRequest TimeSeriesLagCorrelation TimeSeriesCorrelateResult TimeSeriesEventsOverlayRequest TimeSeriesOverlayEvent TimeSeriesEventsOverlayResult TimeSeriesClient " +
			"SuggestObjectsRequest ObjectSuggestion SuggestObjectsResult " +
			"ObjectSetDef ObjectSetHandle SavedObjectSet SavedObjectSetListOptions SavedObjectSetsClient WatchEvent WatchOptions " +
			"CriterionResult LinkEdit EditSummary ActionValidation ActionResult ApplyOptions ScheduleOptions BatchOptions BatchItem " +
			"BatchRef HeterogeneousBatchStep HeterogeneousBatchItem HeterogeneousBatchResult ReportsClient " +
			"CloudEventEnvelope EventSubscriptionPullRequest EventSubscriptionPullResponse EventSubscriptionAckRequest EventSubscriptionConsumerCursor EventSubscriptionStreamOptions EventSubscriptionsClient " +
			"UndoActionOptions UndoActionResult ActionRunsClient " +
			"CipherDecryptResult CipherClient ScheduledAction ScheduledActionsClient " +
			"ObjectWritebackSinkStatus ObjectWritebackStatus BatchWritebackStatusResult " +
			"SecurityExplainRequest SecurityExplainLayer SecurityExplainProperty SecurityExplainAction SecurityExplainResult SecurityClient " +
			"ProcessStageSpec ProcessStageFunnelStep ProcessRootCauseAttribution ProcessAnalyzeRequest ProcessFlowNode ProcessFlowEdge ProcessFlowVariant ProcessFlowSummary ProcessAnalyzeResponse ProcessClient " +
			"GraphNodeRef GraphPathNode GraphPathEdge ShortestPathRequest ShortestPathResult GraphAnalyticsRequest GraphNodeMetrics GraphComponentSummary GraphAnalyticsResult GraphMotifHop GraphMotifRequest GraphMotifMatch GraphMotifResult GraphClient " +
			"DuplicateFieldScore DuplicateScanRequest DuplicateScanResult DuplicateCandidateListOptions DuplicateCandidateRecord DuplicateCandidateListResult " +
			"DismissDuplicateCandidateRequest DismissDuplicateCandidateResult DuplicateMergePreviewRequest MergePreviewField DuplicateMergePreviewResult EntityResolutionClient " +
			"ApprovalDecision ApprovalRequest ApprovalDecisionResult " +
			"Scenario ScenarioActionEntry ScenarioDetail ScenarioCompareMetricSpec ScenarioMetricValue " +
			"ScenarioCompareColumn ScenarioObjectCell ScenarioObjectDiffRow CompareScenariosResult " +
			"ComposeScenarioSource ComposeConflictResolution ComposeScenariosRequest ComposeScenariosResult " +
			"ScenarioSweepAxis ScenarioSweepObjective ScenarioSweepRequest ScenarioSweepVariant ScenarioSweepResult MaterializeScenarioSweepRequest " +
			"Attachment AttachmentDownload MediaSet MediaDocument MediaUploadRequest MediaSearchRequest MediaChunkHit MediaSearchResponse MediaSetsClient MediaClient " +
			"AgentContentBlock AgentSession AgentMessage AgentFeedback AgentSessionCreateOptions AgentSendOptions AgentSendResult AgentSessionDetail AgentFeedbackInput TypedAgentClient AgentsClient " +
			"FunctionOptions FunctionResult ContextRequest ContextCitation ContextResult ClientOptions Transport " +
			"ObjectSet InterfaceSet ObjectSetExpr ObjectSetClient Action QueryFunction ScenarioClient ApprovalClient " +
			"ReturnedObject ApplyResultWithEdits ActionJob SubmitActionJobRequest ActionJobListOptions ActionJobsClient " +
			"AttachmentClient ObjectsClient InterfacesClient FunctionsClient ActionsClient Client",
	) {
		m[w] = true
	}
	return m
}()

func goExportedIdent(apiName string) string {
	var b strings.Builder
	capNext := true
	for _, r := range apiName {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if capNext {
				b.WriteRune(unicode.ToUpper(r))
				capNext = false
			} else {
				b.WriteRune(r)
			}
		} else {
			capNext = true
		}
	}
	out := b.String()
	if out == "" || unicode.IsDigit(rune(out[0])) {
		out = "T" + out
	}
	return out
}

func goTypeName(apiName string) string {
	n := goExportedIdent(apiName)
	if goRuntimeNames[n] {
		n = "Onto" + n
	}
	return n
}

func goFieldName(apiName string, taken map[string]bool) string {
	n := goExportedIdent(apiName)
	for taken[n] {
		n += "_"
	}
	taken[n] = true
	return n
}

func goBaseType(t spec.TypeRef, nullable bool) string {
	ptr := func(s string) string {
		if nullable {
			return "*" + s
		}
		return s
	}
	switch t.Base {
	case spec.TString, spec.TUUID, spec.TDecimal, spec.TDate, spec.TTimestamp, spec.TAttachment, spec.TTimeSeries:
		return ptr("string")
	case spec.TInteger, spec.TLong:
		return ptr("int64")
	case spec.TDouble:
		return ptr("float64")
	case spec.TBoolean:
		return ptr("bool")
	case spec.TGeoPoint:
		return ptr("GeoPoint")
	case spec.TGeoShape:
		return ptr("GeoShape")
	case spec.TMediaReference:
		return ptr("MediaReference")
	case spec.TArray:
		if t.Elem != nil {
			return "[]" + goBaseType(*t.Elem, false)
		}
		return "[]any"
	case spec.TVector:
		return "[]float64"
	default:
		return "map[string]any"
	}
}

func emitGoStruct(b *bytes.Buffer, typePrefix string, fields map[string]*spec.StructField, fieldOrder []string, seen map[string]string, isInput bool) string {
	if len(fields) == 0 {
		return "map[string]any"
	}
	sname := goTypeName(typePrefix)
	for seen[sname] != "" {
		sname += "_"
	}
	seen[sname] = typePrefix

	order := fieldOrder
	if len(order) == 0 {
		order = sortedKeys(fields)
	}
	type subField struct {
		api, name, typ string
		required       bool
	}
	taken := map[string]bool{}
	var subs []subField
	for _, fn := range order {
		sf := fields[fn]
		if sf == nil {
			continue
		}
		var ft string
		if sf.Type.Base == spec.TStruct && len(sf.Fields) > 0 {
			inner := emitGoStruct(b, sname+goExportedIdent(fn), sf.Fields, sf.FieldOrder, seen, isInput)
			if !sf.Required {
				ft = "*" + inner
			} else {
				ft = inner
			}
		} else if sf.Type.Base == spec.TArray && sf.Type.Elem != nil && sf.Type.Elem.Base == spec.TStruct && len(sf.Fields) > 0 {
			inner := emitGoStruct(b, sname+goExportedIdent(fn)+"Item", sf.Fields, sf.FieldOrder, seen, isInput)
			ft = "[]" + inner
		} else {
			ft = goBaseType(sf.Type, !sf.Required)
		}
		subs = append(subs, subField{api: fn, name: goFieldName(fn, taken), typ: ft, required: sf.Required})
	}
	fmt.Fprintf(b, "\ntype %s struct {\n", sname)
	for _, s := range subs {
		omit := ""
		if !s.required {
			omit = ",omitempty"
		}
		fmt.Fprintf(b, "\t%s %s `json:%s`\n", s.name, s.typ, quote(s.api+omit))
	}
	b.WriteString("}\n")
	return sname
}

func goFunctionDataType(b *bytes.Buffer, typePrefix string, dt spec.FunctionDataType, fields map[string]*spec.StructField, fieldOrder []string, seen map[string]string, required, isInput bool) string {
	switch dt.Kind {
	case spec.FKindObjectRef:
		if dt.Interface != "" {
			if !required {
				return "*ObjectRef"
			}
			return "ObjectRef"
		}
		if !required {
			return "*string"
		}
		return "string"
	case spec.FKindObjectRefList:
		if dt.Interface != "" {
			return "[]ObjectRef"
		}
		return "[]string"
	case spec.FKindObjectSet:
		return "ObjectSetDef"
	default:
		if dt.Value.Base == spec.TStruct && len(fields) > 0 {
			st := emitGoStruct(b, typePrefix, fields, fieldOrder, seen, isInput)
			if !required {
				return "*" + st
			}
			return st
		}
		if dt.Value.Base == spec.TArray && dt.Value.Elem != nil && dt.Value.Elem.Base == spec.TStruct && len(fields) > 0 {
			st := emitGoStruct(b, typePrefix+"Item", fields, fieldOrder, seen, isInput)
			return "[]" + st
		}
		return goBaseType(dt.Value, !required)
	}
}

// GoPackageName derives the default Go package identifier for an ontology.
func GoPackageName(ont *spec.CompiledOntology) string {
	raw := strings.ToLower(regexp.MustCompile(`[^a-zA-Z0-9_]`).ReplaceAllString(ont.APIName, "_"))
	raw = strings.TrimLeft(raw, "0123456789_")
	if raw == "" {
		return "ontology"
	}
	return raw
}

// Go renders a single self-contained, zero-dependency, gofmt-formatted Go client file for the ontology.
func Go(ont *spec.CompiledOntology, opts Options) ([]byte, error) {
	sub, err := resolveSubset(ont, &opts)
	if err != nil {
		return nil, err
	}
	ont = sub
	withMedia := mediaSetsEnabled(opts)
	agents := sortedKeys(ont.AgentTypes)
	pkg := opts.GoPackage
	if pkg == "" {
		pkg = GoPackageName(ont)
	}
	if !reGoPkg.MatchString(pkg) {
		return nil, fmt.Errorf("invalid Go package %q", pkg)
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
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	b.WriteString("import (\n\t\"bufio\"\n\t\"bytes\"\n\t\"context\"\n")
	if withMedia {
		b.WriteString("\t\"encoding/base64\"\n")
	}
	b.WriteString(`	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

`)
	b.WriteString("const (\n")
	fmt.Fprintf(&b, "\tOntology = %s\n\tOntologyVersion int64 = %d\n\tOntologyChecksum = %s\n\tDefaultClientID = %s\n",
		quote(ont.APIName), ont.Version, quote(ont.Checksum), quote(sdkClientID("go", ont, opts)))
	if opts.SDKVersion != "" {
		fmt.Fprintf(&b, "\tSDKVersion = %s\n", quote(opts.SDKVersion))
	}
	b.WriteString(")\n\n")
	b.WriteString(runtimeGo)
	if withMedia {
		b.WriteString("\n")
		b.WriteString(runtimeMediaSetsGo)
	}
	if len(agents) > 0 {
		b.WriteString("\n")
		b.WriteString(runtimeAgentsGo)
	}

	b.WriteString("\n// ---------------------------------------------------------------------------\n")
	b.WriteString("// Ontology types\n")
	b.WriteString("// ---------------------------------------------------------------------------\n")

	types := sortedKeys(ont.ObjectTypes)
	typeOf := map[string]string{}
	seen := map[string]string{}
	for _, name := range types {
		tn := goTypeName(name)
		for _, suffix := range []string{"Properties", "Object", "Set"} {
			if prev, dup := seen[tn+suffix]; dup {
				return nil, fmt.Errorf("object types %q and %q map to the same Go name %q", prev, name, tn+suffix)
			}
			seen[tn+suffix] = name
		}
		typeOf[name] = tn
	}

	// ObjectType property structs.
	for _, name := range types {
		tn := typeOf[name]
		ot := ont.ObjectTypes[name]
		structTypes := map[string]string{}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue
			}
			if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
				structTypes[pn] = "*" + emitGoStruct(&b, tn+goExportedIdent(pn), p.Fields, p.FieldOrder, seen, false)
			} else if p.Type.Base == spec.TArray && p.Type.Elem != nil && p.Type.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
				structTypes[pn] = "[]" + emitGoStruct(&b, tn+goExportedIdent(pn)+"Item", p.Fields, p.FieldOrder, seen, false)
			}
		}
		fmt.Fprintf(&b, "\n// %sProperties holds the typed properties of %s (primary key: %s).\n", tn, name, ot.PrimaryKey)
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "//\n// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "type %sProperties struct {\n", tn)
		taken := map[string]bool{}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue
			}
			fn := goFieldName(pn, taken)
			var ft string
			if st := structTypes[pn]; st != "" {
				ft = st
			} else {
				ft = goBaseType(p.Type, true)
			}
			if dep := deprecationNote(p.Status, p.DeprecatedReason, p.ReplacedBy, p.SunsetAt); dep != "" {
				fmt.Fprintf(&b, "\t// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
			}
			fmt.Fprintf(&b, "\t%s %s `json:%s`\n", fn, ft, quote(pn+",omitempty"))
		}
		b.WriteString("}\n")
		fmt.Fprintf(&b, "\ntype %sObject = OntologyObject[%sProperties]\n", tn, tn)
		if sm := ot.StateMachine; sm != nil {
			fmt.Fprintf(&b, "\n// %sState enumerates the declared lifecycle states of %s.%s.\ntype %sState string\n\nconst (\n", tn, name, sm.Property, tn)
			stTaken := map[string]bool{}
			for _, st := range sm.AllStates() {
				cname := tn + "State" + goFieldName(st, stTaken)
				fmt.Fprintf(&b, "\t%s %sState = %s\n", cname, tn, quote(st))
			}
			b.WriteString(")\n")
			fmt.Fprintf(&b, "\n// %sStateMachine describes the declared lifecycle transitions of %s.\nvar %sStateMachine = struct {\n\tProperty       string\n\tInitial        %sState\n\tTerminalStates []%sState\n\tEnforceOnSync  string\n\tTransitions    []struct {\n\t\tFrom           []%sState\n\t\tTo             %sState\n\t\tAllowedActions []string\n\t}\n}{\n\tProperty: %s,\n\tInitial:  %sState(%s),\n\tTerminalStates: []%sState{",
				tn, name, tn, tn, tn, tn, tn, quote(sm.Property), tn, quote(sm.Initial), tn)
			for i, ts := range sm.TerminalStates {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "%sState(%s)", tn, quote(ts))
			}
			fmt.Fprintf(&b, "},\n\tEnforceOnSync: %s,\n\tTransitions: []struct {\n\t\tFrom           []%sState\n\t\tTo             %sState\n\t\tAllowedActions []string\n\t}{\n",
				quote(sm.EffectiveEnforceOnSync()), tn, tn)
			for _, tr := range sm.Transitions {
				b.WriteString("\t\t{From: []" + tn + "State{")
				for i, f := range tr.From {
					if i > 0 {
						b.WriteString(", ")
					}
					fmt.Fprintf(&b, "%sState(%s)", tn, quote(f))
				}
				fmt.Fprintf(&b, "}, To: %sState(%s), AllowedActions: []string{", tn, quote(tr.To))
				for i, a := range tr.AllowedActions {
					if i > 0 {
						b.WriteString(", ")
					}
					b.WriteString(quote(a))
				}
				b.WriteString("}},\n")
			}
			b.WriteString("\t},\n}\n")
		}
		if linked := linkedFieldsOf(ont, name); len(linked) > 0 {
			fmt.Fprintf(&b, "\n// %sLinkedFields lists validated 1-hop single-valued FK fields for %s orderBy and groupBy.\n", tn, name)
			fmt.Fprintf(&b, "var %sLinkedFields = struct {\n", tn)
			ltaken := map[string]bool{}
			type lfPair struct{ field, path string }
			var pairs []lfPair
			for _, lf := range linked {
				fname := goFieldName(goExportedIdent(lf.NavName)+goExportedIdent(lf.PropName), ltaken)
				pairs = append(pairs, lfPair{field: fname, path: lf.Path})
				fmt.Fprintf(&b, "\t%s string\n", fname)
			}
			b.WriteString("}{\n")
			for _, pr := range pairs {
				fmt.Fprintf(&b, "\t%s: %s,\n", pr.field, quote(pr.path))
			}
			b.WriteString("}\n")
		}
	}

	// ObjectSets with typed link traversal helpers.
	for _, name := range types {
		tn := typeOf[name]
		ot := ont.ObjectTypes[name]
		fmt.Fprintf(&b, "\n// %sSet provides typed query, time-travel, timeseries, and link access for %s.\n", tn, name)
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "//\n// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "type %sSet struct {\n\t*ObjectSet[%sProperties]\n}\n", tn, tn)
		taken := map[string]bool{
			"Get": true, "GetAt": true, "Find": true, "History": true, "Provenance": true, "TimeSeries": true,
			"WritebackStatus": true, "BatchWritebackStatus": true,
			"Search": true, "Aggregate": true, "TextSearch": true, "SemanticSearch": true, "HybridSearch": true,
			"Links": true, "AsExpr": true,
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
				mname := goFieldName("Links"+goExportedIdent(nav), taken)
				if ldep != "" {
					fmt.Fprintf(&b, "\n// %s traverses %s.\n//\n// Deprecated: %s\n", mname, nav, strings.ReplaceAll(ldep, "\n", " "))
				}
				fmt.Fprintf(&b, "func (s *%sSet) %s(ctx context.Context, pk string, pageSize int) (*Page[OntologyObject[map[string]any]], error) {\n", tn, mname)
				fmt.Fprintf(&b, "\treturn s.%sAt(ctx, pk, pageSize, \"\")\n}\n", mname)
				mnameAt := goFieldName(mname+"At", taken)
				if ldep != "" {
					fmt.Fprintf(&b, "\n// %s traverses %s at asOf.\n//\n// Deprecated: %s\n", mnameAt, nav, strings.ReplaceAll(ldep, "\n", " "))
				}
				fmt.Fprintf(&b, "func (s *%sSet) %s(ctx context.Context, pk string, pageSize int, asOf string) (*Page[OntologyObject[map[string]any]], error) {\n", tn, mnameAt)
				b.WriteString("\tv := url.Values{}\n\tif pageSize > 0 {\n\t\tv.Set(\"pageSize\", strconv.Itoa(pageSize))\n\t}\n\tif asOf != \"\" {\n\t\tv.Set(\"asOf\", asOf)\n\t}\n\tq := \"\"\n\tif enc := v.Encode(); enc != \"\" {\n\t\tq = \"?\" + enc\n\t}\n")
				b.WriteString("\tvar out Page[OntologyObject[map[string]any]]\n")
				fmt.Fprintf(&b, "\tif err := s.t.doJSON(ctx, \"query\", http.MethodGet, s.path(pk, \"links\", %s)+q, nil, nil, &out); err != nil {\n\t\treturn nil, err\n\t}\n\treturn &out, nil\n}\n", quote(nav))
				continue
			}
			if typeOf[n.Target] == "" {
				continue
			}
			target := typeOf[n.Target]
			mname := goFieldName("Links"+goExportedIdent(nav), taken)
			if ldep != "" {
				fmt.Fprintf(&b, "\n// %s traverses %s.\n//\n// Deprecated: %s\n", mname, nav, strings.ReplaceAll(ldep, "\n", " "))
			}
			fmt.Fprintf(&b, "func (s *%sSet) %s(ctx context.Context, pk string, pageSize int) (*Page[OntologyObject[%sProperties]], error) {\n", tn, mname, target)
			fmt.Fprintf(&b, "\treturn s.%sAt(ctx, pk, pageSize, \"\")\n}\n", mname)
			mnameAt := goFieldName(mname+"At", taken)
			if ldep != "" {
				fmt.Fprintf(&b, "\n// %s traverses %s at asOf.\n//\n// Deprecated: %s\n", mnameAt, nav, strings.ReplaceAll(ldep, "\n", " "))
			}
			fmt.Fprintf(&b, "func (s *%sSet) %s(ctx context.Context, pk string, pageSize int, asOf string) (*Page[OntologyObject[%sProperties]], error) {\n", tn, mnameAt, target)
			b.WriteString("\tv := url.Values{}\n\tif pageSize > 0 {\n\t\tv.Set(\"pageSize\", strconv.Itoa(pageSize))\n\t}\n\tif asOf != \"\" {\n\t\tv.Set(\"asOf\", asOf)\n\t}\n\tq := \"\"\n\tif enc := v.Encode(); enc != \"\" {\n\t\tq = \"?\" + enc\n\t}\n")
			fmt.Fprintf(&b, "\tvar out Page[OntologyObject[%sProperties]]\n", target)
			fmt.Fprintf(&b, "\tif err := s.t.doJSON(ctx, \"query\", http.MethodGet, s.path(pk, \"links\", %s)+q, nil, nil, &out); err != nil {\n\t\treturn nil, err\n\t}\n\treturn &out, nil\n}\n", quote(nav))
		}
	}

	// InterfaceTypes.
	ifaces := sortedKeys(ont.InterfaceTypes)
	ifaceTypeOf := map[string]string{}
	for _, iname := range ifaces {
		it := ont.InterfaceTypes[iname]
		itn := goTypeName(iname)
		if seen[itn+"Properties"] != "" {
			itn = goTypeName("Interface" + goExportedIdent(iname))
		}
		seen[itn+"Properties"] = iname
		ifaceTypeOf[iname] = itn
		structTypes := map[string]string{}
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue
			}
			if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
				structTypes[pn] = "*" + emitGoStruct(&b, itn+goExportedIdent(pn), p.Fields, p.FieldOrder, seen, false)
			} else if p.Type.Base == spec.TArray && p.Type.Elem != nil && p.Type.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
				structTypes[pn] = "[]" + emitGoStruct(&b, itn+goExportedIdent(pn)+"Item", p.Fields, p.FieldOrder, seen, false)
			}
		}
		fmt.Fprintf(&b, "\n// %sProperties holds the shared properties of interface %s.\n", itn, iname)
		if dep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "//\n// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "type %sProperties struct {\n", itn)
		taken := map[string]bool{}
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue
			}
			fn := goFieldName(pn, taken)
			var ft string
			if st := structTypes[pn]; st != "" {
				ft = st
			} else {
				ft = goBaseType(p.Type, true)
			}
			fmt.Fprintf(&b, "\t%s %s `json:%s`\n", fn, ft, quote(pn+",omitempty"))
		}
		b.WriteString("}\n")
		fmt.Fprintf(&b, "\ntype %sObject = OntologyObject[%sProperties]\n", itn, itn)
	}

	// FunctionTypes.
	functions := sortedKeys(ont.FunctionTypes)
	fnTypeOf := map[string]string{}
	for _, fname := range functions {
		ft := ont.FunctionTypes[fname]
		fn := goTypeName("Fn" + goExportedIdent(fname))
		for seen[fn+"Params"] != "" {
			fn += "_"
		}
		seen[fn+"Params"] = fname
		fnTypeOf[fname] = fn

		type fparam struct {
			api, name, typ string
			required       bool
		}
		taken := map[string]bool{}
		var params []fparam
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			req := fp.Required && fp.Default == nil
			pt := goFunctionDataType(&b, fn+goExportedIdent(pn), fp.Type, fp.Fields, fp.FieldOrder, seen, req, true)
			params = append(params, fparam{api: pn, name: goFieldName(pn, taken), typ: pt, required: req})
		}
		outTyp := goFunctionDataType(&b, fn+"Output", ft.Output.Type, ft.Output.Fields, ft.Output.FieldOrder, seen, true, false)

		if dep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "\n// %sParams holds parameters for FunctionType %s.\n//\n// Deprecated: %s\n", fn, fname, strings.ReplaceAll(dep, "\n", " "))
		} else {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "type %sParams struct {\n", fn)
		for _, p := range params {
			omit := ""
			if !p.required {
				omit = ",omitempty"
			}
			fmt.Fprintf(&b, "\t%s %s `json:%s`\n", p.name, p.typ, quote(p.api+omit))
		}
		b.WriteString("}\n")
		if outTyp != fn+"Output" {
			fmt.Fprintf(&b, "\ntype %sOutput = %s\n", fn, outTyp)
		}
	}

	// ActionTypes.
	actions := sortedKeys(ont.ActionTypes)
	actTypeOf := map[string]string{}
	for _, name := range actions {
		at := ont.ActionTypes[name]
		an := goTypeName(name)
		for seen[an+"Params"] != "" {
			an += "_"
		}
		seen[an+"Params"] = name
		actTypeOf[name] = an

		type goActParam struct {
			api, name, typ string
			req            bool
		}
		taken := map[string]bool{}
		actParams := make([]goActParam, 0, len(at.ParamOrder))
		for _, pn := range at.ParamOrder {
			p := at.Parameters[pn]
			req := p.Required && p.Default == nil
			var ft string
			switch p.Type.Kind {
			case spec.KindObjectRef:
				if p.Type.Interface != "" {
					if req {
						ft = "ObjectRef"
					} else {
						ft = "*ObjectRef"
					}
				} else if req {
					ft = "string"
				} else {
					ft = "*string"
				}
			case spec.KindObjectRefList:
				if p.Type.Interface != "" {
					ft = "[]ObjectRef"
				} else {
					ft = "[]string"
				}
			case spec.KindObjectSet:
				if req {
					ft = "ObjectSetDef"
				} else {
					ft = "*ObjectSetDef"
				}
			default:
				tr := p.Type.ToTypeRef()
				if tr.Base == spec.TStruct && len(p.Fields) > 0 {
					st := emitGoStruct(&b, an+goExportedIdent(pn), p.Fields, p.FieldOrder, seen, true)
					if req {
						ft = st
					} else {
						ft = "*" + st
					}
				} else if tr.Base == spec.TArray && tr.Elem != nil && tr.Elem.Base == spec.TStruct && len(p.Fields) > 0 {
					st := emitGoStruct(&b, an+goExportedIdent(pn)+"Item", p.Fields, p.FieldOrder, seen, true)
					ft = "[]" + st
				} else {
					ft = goBaseType(tr, !req)
				}
			}
			actParams = append(actParams, goActParam{api: pn, name: goFieldName(pn, taken), typ: ft, req: req})
		}

		if dep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "\n// %sParams holds parameters for ActionType %s.\n//\n// Deprecated: %s\n", an, name, strings.ReplaceAll(dep, "\n", " "))
		} else {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "type %sParams struct {\n", an)
		for _, p := range actParams {
			omit := ""
			if !p.req {
				omit = ",omitempty"
			}
			fmt.Fprintf(&b, "\t%s %s `json:%s`\n", p.name, p.typ, quote(p.api+omit))
		}
		b.WriteString("}\n")
	}

	// Client aggregates.
	b.WriteString("\ntype ObjectsClient struct {\n")
	objField := map[string]string{}
	taken := map[string]bool{}
	for _, name := range types {
		f := goFieldName(name, taken)
		objField[name] = f
		ot := ont.ObjectTypes[name]
		if dep := deprecationNote(ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "\t// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "\t%s *%sSet\n", f, typeOf[name])
	}
	b.WriteString("}\n\ntype InterfacesClient struct {\n")
	ifaceField := map[string]string{}
	taken = map[string]bool{}
	for _, iname := range ifaces {
		f := goFieldName(iname, taken)
		ifaceField[iname] = f
		it := ont.InterfaceTypes[iname]
		if dep := deprecationNote(it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "\t// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "\t%s *InterfaceSet[%sProperties]\n", f, ifaceTypeOf[iname])
	}
	b.WriteString("}\n\ntype FunctionsClient struct {\n")
	fnField := map[string]string{}
	taken = map[string]bool{}
	for _, fname := range functions {
		f := goFieldName(fname, taken)
		fnField[fname] = f
		fn := fnTypeOf[fname]
		ft := ont.FunctionTypes[fname]
		if dep := deprecationNote(ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "\t// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "\t%s *QueryFunction[%sParams, %sOutput]\n", f, fn, fn)
	}
	b.WriteString("}\n\ntype ActionsClient struct {\n")
	actField := map[string]string{}
	taken = map[string]bool{}
	for _, name := range actions {
		f := goFieldName(name, taken)
		actField[name] = f
		at := ont.ActionTypes[name]
		if dep := deprecationNote(at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt); dep != "" {
			fmt.Fprintf(&b, "\t// Deprecated: %s\n", strings.ReplaceAll(dep, "\n", " "))
		}
		fmt.Fprintf(&b, "\t%s *Action[%sParams]\n", f, actTypeOf[name])
	}
	b.WriteString("}\n")
	agentField := map[string]string{}
	if len(agents) > 0 {
		b.WriteString("\ntype AgentsClient struct {\n")
		taken = map[string]bool{}
		for _, agName := range agents {
			f := goFieldName(agName, taken)
			agentField[agName] = f
			fmt.Fprintf(&b, "\t%s *TypedAgentClient\n", f)
		}
		b.WriteString("}\n")
	}
	b.WriteString(`
// Client is the strongly-typed Go OSDK client for this ontology.
type Client struct {
	t               *Transport
	Objects         ObjectsClient
	Interfaces      InterfacesClient
	ObjectSets      *ObjectSetClient
	SavedObjectSets *SavedObjectSetsClient
	TimeSeries      *TimeSeriesClient
	Scenarios       *ScenarioClient
	Approvals       *ApprovalClient
	Attachments      *AttachmentClient
	ActionRuns       *ActionRunsClient
	ActionJobs       *ActionJobsClient
	Cipher           *CipherClient
	ScheduledActions *ScheduledActionsClient
	Security         *SecurityClient
	Process          *ProcessClient
	EntityResolution *EntityResolutionClient
	Graph            *GraphClient
	Reports          *ReportsClient
`)
	if withMedia {
		b.WriteString("\tMediaSets       *MediaSetsClient\n\tMedia           *MediaSetsClient\n")
	}
	if len(agents) > 0 {
		b.WriteString("\tAgents          AgentsClient\n")
	}
	b.WriteString(`	Functions       FunctionsClient
	Actions         ActionsClient

	// EventSubscriptions consumes inbound CloudEvents 1.0 SSE and Pull/Ack streams.
	EventSubscriptions *EventSubscriptionsClient
}

func buildClient(t *Transport) *Client {
`)
	if withMedia {
		b.WriteString("\tmediaSets := &MediaSetsClient{t: t}\n")
	}
	b.WriteString(`	return &Client{
		t: t,
		Objects: ObjectsClient{
`)
	for _, name := range types {
		fmt.Fprintf(&b, "\t\t\t%s: &%sSet{ObjectSet: &ObjectSet[%sProperties]{t: t, Type: %s}},\n",
			objField[name], typeOf[name], typeOf[name], quote(name))
	}
	b.WriteString("\t\t},\n\t\tInterfaces: InterfacesClient{\n")
	for _, iname := range ifaces {
		fmt.Fprintf(&b, "\t\t\t%s: &InterfaceSet[%sProperties]{t: t, APIName: %s},\n",
			ifaceField[iname], ifaceTypeOf[iname], quote(iname))
	}
	b.WriteString("\t\t},\n\t\tObjectSets: &ObjectSetClient{t: t},\n\t\tSavedObjectSets: &SavedObjectSetsClient{t: t},\n\t\tTimeSeries: &TimeSeriesClient{t: t},\n\t\tScenarios: &ScenarioClient{t: t},\n\t\tApprovals: &ApprovalClient{t: t},\n\t\tAttachments: &AttachmentClient{t: t},\n\t\tActionRuns: &ActionRunsClient{t: t},\n\t\tActionJobs: &ActionJobsClient{t: t},\n\t\tCipher: &CipherClient{t: t},\n\t\tScheduledActions: &ScheduledActionsClient{t: t},\n\t\tSecurity: &SecurityClient{t: t},\n\t\tProcess: &ProcessClient{t: t},\n\t\tEntityResolution: &EntityResolutionClient{t: t},\n\t\tGraph: &GraphClient{t: t},\n\t\tReports: &ReportsClient{t: t},\n\t\tEventSubscriptions: &EventSubscriptionsClient{t: t},\n")
	if withMedia {
		b.WriteString("\t\tMediaSets: mediaSets,\n\t\tMedia: mediaSets,\n")
	}
	if len(agents) > 0 {
		b.WriteString("\t\tAgents: AgentsClient{\n")
		for _, agName := range agents {
			fmt.Fprintf(&b, "\t\t\t%s: &TypedAgentClient{t: t, APIName: %s},\n", agentField[agName], quote(agName))
		}
		b.WriteString("\t\t},\n")
	}
	b.WriteString("\t\tFunctions: FunctionsClient{\n")
	for _, fname := range functions {
		fn := fnTypeOf[fname]
		fmt.Fprintf(&b, "\t\t\t%s: &QueryFunction[%sParams, %sOutput]{t: t, APIName: %s},\n",
			fnField[fname], fn, fn, quote(fname))
	}
	b.WriteString("\t\t},\n\t\tActions: ActionsClient{\n")
	for _, name := range actions {
		fmt.Fprintf(&b, "\t\t\t%s: &Action[%sParams]{t: t, APIName: %s},\n",
			actField[name], actTypeOf[name], quote(name))
	}
	b.WriteString(`		},
	}
}

// ApplyBatch executes a heterogeneous cross-action batch (POST /actions/applyBatch) supporting {{$batch.<stepID>}}.
func (c *Client) ApplyBatch(ctx context.Context, requests []HeterogeneousBatchStep, opts ...BatchOptions) (*HeterogeneousBatchResult, error) {
	atomic := true
	if len(opts) > 0 {
		atomic = opts[0].Atomic
	}
	var out HeterogeneousBatchResult
	if err := c.t.doJSON(ctx, "action", http.MethodPost, "/actions/applyBatch", map[string]any{
		"atomic":   atomic,
		"requests": requests,
	}, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UndoAction reverts a previously committed action run by RID with optimistic concurrency checks.
func (c *Client) UndoAction(ctx context.Context, actionRID string, opts ...UndoActionOptions) (*UndoActionResult, error) {
	return c.ActionRuns.Undo(ctx, actionRID, opts...)
}

// ObjectsContext assembles a deterministic, permission-filtered, token-budgeted subgraph around anchor objects.
func (c *Client) ObjectsContext(ctx context.Context, req ContextRequest) (*ContextResult, error) {
	var out ContextResult
	if err := c.t.doJSON(ctx, "query", http.MethodPost, "/objects/context", req, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MultiObjectHybridSearch executes a global cross-type hybrid search across multiple or all search-capable types.
func (c *Client) MultiObjectHybridSearch(ctx context.Context, req MultiObjectHybridSearchRequest) (*SearchResultPage[map[string]any], error) {
	var out SearchResultPage[map[string]any]
	if err := c.t.doJSON(ctx, "query", http.MethodPost, "/objects/search/hybrid", req, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SuggestObjects executes security-trimmed prefix and fuzzy autocomplete across authorized object types or one scoped type.
func (c *Client) SuggestObjects(ctx context.Context, objectType string, req SuggestObjectsRequest) (*SuggestObjectsResult, error) {
	p := "/objects/suggest"
	if strings.TrimSpace(objectType) != "" {
		p = "/objects/" + url.PathEscape(objectType) + "/suggest"
	}
	var out SuggestObjectsResult
	if err := c.t.doJSON(ctx, "query", http.MethodPost, p, req, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WithScenario returns a client whose reads, function executions, and action applies run inside scenarioID.
func (c *Client) WithScenario(scenarioID string) *Client {
	return buildClient(c.t.withScenario(scenarioID))
}

// WithBranch returns a client whose reads and action applies target global branch (X-Onto-Branch).
func (c *Client) WithBranch(branch string) *Client {
	return buildClient(c.t.withBranch(branch))
}

// WithPurpose returns a client whose reads, reports, and action applies carry PBAC purpose header (X-Onto-Purpose).
func (c *Client) WithPurpose(purpose string) *Client {
	return buildClient(c.t.withPurpose(purpose))
}

// WithContext returns a client scoped to the specified scenarioID and/or branch headers.
func (c *Client) WithContext(scenarioID, branch string) *Client {
	return buildClient(c.t.withContext(scenarioID, branch))
}

// NewClient constructs a strongly-typed Go client for this ontology.
func NewClient(opts ClientOptions) *Client {
	if opts.ClientID == "" {
		opts.ClientID = DefaultClientID
	}
	return buildClient(newTransport(Ontology, opts))
}
`)

	formatted, err := format.Source(b.Bytes())
	if err != nil {
		return nil, fmt.Errorf("format generated Go SDK: %w\n%s", err, b.String())
	}
	return formatted, nil
}
