package codegen

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestFiveLanguageSDKBatchReportsClarifyEdgeWhereAndPurposeParity(t *testing.T) {
	ont := example(t)
	// Add a sample AgentType so agent clarify generation is verified across all 5 languages.
	if len(ont.AgentTypes) == 0 {
		ont.AgentTypes = map[string]*spec.AgentType{
			"triageCopilot": {
				APIName:        "triageCopilot",
				DisplayName:    "Triage Copilot",
				PermissionMode: "default",
				SystemPrompt:   "Assist engineers.",
			},
		}
	}

	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsOut)
	for _, want := range []string{
		"export function batchRef(",
		"applyBatch(requests: HeterogeneousBatchStep[], opts?: BatchApplyOptions)",
		"readonly reports: ReportsClient;",
		"generateDossiers(reportId: string",
		"withPurpose(purpose: string): OntologyClient;",
		`"X-Onto-Purpose"`,
		"edgeWhere?: Where<string>",
		"clarify(",
		"/clarify",
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	reactOut, err := React(ont, Options{ClientImportPath: "./mro"})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	reactStr := string(reactOut)
	for _, want := range []string{
		"export function useBatchActions(",
		"export function useMultiObjectHybridSearch(",
		"export function useReportRender(",
		"overridePurpose?: string",
		"purpose?: string;",
		"generateDossiers:",
	} {
		if !strings.Contains(reactStr, want) {
			t.Errorf("React SDK missing %q", want)
		}
	}

	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyOut)
	for _, want := range []string{
		"def batch_ref(step_id: str",
		"def apply_batch(self, requests:",
		"class ReportsAPI:",
		"def generate_dossiers(",
		"def with_purpose(self, purpose: str) -> OntologyClient:",
		`"X-Onto-Purpose"`,
		"edge_where: Optional[Where[Any]] = None",
		"def clarify(self, session_id: str, clarification_id: str",
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	javaOut, err := Java(ont, Options{JavaClass: "MroOntology"})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaOut)
	for _, want := range []string{
		"public static String batchRef(String stepId)",
		"public Map<String, Object> applyBatch(List<HeterogeneousBatchStep> requests, boolean atomic)",
		"public static final class ReportsApi",
		"public Map<String, Object> generateDossiers(",
		"public Client withPurpose(String purpose)",
		`"X-Onto-Purpose"`,
		"public ObjectSetExpr searchAround(String link, Where<?> edgeWhere)",
		"public AgentSendResult clarify(String sessionId, String clarificationId",
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}

	goOut, err := Go(ont, Options{GoPackage: "mro"})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goOut)
	for _, want := range []string{
		"func BatchRef(stepID string, field ...string) string",
		"func (c *Client) ApplyBatch(",
		"type ReportsClient struct",
		"func (c *ReportsClient) GenerateDossiers(",
		"func (c *Client) WithPurpose(purpose string) *Client",
		`"X-Onto-Purpose"`,
		"func (e *ObjectSetExpr) SearchAround(link string, edgeWhere ...Where) *ObjectSetExpr",
		"func (a *TypedAgentClient) Clarify(",
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}
}
