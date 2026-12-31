package codegen_test

import (
	"os"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/spec"
)

func TestFiveLanguageOSDKPolymorphicNarrowToAndSearchAround(t *testing.T) {
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("compile examples/ontology: %v", diags)
	}

	// 1. TypeScript SDK
	tsBytes, err := codegen.TypeScript(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsOut := string(tsBytes)
	for _, want := range []string{
		`{ narrowTo: { from: ObjectSetDef; objectType?: string; interfaceType?: string } }`,
		`narrowTo<NT extends Impl = Impl`,
		`narrowToInterface<NI extends string = string`,
		`searchAround<NT extends string = string`,
	} {
		if !strings.Contains(tsOut, want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	// 2. React SDK
	reactBytes, err := codegen.React(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	if len(reactBytes) == 0 {
		t.Errorf("React SDK output is empty")
	}
	reactPkg, err := codegen.ReactPackage(ont, codegen.Options{})
	if err != nil || len(reactPkg) == 0 {
		t.Fatalf("ReactPackage: %v", err)
	}

	// 3. Python SDK
	pyBytes, err := codegen.Python(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyOut := string(pyBytes)
	for _, want := range []string{
		`def narrow_to(self, object_type: Optional[str] = None, *, interface_type: Optional[str] = None) -> ObjectSetExpr:`,
		`def search_around(self, link: str, *, edge_where: Optional[Where[Any]] = None) -> ObjectSetExpr:`,
		`return ObjectSetExpr(self._t, {"narrowTo": node})`,
	} {
		if !strings.Contains(pyOut, want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	// 4. Java SDK
	javaBytes, err := codegen.Java(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaOut := string(javaBytes)
	for _, want := range []string{
		`public ObjectSetExpr narrowTo(String objectType)`,
		`public ObjectSetExpr narrowToInterface(String interfaceType)`,
		`m.put("narrowTo", nt);`,
	} {
		if !strings.Contains(javaOut, want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}

	// 5. Go SDK
	goBytes, err := codegen.Go(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goOut := string(goBytes)
	for _, want := range []string{
		`func (s *InterfaceSet[P]) SearchAround(link string, edgeWhere ...Where) *ObjectSetExpr`,
		`func (s *InterfaceSet[P]) NarrowTo(objectType string) *ObjectSetExpr`,
		`func (s *InterfaceSet[P]) NarrowToInterface(interfaceType string) *ObjectSetExpr`,
		`func (e *ObjectSetExpr) NarrowTo(objectType string) *ObjectSetExpr`,
		`func (e *ObjectSetExpr) NarrowToInterface(interfaceType string) *ObjectSetExpr`,
	} {
		if !strings.Contains(goOut, want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}
}
