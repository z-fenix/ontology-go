package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/agent"
)

func TestOntoctlEvalMatrixLocalAndRemotePromote(t *testing.T) {
	ontDir := filepath.Join(t.TempDir(), "ont")
	evalDir := filepath.Join(t.TempDir(), "evals")
	if err := os.MkdirAll(ontDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(evalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"ontology.yaml": "ontology:\n  apiName: demo_eval\n  displayName: Demo Eval\n",
		"objects.yaml":  "objectTypes:\n  - apiName: Asset\n    primaryKey: assetId\n    titleProperty: assetId\n    properties:\n      assetId: { type: string, required: true }\n",
		"agents.yaml":   "agentTypes:\n  - apiName: assetHelper\n    displayName: Asset Helper\n    description: Helper\n    systemPrompt: Answer clearly.\n    capabilities:\n      objectTypes: [\"Asset\"]\n",
	} {
		if err := os.WriteFile(filepath.Join(ontDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	suiteYAML := `id: suite-demo-matrix
name: Demo Matrix Suite
ontology: demo_eval
targetKind: AGENT_TYPE
targetName: assetHelper
cases:
  - id: c1
    name: Basic query
    prompt: Describe demo_eval ontology
    expect:
      outputContains: ["demo_eval"]
`
	suitePath := filepath.Join(evalDir, "suite.yaml")
	if err := os.WriteFile(suitePath, []byte(suiteYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Standalone offline matrix execution with --json.
	var stdout, stderr bytes.Buffer
	cmd := newEvalCmd(&stdout, &stderr)
	cmd.SetArgs([]string{
		"matrix", suitePath,
		"--ontology-dir", ontDir,
		"--models", "deterministic_planner:ontology-planner-v1,deterministic_planner:ontology-planner-v2",
		"--prompts", "v1=Be concise,v2=Be detailed",
		"--mode", "replay",
		"--json",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl eval matrix local failed: %v stderr=%s", err, stderr.String())
	}
	var run agent.EvalMatrixRun
	if err := json.Unmarshal(stdout.Bytes(), &run); err != nil {
		t.Fatalf("decode matrix JSON: %v raw=%s", err, stdout.String())
	}
	if len(run.Cells) != 4 || run.RecommendedCell == nil {
		t.Fatalf("expected 4 matrix cells with RecommendedCell, got %+v", run)
	}

	// 2. Remote execution with --promote-winner calls /prompts/{id}/activate.
	var activatedPath string
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/matrix"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(agent.EvalMatrixRun{
				ID:           "mtx-1",
				Ontology:     "demo_eval",
				SuiteName:    "Demo Matrix Suite",
				ProviderMode: "replay",
				Cells: []agent.EvalMatrixCell{{
					CellID:           "cell-1",
					Provider:         "deterministic_planner",
					Model:            "ontology-planner-v1",
					PromptVersionID:  "pv-winner-1",
					PromptVersionTag: "v2",
					PassRate:         1.0,
					AvgScore:         0.95,
					IsParetoOptimal:  true,
				}},
				RecommendedCell: &agent.EvalMatrixCell{
					CellID:           "cell-1",
					PromptVersionID:  "pv-winner-1",
					PromptVersionTag: "v2",
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/activate"):
			activatedPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"activated":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer remoteSrv.Close()

	stdout.Reset()
	stderr.Reset()
	cmd2 := newEvalCmd(&stdout, &stderr)
	cmd2.SetArgs([]string{
		"matrix", "suite-demo-matrix",
		"--agent-url", remoteSrv.URL,
		"--models", "deterministic_planner:ontology-planner-v1",
		"--prompts", "pv-winner-1",
		"--mode", "replay",
		"--promote-winner",
	})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("ontoctl eval matrix remote failed: %v stderr=%s", err, stderr.String())
	}
	if activatedPath != "/api/v1/agent/prompts/pv-winner-1/activate" {
		t.Fatalf("expected promote-winner to activate /api/v1/agent/prompts/pv-winner-1/activate, got %q", activatedPath)
	}
	if !strings.Contains(stdout.String(), "RECOMMENDED") {
		t.Fatalf("expected table output with RECOMMENDED marker, got:\n%s", stdout.String())
	}
}
