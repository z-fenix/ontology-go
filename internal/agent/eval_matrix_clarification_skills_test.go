package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func buildRichAgentTestOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName:     "mro",
		DisplayName: "MRO",
		Version:     3,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				DisplayName:   "Work Order",
				PrimaryKey:    "woId",
				TitleProperty: "summary",
				Properties: map[string]*spec.Property{
					"woId":    {APIName: "woId", Type: spec.TypeRef{Base: spec.TString}},
					"summary": {APIName: "summary", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
		ImportedObjectTypes: map[string]*spec.ImportedObjectType{
			"sup.Supplier": {
				Ontology:      "suppliers_core",
				Alias:         "sup",
				APIName:       "Supplier",
				PrimaryKey:    "supplierId",
				TitleProperty: "name",
			},
		},
		SkillTypes: map[string]*spec.SkillType{
			"hydraulicTriage": {
				APIName:     "hydraulicTriage",
				DisplayName: "Hydraulic Triage SOP",
				Description: "Ontology-defined hydraulic inspection procedure.",
				Triggers:    []string{"hydraulic", "pressure"},
				Steps: []spec.SkillStep{
					{ID: "step1", Title: "Check WorkOrder", Instruction: "Verify hydraulic WorkOrder status before dispatching."},
				},
			},
		},
		AgentTypes: map[string]*spec.AgentType{
			"maintenanceCopilot": {
				APIName:        "maintenanceCopilot",
				DisplayName:    "Maintenance Copilot",
				SystemPrompt:   "Always cite grounded object RIDs.",
				PermissionMode: "default",
				Capabilities: spec.AgentCapabilities{
					ObjectTypes: []string{"WorkOrder", "sup.Supplier"},
					Skills:      []string{"hydraulicTriage"},
				},
			},
		},
	}
}

type matrixTestOntSource struct{ ont *spec.CompiledOntology }

