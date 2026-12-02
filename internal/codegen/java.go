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
	case "Name", "Params", "OntologyException", "Json", "Where", "OrderBy", "Metric", "OntologyObject", "Page", "AggregateGroup",
		"AggregateResult", "ObjectRef", "ActionResult", "BatchItem", "ClientOptions", "Transport", "Conv", "ObjectSet", "Action",
		"ObjectSets", "Actions", "Client", "Map", "List", "String", "Object", "Optional", "Long", "Double", "Boolean":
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
	case spec.TString, spec.TAttachment, spec.TDecimal, spec.TDate, spec.TTimestamp:
		return "String", "Json.str"
	case spec.TInteger, spec.TLong:
		return "Long", "Json.lng"
	case spec.TDouble:
		return "Double", "Json.dbl"
	case spec.TBoolean:
		return "Boolean", "Json.bool"
	case spec.TArray:
		if t.Elem != nil {
			switch t.Elem.Base {
			case spec.TString, spec.TAttachment, spec.TDecimal, spec.TDate, spec.TTimestamp:
				return "List<String>", "Json.strList"
			case spec.TInteger, spec.TLong:
				return "List<Long>", "Json.lngList"
			case spec.TDouble:
				return "List<Double>", "Json.dblList"
			}
		}
		return "List<Object>", "Json.anyList"
	case spec.TVector:
		return "List<Double>", "Json.dblList"
	}
	return "Map<String, Object>", "Json.anyObj"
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
	if opts.Header != "" {
		fmt.Fprintf(&b, "// %s\n", strings.ReplaceAll(opts.Header, "\n", " "))
	}
	fmt.Fprintf(&b, "package %s;\n\n", pkg)
	for _, imp := range []string{
		"java.io.IOException", "java.net.URI", "java.net.URLEncoder", "java.net.http.HttpClient", "java.net.http.HttpRequest",
		"java.net.http.HttpResponse", "java.nio.charset.StandardCharsets", "java.time.Duration", "java.util.ArrayList",
		"java.util.Collection", "java.util.Iterator", "java.util.LinkedHashMap", "java.util.List", "java.util.Map",
		"java.util.NoSuchElementException", "java.util.Optional", "java.util.function.Function", "java.util.function.Supplier",
	} {
		fmt.Fprintf(&b, "import %s;\n", imp)
	}
	fmt.Fprintf(&b, "\n/** Typed client for ontology %s (query-service and action-service). */\n", javaDoc(ont.APIName))
	fmt.Fprintf(&b, "public final class %s {\n", cls)
	fmt.Fprintf(&b, "    private %s() {\n    }\n\n", cls)
	fmt.Fprintf(&b, "    public static final String ONTOLOGY = %s;\n", javaString(ont.APIName))
	fmt.Fprintf(&b, "    public static final long ONTOLOGY_VERSION = %dL;\n", ont.Version)
	fmt.Fprintf(&b, "    public static final String ONTOLOGY_CHECKSUM = %s;\n\n", javaString(ont.Checksum))
	b.WriteString(runtimeJava)
	b.WriteString("\n    // -----------------------------------------------------------------------\n")
	b.WriteString("    // Ontology types\n")
	b.WriteString("    // -----------------------------------------------------------------------\n")

	types := sortedKeys(ont.ObjectTypes)
	classOf := map[string]string{}
	seen := map[string]string{cls: "(outer class)"}
	for _, name := range types {
		cn := javaClassName(name)
		for _, suffix := range []string{"Field", "Link", "Properties", "Set"} {
			if prev, dup := seen[cn+suffix]; dup {
				return nil, fmt.Errorf("object types %q and %q map to the same Java name %q", prev, name, cn+suffix)
			}
			seen[cn+suffix] = name
		}
		classOf[name] = cn
	}

	enum := func(typeName, doc string, names []string) {
		fmt.Fprintf(&b, "\n    /** %s */\n", doc)
		fmt.Fprintf(&b, "    public enum %s implements Name {\n", typeName)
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

	for _, name := range types {
		cn := classOf[name]
		ot := ont.ObjectTypes[name]
		var fields []string
		for _, pn := range ot.PropertyOrder {
			if ot.Properties[pn].Type.Base != spec.TVector {
				fields = append(fields, pn)
			}
		}
		enum(cn+"Field", javaDoc("Properties of "+name+"."), fields)
		enum(cn+"Link", javaDoc("Navigation names of "+name+"."), ont.NavigationNames(name))

		fmt.Fprintf(&b, "\n    /** %s */\n", javaDoc(ot.DisplayName, "Primary key: "+ot.PrimaryKey+".", "Hidden properties are null."))
		fmt.Fprintf(&b, "    public record %sProperties(", cn)
		taken := map[string]bool{}
		type jf struct{ api, name, typ, conv string }
		var jfs []jf
		for _, pn := range fields {
			p := ot.Properties[pn]
			n := javaName(pn, taken)
			taken[n] = true
			typ, conv := javaType(p.Type)
			jfs = append(jfs, jf{pn, n, typ, conv})
		}
		for i, f := range jfs {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "\n            %s %s", f.typ, f.name)
		}
		b.WriteString(") {\n\n")
		fmt.Fprintf(&b, "        static %sProperties fromJson(Map<String, Object> m) {\n", cn)
		fmt.Fprintf(&b, "            return new %sProperties(", cn)
		for i, f := range jfs {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, "\n                    %s(m.get(%s))", f.conv, javaString(f.api))
		}
		b.WriteString(");\n        }\n    }\n")
	}

	for _, name := range types {
		cn := classOf[name]
		fmt.Fprintf(&b, "\n    /** %s */\n", javaDoc("Object set of "+name+"."))
		fmt.Fprintf(&b, "    public static final class %sSet extends ObjectSet<%sProperties, %sField, %sLink> {\n", cn, cn, cn, cn)
		fmt.Fprintf(&b, "        %sSet(Transport t) {\n            super(t, %s, %sProperties::fromJson);\n        }\n", cn, javaString(name), cn)
		taken := map[string]bool{"links": true, "linksOf": true}
		for _, nav := range ont.NavigationNames(name) {
			n, ok := ont.Navigate(name, nav)
			if !ok || classOf[n.Target] == "" {
				continue
			}
			target := classOf[n.Target]
			mname := javaName("links"+strings.ToUpper(nav[:1])+nav[1:], taken)
			taken[mname] = true
			fmt.Fprintf(&b, "\n        /** %s */\n", javaDoc(n.Target+" objects linked through "+nav+"."))
			fmt.Fprintf(&b, "        public Page<OntologyObject<%sProperties>> %s(String pk) {\n", target, mname)
			fmt.Fprintf(&b, "            return linksOf(pk, %s, %sProperties::fromJson, null);\n        }\n", javaString(nav), target)
		}
		b.WriteString("    }\n")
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
		}
		var params []jp
		for _, pn := range at.ParamOrder {
			p := at.Parameters[pn]
			var typ string
			switch p.Type.Kind {
			case spec.KindObjectRef:
				typ = "String"
			case spec.KindObjectRefList:
				typ = "List<String>"
			default:
				typ, _ = javaType(spec.TypeRef{Base: p.Type.Base})
			}
			n := javaName(pn, taken)
			taken[n] = true
			params = append(params, jp{api: pn, name: n, typ: typ, required: p.Required && p.Default == nil})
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
		fmt.Fprintf(&b, "\n    /** %s */\n", doc)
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
			fmt.Fprintf(&b, "            if (%s != null) {\n                m.put(%s, %s);\n            }\n", p.name, javaString(p.api), p.name)
		}
		b.WriteString("            return m;\n        }\n    }\n")
		fmt.Fprintf(&b, "\n    /** %s */\n", javaDoc(lines...))
		fmt.Fprintf(&b, "    public static final class %sAction extends Action<%sParams> {\n", an, an)
		fmt.Fprintf(&b, "        %sAction(Transport t) {\n            super(t, %s);\n        }\n    }\n", an, javaString(name))
	}

	b.WriteString("\n    /** Object sets by object type. */\n    public static final class ObjectSets {\n")
	taken := map[string]bool{}
	attrOf := map[string]string{}
	for _, name := range types {
		a := javaName(name, taken)
		taken[a] = true
		attrOf[name] = a
		fmt.Fprintf(&b, "        public final %sSet %s;\n", classOf[name], a)
	}
	b.WriteString("\n        ObjectSets(Transport t) {\n")
	for _, name := range types {
		fmt.Fprintf(&b, "            this.%s = new %sSet(t);\n", attrOf[name], classOf[name])
	}
	b.WriteString("        }\n    }\n")

	b.WriteString("\n    /** Actions by action type. */\n    public static final class Actions {\n")
	taken = map[string]bool{}
	attrOf = map[string]string{}
	for _, name := range actions {
		a := javaName(name, taken)
		taken[a] = true
		attrOf[name] = a
		fmt.Fprintf(&b, "        public final %sAction %s;\n", actionClass[name], a)
	}
	b.WriteString("\n        Actions(Transport t) {\n")
	for _, name := range actions {
		fmt.Fprintf(&b, "            this.%s = new %sAction(t);\n", attrOf[name], actionClass[name])
	}
	b.WriteString("        }\n    }\n")

	b.WriteString(`
    /** Typed client: objects.<ObjectType> and actions.<actionType>. */
    public static final class Client {
        public final ObjectSets objects;
        public final Actions actions;

        Client(Transport t) {
            this.objects = new ObjectSets(t);
            this.actions = new Actions(t);
        }
    }

    /** Creates a client. */
    public static Client create(ClientOptions options) {
        return new Client(new Transport(ONTOLOGY, options));
    }
}
`)
	return b.Bytes(), nil
}
