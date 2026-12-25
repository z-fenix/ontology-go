package codegen_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/spec"
)

func TestFiveLanguageOSDKMediaReferenceGeneration(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: media_ops
  displayName: Media Ops
`)},
		"object-types/inspection.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Inspection
  displayName: Inspection
  primaryKey: id
  titleProperty: title
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
    manualReference:
      type: mediaReference
      mediaConstraint:
        allowedMediaSets: [maintenance_manuals]
        acceptMimeTypes: ["application/pdf", "image/*"]
    evidenceList:
      type: array<mediaReference>
`)},
		"action-types/attach.yaml": &fstest.MapFile{Data: []byte(`actionType:
  apiName: attachManual
  parameters:
    inspection: { type: objectRef<Inspection>, required: true }
    manual: { type: mediaReference, required: true }
  rules:
    - modifyObject:
        object: "{{inspection}}"
        set:
          manualReference: "{{manual}}"
`)},
	}
	files, loadDiags := spec.LoadFS(fsys, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("load inline ontology: %v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile inline ontology: %v", diags)
	}

	tsOut, err := codegen.TypeScript(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("TypeScript codegen: %v", err)
	}
	for _, want := range []string{"export interface MediaReference {", "manualReference: MediaReference | null;", "evidenceList: MediaReference[] | null;", "mediaReferenceMetadata("} {
		if !strings.Contains(string(tsOut), want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	reactOut, err := codegen.React(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("React codegen: %v", err)
	}
	if len(reactOut) == 0 {
		t.Errorf("React SDK output is empty")
	}

	pyOut, err := codegen.Python(ont, codegen.Options{})
	if err != nil {
		t.Fatalf("Python codegen: %v", err)
	}
	for _, want := range []string{"class MediaReference(", "manualReference: Optional[MediaReference]", "def media_reference_metadata("} {
		if !strings.Contains(string(pyOut), want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	goOut, err := codegen.Go(ont, codegen.Options{GoPackage: "mediaops"})
	if err != nil {
		t.Fatalf("Go codegen: %v", err)
	}
	for _, want := range []string{"type MediaReference struct {", "ManualReference *MediaReference", "func (s *ObjectSet[P]) MediaReferenceMetadata("} {
		if !strings.Contains(string(goOut), want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}

	javaOut, err := codegen.Java(ont, codegen.Options{JavaPackage: "com.acme.mediaops"})
	if err != nil {
		t.Fatalf("Java codegen: %v", err)
	}
	for _, want := range []string{"public record MediaReference(", "MediaReference.fromJson", "Json.mediaRefList", "mediaReferenceMetadata("} {
		if !strings.Contains(string(javaOut), want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}
}
