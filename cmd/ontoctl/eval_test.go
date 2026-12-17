package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOntoctlEvalRunPassAndFailGate(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("ontology.yaml", `
ontology:
  apiName: demo_eval
  displayName: Demo Eval
`)
	mustWrite("object-types/ticket.yaml", `
objectType:
  apiName: Ticket
  displayName: Ticket
  primaryKey: id
  titleProperty: title
  properties:
    id: { type: string, required: true }
    title: string
`)
	mustWrite("function-types/classify.yaml", `
functionType:
  apiName: classifyTicket
  kind: llm
  displayName: Classify Ticket
  parameters:
    ticket: { type: objectRef<Ticket>, required: true }
  output:
    type: struct
    fields:
      priority: { type: string, required: true }
      confidence: { type: double, required: true }
  llm:
    promptVersion: v1
    prompt:
      template: "Classify {{ticket}}"
    allowedTools: [objects_get]
    replayFixtures:
      - match: { ticket: TK-1 }
        toolCalls:
          - tool: objects_get
            input: { objectType: Ticket, pk: TK-1 }
        output: { priority: P1, confidence: 0.95 }
`)
	mustWrite("evals/pass.yaml", `
evalSuite:
  name: classify-pass
  ontology: demo_eval
  targetName: classifyTicket
  cases:
    - id: p1-check
      parameters: { ticket: TK-1 }
      toolAssertions: { mustCall: [objects_get] }
      outputAssertions:
        exact: { priority: P1 }
        range: { confidence: { min: 0.9 } }
`)
	mustWrite("evals/fail.yaml", `
evalSuite:
  name: classify-fail
  ontology: demo_eval
  targetName: classifyTicket
  cases:
    - id: wrong-priority
      parameters: { ticket: TK-1 }
      outputAssertions:
        exact: { priority: P3 }
`)

	// Passing suite returns nil error.
	var out, errBuf bytes.Buffer
	cmd := newRootCmd(&out, &errBuf)
	cmd.SetArgs([]string{"eval", "run", filepath.Join(dir, "evals/pass.yaml"), "--ontology-dir", dir, "--mode", "replay"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected passing eval suite, got err=%v stderr=%s", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "[PASSED] classify-pass") {
		t.Fatalf("unexpected stdout:\n%s", out.String())
	}

	// Failing suite fails the pass-rate gate.
	out.Reset()
	errBuf.Reset()
	cmd2 := newRootCmd(&out, &errBuf)
	cmd2.SetArgs([]string{"eval", "run", filepath.Join(dir, "evals/fail.yaml"), "--ontology-dir", dir, "--mode", "replay", "--min-pass-rate", "1.0"})
	if err := cmd2.Execute(); err == nil {
		t.Fatalf("expected gate failure on failing eval suite, stdout=%s", out.String())
	}
}
