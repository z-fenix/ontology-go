//go:build integration

package agent

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestPGEvalMatrixRLSAndClarificationPersistenceIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	baseCtx := context.Background()
	pool, err := pgxpool.New(baseCtx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// 1. Verify strict PG 19 ENABLE + FORCE ROW LEVEL SECURITY on agent.eval_matrix_run.
	var rlsEnabled, rlsForced bool
	if err := pool.QueryRow(baseCtx, `
SELECT relrowsecurity, relforcerowsecurity
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'agent' AND c.relname = 'eval_matrix_run'`).Scan(&rlsEnabled, &rlsForced); err != nil {
		t.Fatalf("inspect agent.eval_matrix_run RLS flags: %v", err)
	}
	if !rlsEnabled || !rlsForced {
		t.Fatalf("agent.eval_matrix_run RLS must be ENABLED and FORCED (got enabled=%v forced=%v)", rlsEnabled, rlsForced)
	}

	orgs := []string{"org-mtx-alpha", "org-mtx-beta"}
	cleanup := func() {
		for _, org := range orgs {
			c := tenant.WithOrg(baseCtx, org)
			_ = tenant.WithTx(c, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(c, `DELETE FROM agent.eval_matrix_run WHERE org_id = $1`, org)
				_, _ = tx.Exec(c, `DELETE FROM agent.eval_run WHERE org_id = $1`, org)
				_, _ = tx.Exec(c, `DELETE FROM agent.session WHERE org_id = $1`, org)
				return nil
			})
			_, _ = pool.Exec(baseCtx, `DELETE FROM iam.organization WHERE id = $1`, org)
		}
	}
	cleanup()
	for _, org := range orgs {
		if _, err := pool.Exec(baseCtx, `INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $2, $2) ON CONFLICT (id) DO NOTHING`, org, org); err != nil {
			t.Fatalf("seed org %s: %v", org, err)
		}
	}
	defer cleanup()

	ont := buildRichAgentTestOntology()
	pgStore := NewPGStore(pool)
	rt := NewRuntime(pgStore, matrixTestOntSource{ont: ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})

	ctxAlpha := tenant.WithOrg(baseCtx, "org-mtx-alpha")
	ctxBeta := tenant.WithOrg(baseCtx, "org-mtx-beta")
	alice := Caller{ID: "alice", OrgID: "org-mtx-alpha", Kind: "USER", Groups: []string{"sys_admin"}}

	// 2. Run a 2x1 replay eval matrix under org-mtx-alpha and verify strict RLS tenant isolation.
	suite := EvalSuite{
		ID:         "suite-rls-mtx",
		OrgID:      "org-mtx-alpha",
		Name:       "RLS Matrix Suite",
		Ontology:   "mro",
		TargetKind: "AGENT_TYPE",
		TargetName: "maintenanceCopilot",
		Cases: []EvalCase{{
			ID:     "c1",
			Prompt: "Inspect mro work orders",
		}},
	}
	mtxRun, err := rt.RunEvalMatrix(ctxAlpha, alice, suite, EvalMatrixRequest{
		ProviderMode: ProviderModeReplay,
		Models: []EvalMatrixModelSpec{
			{Provider: "deterministic_planner", Model: "ontology-planner-v1"},
			{Provider: "deterministic_planner", Model: "ontology-planner-v2"},
		},
		PromptVersions: []EvalMatrixPromptSpec{
			{VersionTag: "v1", SystemPrompt: "Concise"},
		},
	})
	if err != nil {
		t.Fatalf("RunEvalMatrix under org-mtx-alpha failed: %v", err)
	}
	if len(mtxRun.Cells) != 2 || mtxRun.RecommendedCell == nil {
		t.Fatalf("unexpected matrix run: %+v", mtxRun)
	}

	// org-mtx-alpha sees its run.
	ms, ok := rt.Evals.(EvalMatrixStore)
	if !ok {
		t.Fatalf("expected PG eval store to implement EvalMatrixStore")
	}
	alphaRuns, err := ms.ListMatrixRuns(ctxAlpha, "mro", "", 20)
	if err != nil || len(alphaRuns) != 1 || alphaRuns[0].ID != mtxRun.ID {
		t.Fatalf("org-mtx-alpha list matrix runs = %+v err=%v", alphaRuns, err)
	}
	// org-mtx-beta MUST NOT see org-mtx-alpha's matrix run (PG 19 strict RLS).
	betaRuns, err := ms.ListMatrixRuns(ctxBeta, "mro", "", 20)
	if err != nil {
		t.Fatalf("org-mtx-beta list matrix runs err=%v", err)
	}
	if len(betaRuns) != 0 {
		t.Fatalf("RLS leak: org-mtx-beta saw %d runs belonging to org-mtx-alpha", len(betaRuns))
	}
	if _, err := ms.GetMatrixRun(ctxBeta, mtxRun.ID); err == nil {
		t.Fatalf("RLS leak: org-mtx-beta retrieved org-mtx-alpha matrix run by ID")
	}

	// 3. Persist WAITING_CLARIFICATION session in PG, reload from PG, answer clarification, and verify resume.
	sess, err := rt.CreateSession(ctxAlpha, alice, CreateSessionInput{
		Ontology:       "mro",
		PermissionMode: ModeDefault,
	})
	if err != nil {
		t.Fatalf("CreateSession PG: %v", err)
	}
	if _, err := rt.SendMessage(ctxAlpha, alice, sess.SessionID, "Please clarify missing parameters", "", "", "", false); err != nil {
		t.Fatalf("SendMessage clarify PG: %v", err)
	}
	reloaded, err := pgStore.GetSession(ctxAlpha, sess.SessionID)
	if err != nil {
		t.Fatalf("GetSession PG: %v", err)
	}
	if reloaded.Status != SessionWaitingClarification || reloaded.PendingClarification == nil {
		t.Fatalf("expected persisted WAITING_CLARIFICATION in PG, got status=%s pending=%+v", reloaded.Status, reloaded.PendingClarification)
	}
	resumed, _, err := rt.AnswerClarification(ctxAlpha, alice, sess.SessionID, reloaded.PendingClarification.ClarificationID, map[string]any{
		"priority":      "HIGH",
		"justification": "PG integration resume check",
	}, false)
	if err != nil {
		t.Fatalf("AnswerClarification PG: %v", err)
	}
	if (resumed.Status != SessionCompleted && resumed.Status != SessionIdle) || resumed.PendingClarification != nil {
		t.Fatalf("expected resumed COMPLETED/IDLE session in PG, got status=%s pending=%+v", resumed.Status, resumed.PendingClarification)
	}

	// 4. A message closes the question, and a fork does not take it over.
	if _, err := rt.SendMessage(ctxAlpha, alice, sess.SessionID, promptThatNeedsDetails, "", "", "", false); err != nil {
		t.Fatalf("SendMessage clarify again PG: %v", err)
	}
	fork, err := pgStore.ForkSession(ctxAlpha, sess.SessionID, "ags-fork-of-waiting", alice.ID, 0)
	if err != nil {
		t.Fatalf("ForkSession PG: %v", err)
	}
	if fork, err = pgStore.GetSession(ctxAlpha, fork.SessionID); err != nil || fork.PendingClarification != nil {
		t.Fatalf("the fork has question %+v (%v), want none", fork.PendingClarification, err)
	}
	for _, id := range []string{fork.SessionID, sess.SessionID} {
		closed, err := rt.SendMessage(ctxAlpha, alice, id, "List current work orders", "", "", "", false)
		if err != nil || closed.Status != SessionCompleted || closed.PendingClarification != nil {
			t.Fatalf("after the message, %s = %+v, %v, want it completed without a question", id, closed, err)
		}
		if open := callsWithoutResult(t, rt, ctxAlpha, id); len(open) > 0 {
			t.Errorf("%s has calls without a result: %v", id, open)
		}
	}
	calls, err := pgStore.ListToolCalls(ctxAlpha, sess.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]int{}
	for _, c := range calls {
		if c.ToolName == ToolAskClarification {
			statuses[c.Status]++
		}
	}
	if statuses["SUCCEEDED"] != 1 || statuses["DENIED"] != 1 || len(statuses) != 2 {
		t.Errorf("questions by status: %v, want one answered and one skipped", statuses)
	}

	// 5. Autonomous runs keep their surface, so that they ask nothing after an approval either.
	run, err := rt.ExecuteAutonomousTask(ctxAlpha, alice, AutonomousRunRequest{Ontology: "mro", Prompt: promptThatNeedsDetails})
	if err != nil || run.Status != "SUCCEEDED" || run.Answer == "" {
		t.Fatalf("autonomous run = %+v, %v, want an answer", run, err)
	}
	unattended, err := pgStore.GetSession(ctxAlpha, run.SessionID)
	if err != nil || unattended.Surface != SurfaceAutomation || unattended.Status != SessionCompleted {
		t.Fatalf("autonomous session = %+v, %v, want a completed one of surface %s", unattended, err, SurfaceAutomation)
	}
	evaluated, err := rt.CreateSession(ctxAlpha, alice, CreateSessionInput{Ontology: "mro", Surface: SurfaceEvaluation})
	if err != nil {
		t.Fatalf("CreateSession for an evaluation PG: %v", err)
	}
	for _, s := range []*Session{unattended, evaluated} {
		for _, tool := range rt.BuildToolsForSession(ont, s) {
			if tool.Name == ToolAskClarification {
				t.Errorf("a session of surface %s is offered %s", s.Surface, tool.Name)
			}
		}
	}
}
