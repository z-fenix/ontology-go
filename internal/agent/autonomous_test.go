package agent

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestDomainMemoryPromptABCompareAndAutonomousRunner(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	caller := Caller{ID: "alice", OrgID: "default", Kind: "USER", Groups: []string{"sys_admin"}}

	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"Aircraft": {APIName: "Aircraft", PrimaryKey: "tailNumber", Properties: map[string]*spec.Property{"tailNumber": {APIName: "tailNumber", Type: spec.TypeRef{Base: spec.TString}}}},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"triageEngineAnomaly": {
				APIName: "triageEngineAnomaly",
				Kind:    spec.FunctionKindLLM,
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"severity": {APIName: "severity", Type: spec.TypeRef{Base: spec.TString}, Required: true},
						"summary":  {APIName: "summary", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					},
				},
				LLM: &spec.LLMFunctionSpec{
					Prompt: spec.LLMPromptSpec{
						Template: "Triage engine anomaly for {{tail}}",
					},
				},
			},
		},
		Automations: map[string]*spec.AutomationType{
			"egtAutonomousTriage": {
				APIName: "egtAutonomousTriage",
				Enabled: true,
				Effect: &spec.AutomationEffect{
					AgentTask: &spec.AutomationAgentTask{
						Prompt:        "Analyze EGT anomaly for aircraft {{pk}} in read-only mode.",
						GuardrailMode: "READ_ONLY",
						MaxTurns:      3,
						SaveMemory:    true,
					},
				},
			},
		},
	}

	rt := NewRuntime(NewMemoryStore(), staticOntSource{ont: ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	rt.Embedder = &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic, Dim: 1024}

	// 1. Domain Memory upsert & pgvector-style cosine recall
	emb, _, err := rt.Embedder.Resolve(media.EmbeddingModeDeterministic)
	if err != nil {
		t.Fatalf("resolve embedder: %v", err)
	}
	v1, _ := emb.Embed(ctx, []string{"CFM56-7B EGT overheat above 650C requires borescope inspection"})
	_, err = rt.DomainGov.UpsertDomainMemory(ctx, DomainMemory{
		Ontology: "mro", ObjectType: "Aircraft", ObjectPK: "9V-SKA",
		Title: "CFM56 EGT 650C 排故经验", Content: "CFM56-7B EGT overheat above 650C requires borescope inspection",
		Tags: []string{"egt", "engine"}, CreatedBy: "alice",
	}, v1[0])
	if err != nil {
		t.Fatalf("UpsertDomainMemory: %v", err)
	}
	qv, _ := emb.Embed(ctx, []string{"EGT overheat 650C borescope"})
	hits, err := rt.DomainGov.SearchDomainMemories(ctx, "mro", "EGT overheat", QueryVector{Values: qv[0], Mode: "deterministic"}, "", "", 5)
	if err != nil || len(hits) != 1 || hits[0].ObjectPK != "9V-SKA" {
		t.Fatalf("SearchDomainMemories unexpected: hits=%+v err=%v", hits, err)
	}

	// 2. Prompt Version A/B Compare on EvalSuite (replay mode)
	pvA, _ := rt.DomainGov.UpsertPromptVersion(ctx, PromptVersion{
		Ontology: "mro", FunctionName: "triageEngineAnomaly", VersionTag: "v1-base",
		PromptTemplate: "Basic triage {{tail}}", CreatedBy: "alice",
	})
	pvB, _ := rt.DomainGov.UpsertPromptVersion(ctx, PromptVersion{
		Ontology: "mro", FunctionName: "triageEngineAnomaly", VersionTag: "v2-strict",
		PromptTemplate: "Strict structured JSON triage {{tail}}", CreatedBy: "alice",
	})
	suite := EvalSuite{
		Ontology:   "mro",
		Name:       "engine_triage_suite",
		TargetName: "triageEngineAnomaly",
		Cases: []EvalCase{
			{
				ID:         "c1",
				Parameters: map[string]any{"tail": "9V-SKA"},
				ReplayFixture: &spec.LLMReplayFixture{
					Output: map[string]any{"severity": "CRITICAL", "summary": "EGT exceeded 650C threshold"},
				},
				OutputAssertions: &OutputAssertions{
					Exact: map[string]any{"severity": "CRITICAL"},
				},
			},
		},
	}
	cmp, err := rt.ComparePromptVersions(ctx, caller, suite, *pvA, *pvB, ProviderModeReplay, "")
	if err != nil {
		t.Fatalf("ComparePromptVersions: %v", err)
	}
	if cmp.RunA.PassedCases != 1 || cmp.RunB.PassedCases != 1 || len(cmp.CaseDiffs) != 1 {
		t.Fatalf("unexpected Prompt A/B result: %+v", cmp)
	}

	// 3. Autonomous Agent execution under READ_ONLY guardrail + SaveMemory distillation
	run, err := rt.ExecuteAutonomousTask(ctx, caller, AutonomousRunRequest{
		Ontology:       "mro",
		AutomationName: "egtAutonomousTriage",
		TriggerKind:    "TIMESERIES",
		ObjectType:     "Aircraft",
		ObjectPK:       "9V-SKA",
	})
	if err != nil {
		t.Fatalf("ExecuteAutonomousTask: %v", err)
	}
	if run.GuardrailMode != "READ_ONLY" || run.Status != "SUCCEEDED" || run.Answer == "" {
		t.Fatalf("unexpected autonomous run: %+v", run)
	}
	runs, err := rt.DomainGov.ListAutonomousRuns(ctx, "mro", "", nil, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 autonomous run persisted, got %d (err=%v)", len(runs), err)
	}
	memsAfter, _ := rt.DomainGov.ListDomainMemories(ctx, "mro", "", "", 10)
	if len(memsAfter) < 2 {
		t.Fatalf("expected autonomous SaveMemory to persist distilled domain memory, got %d", len(memsAfter))
	}
}