func (s matrixTestOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestMergeOntologySkillsAndFederatedCitationVerification(t *testing.T) {
	ont := buildRichAgentTestOntology()

	// Create two disk SKILL.md files: one colliding with ontology skill "hydraulicTriage", one disk-only "legacyChecklist".
	skillDir := t.TempDir()
	for name, md := range map[string]string{
		"hydraulicTriage": "---\nname: hydraulicTriage\ndescription: Old disk version\nontologies: [mro]\n---\ndisk body\n",
		"legacyChecklist": "---\nname: legacyChecklist\ndescription: Disk fallback SOP\nontologies: [mro]\n---\nlegacy body\n",
	} {
		sub := filepath.Join(skillDir, name)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "SKILL.md"), []byte(md), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	diskSkills := NewSkillRegistry(skillDir)

	merged := MergeOntologySkills(ont, nil, diskSkills)
	var foundOnt, foundDisk bool
	for _, sk := range merged {
		if sk.Name == "hydraulicTriage" {
			foundOnt = true
			if sk.Source != "ontology" {
				t.Fatalf("expected ontology skill to win on collision, got %+v", sk)
			}
		}
		if sk.Name == "legacyChecklist" && sk.Source == "disk" {
			foundDisk = true
		}
	}
	if !foundOnt || !foundDisk {
		t.Fatalf("expected both merged ontology & disk skills, got %+v", merged)
	}
	loaded, ok := LoadSkillForSession(ont, nil, diskSkills, "hydraulicTriage")
	if !ok || loaded.Source != "ontology" || !strings.Contains(loaded.Body, "Verify hydraulic WorkOrder") {
		t.Fatalf("expected LoadSkillForSession to load ontology SOP body, got ok=%v sk=%+v", ok, loaded)
	}

	// Federated citation verification: zero DB probes, accepts alias & target ontology RIDs, rejects hallucinated ones.
	allowed := NewAllowedCitationSet()
	allowed.AddObject("WorkOrder", "WO-1001")
	allowed.AddFederatedObject("suppliers_core", "sup", "Supplier", "SUP-42")

	okText := "See [WorkOrder](ri.object.mro.WorkOrder.WO-1001) and [Supplier](ri.object.suppliers_core.Supplier.SUP-42) via alias ri.object.sup.Supplier.SUP-42."
	_, _, verOk, blockOk := VerifyAndApplyCitationPolicy(spec.CitationPolicyBlockOnUnverified, okText, nil, allowed)
	if blockOk != nil || len(verOk.Unverified) != 0 || len(verOk.Verified) != 3 {
		t.Fatalf("expected all 3 grounded local+federated citations verified, got rep=%+v err=%v", verOk, blockOk)
	}

	badText := "Fabricated ref ri.object.suppliers_core.Supplier.SUP-9999 should be rejected."
	_, _, verBad, blockBad := VerifyAndApplyCitationPolicy(spec.CitationPolicyBlockOnUnverified, badText, nil, allowed)
	if blockBad == nil || len(verBad.Unverified) != 1 || verBad.Unverified[0].Raw != "ri.object.suppliers_core.Supplier.SUP-9999" {
		t.Fatalf("expected unverified federated RID blocked, got rep=%+v err=%v", verBad, blockBad)
	}
}

func TestEvalMatrixBoundsStrictLive503AndParetoReplay(t *testing.T) {
	ont := buildRichAgentTestOntology()
	store := NewMemoryStore()
	rt := NewRuntime(store, matrixTestOntSource{ont: ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	caller := Caller{ID: "alice", OrgID: "default", Kind: "USER", Groups: []string{"sys_admin"}}

	suite := EvalSuite{
		ID:         "suite-mro-matrix",
		OrgID:      "default",
		Name:       "MRO Matrix Suite",
		Ontology:   "mro",
		TargetKind: "AGENT_TYPE",
		TargetName: "maintenanceCopilot",
		Cases: []EvalCase{
			{
				ID:          "case_1",
				Description: "Overview query",
				Prompt:      "List current work orders",
			},
		},
	}

	// 1. Over-limit matrix (4 models x 4 prompts = 16 > 12) -> 422 EVAL_MATRIX_LIMIT_EXCEEDED.
	_, err := rt.RunEvalMatrix(context.Background(), caller, suite, EvalMatrixRequest{
		ProviderMode: ProviderModeReplay,
		Models: []EvalMatrixModelSpec{
			{Model: "m1"}, {Model: "m2"}, {Model: "m3"}, {Model: "m4"},
		},
		PromptVersions: []EvalMatrixPromptSpec{
			{VersionTag: "p1", SystemPrompt: "a"}, {VersionTag: "p2", SystemPrompt: "b"},
			{VersionTag: "p3", SystemPrompt: "c"}, {VersionTag: "p4", SystemPrompt: "d"},
		},
	})
	var lerr *LogicError
	if err == nil || !errorsAsLogic(err, &lerr) || lerr.Code != "EVAL_MATRIX_LIMIT_EXCEEDED" || lerr.Status != http.StatusBadRequest {
		t.Fatalf("expected 400 EVAL_MATRIX_LIMIT_EXCEEDED, got %v", err)
	}

	// 2. Strict live mode without LLM provider key -> fail-closed 503.
	_, liveErr := rt.RunEvalMatrix(context.Background(), caller, suite, EvalMatrixRequest{
		ProviderMode: ProviderModeLive,
		Models:       []EvalMatrixModelSpec{{Provider: "openai", Model: "gpt-4o"}},
		PromptVersions: []EvalMatrixPromptSpec{
			{VersionTag: "v1", SystemPrompt: "Concise"},
		},
	})
	if liveErr == nil || !errorsAsLogic(liveErr, &lerr) || lerr.Status != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 fail-closed in live mode without key, got %v", liveErr)
	}

	// 3. Replay 2x2 matrix -> 4 cells, Pareto frontier computed, RecommendedCell selected, persisted in MemoryEvalStore.
	run, err := rt.RunEvalMatrix(context.Background(), caller, suite, EvalMatrixRequest{
		ProviderMode: ProviderModeReplay,
		Models: []EvalMatrixModelSpec{
			{Provider: "deterministic_planner", Model: "ontology-planner-v1"},
			{Provider: "deterministic_planner", Model: "ontology-planner-v1-fast"},
		},
		PromptVersions: []EvalMatrixPromptSpec{
			{VersionTag: "v1", SystemPrompt: "Be concise."},
			{VersionTag: "v2", SystemPrompt: "Be thorough and structured."},
		},
	})
	if err != nil {
		t.Fatalf("replay matrix failed: %v", err)
	}
	if len(run.Cells) != 4 || len(run.ParetoFrontier) == 0 || run.RecommendedCell == nil {
		t.Fatalf("unexpected matrix result: cells=%d pareto=%v rec=%+v", len(run.Cells), run.ParetoFrontier, run.RecommendedCell)
	}

	// Persisted & retrievable via HTTP endpoints.
	h := &Handler{Runtime: rt}
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/agent/evals/matrix-runs?ontology=mro", nil)
	reqList.Header.Set("X-Actor", "alice")
	reqList.Header.Set("X-Actor-Groups", "sys_admin")
	recList := httptest.NewRecorder()
	h.Routes().ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), run.ID) {
		t.Fatalf("list matrix-runs status=%d body=%s", recList.Code, recList.Body.String())
	}
}