// fixedEmbedder gives every text the same vector.
type fixedEmbedder struct{}

func (fixedEmbedder) Dimensions() int { return media.DefaultEmbeddingDim }
func (fixedEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = make([]float32, media.DefaultEmbeddingDim)
		out[i][0] = 1
	}
	return out, nil
}

func TestMemoriesAreEmbeddedWithTheConfiguredService(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{})
	bob := someone("bob")
	save := func(title, mode string) (int, map[string]any) {
		return call(bob, "POST", "/domain-memory", `{"ontology":"mro","title":"`+title+`","content":"c","embeddingMode":"`+mode+`"}`)
	}
	rt.Embedder = &media.EmbedderRouter{DefaultMode: media.EmbeddingModeLive, Dim: media.DefaultEmbeddingDim}
	if status, out := save("no service", ""); status != 503 || out["errorCode"] != "EMBEDDING_PROVIDER_NOT_CONFIGURED" {
		t.Errorf("without an embedding service: %d %v, want 503", status, out)
	}
	if status, out := save("hashed", "deterministic"); status != 201 || out["embeddingMode"] != "deterministic" {
		t.Errorf("hashed on request: %d %v", status, out)
	}

	rt.Embedder.Live = fixedEmbedder{}
	if status, out := save("embedded", ""); status != 201 || out["embeddingMode"] != "live" {
		t.Errorf("with an embedding service: %d %v, want a live embedding", status, out)
	}
	// A vector of the service says nothing about a hashed one, so that memory is not a hit.
	status, out := call(bob, "POST", "/domain-memory/search", `{"ontology":"mro","query":"anything"}`)
	hits, _ := out["hits"].([]any)
	if status != 200 || len(hits) != 1 || hits[0].(map[string]any)["title"] != "embedded" {
		t.Errorf("search: %d %v, want only the memory embedded by the service", status, out)
	}
}