func TestInSessionAskClarificationSuspendValidateAndResume(t *testing.T) {
	ont := buildRichAgentTestOntology()
	store := NewMemoryStore()
	rt := NewRuntime(store, matrixTestOntSource{ont: ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	h := &Handler{Runtime: rt}
	ctx := tenant.WithOrg(context.Background(), "default")
	caller := Caller{ID: "alice", OrgID: "default", Kind: "USER"}

	sess, err := rt.CreateSession(ctx, caller, CreateSessionInput{
		Ontology:       "mro",
		PermissionMode: ModeDefault,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Send message that triggers DeterministicPlanner's ask_clarification tool -> session suspends in WAITING_CLARIFICATION.
	_, err = rt.SendMessage(ctx, caller, sess.SessionID, "Please clarify missing parameters before running action", "", "", "", false)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	reloaded, err := store.GetSession(ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if reloaded.Status != SessionWaitingClarification || reloaded.PendingClarification == nil {
		t.Fatalf("expected WAITING_CLARIFICATION with PendingClarification, got status=%s pending=%+v", reloaded.Status, reloaded.PendingClarification)
	}
	clarID := reloaded.PendingClarification.ClarificationID

	// 2. Non-owner bob cannot answer alice's clarification -> 403.
	bobBody, _ := json.Marshal(map[string]any{
		"clarificationId": clarID,
		"answers":         map[string]any{"priority": "HIGH", "justification": "urgent"},
		"sync":            true,
	})
	reqBob := httptest.NewRequest(http.MethodPost, "/api/v1/agent/sessions/"+sess.SessionID+"/clarify", bytes.NewReader(bobBody))
	reqBob.Header.Set("X-Actor", "bob")
	recBob := httptest.NewRecorder()
	h.Routes().ServeHTTP(recBob, reqBob)
	if recBob.Code != http.StatusForbidden {
		t.Fatalf("non-owner clarify status=%d, want 403 (body=%s)", recBob.Code, recBob.Body.String())
	}

	// 3. Invalid enum / missing required field -> 422 CLARIFICATION_VALIDATION_FAILED.
	badBody, _ := json.Marshal(map[string]any{
		"clarificationId": clarID,
		"answers":         map[string]any{"priority": "INVALID_TIER"},
		"sync":            true,
	})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/agent/sessions/"+sess.SessionID+"/clarify", bytes.NewReader(badBody))
	reqBad.Header.Set("X-Actor", "alice")
	recBad := httptest.NewRecorder()
	h.Routes().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnprocessableEntity || !strings.Contains(recBad.Body.String(), "CLARIFICATION_VALIDATION_FAILED") {
		t.Fatalf("expected 422 CLARIFICATION_VALIDATION_FAILED, got %d %s", recBad.Code, recBad.Body.String())
	}

	// 4. Valid answers -> resumes session and clears PendingClarification.
	okBody, _ := json.Marshal(map[string]any{
		"clarificationId": clarID,
		"answers":         map[string]any{"priority": "HIGH", "justification": "AOG hydraulic leak"},
		"sync":            true,
	})
	reqOk := httptest.NewRequest(http.MethodPost, "/api/v1/agent/sessions/"+sess.SessionID+"/clarify", bytes.NewReader(okBody))
	reqOk.Header.Set("X-Actor", "alice")
	recOk := httptest.NewRecorder()
	h.Routes().ServeHTTP(recOk, reqOk)
	if recOk.Code != http.StatusOK {
		t.Fatalf("valid clarify status=%d body=%s", recOk.Code, recOk.Body.String())
	}
	after, _ := store.GetSession(ctx, sess.SessionID)
	if (after.Status != SessionCompleted && after.Status != SessionIdle) || after.PendingClarification != nil {
		t.Fatalf("expected resumed session COMPLETED/IDLE with nil PendingClarification, got status=%s pending=%+v", after.Status, after.PendingClarification)
	}
	if !strings.Contains(recOk.Body.String(), "AOG hydraulic leak") {
		t.Fatalf("expected resumed answer to include supplied clarification value, got %s", recOk.Body.String())
	}
}
