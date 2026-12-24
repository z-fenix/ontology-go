//go:build integration

package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestPGAgentFeedbackFlywheelRLSIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctxBase := context.Background()
	pool, err := pgxpool.New(ctxBase, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Verify strict PostgreSQL 19 RLS is enabled and forced on agent.message_feedback.
	var rlsEnabled, rlsForced bool
	if err := pool.QueryRow(ctxBase, `
SELECT relrowsecurity, relforcerowsecurity
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'agent' AND c.relname = 'message_feedback'`).Scan(&rlsEnabled, &rlsForced); err != nil {
		t.Fatalf("inspect agent.message_feedback RLS flags: %v", err)
	}
	if !rlsEnabled || !rlsForced {
		t.Fatalf("agent.message_feedback RLS must be ENABLED and FORCED (got enabled=%v forced=%v)", rlsEnabled, rlsForced)
	}

	ctxAlpha := tenant.WithOrg(ctxBase, "org-fb-alpha")
	ctxBeta := tenant.WithOrg(ctxBase, "org-fb-beta")

	// Clean any prior run rows for these synthetic test orgs without touching other tables/orgs.
	for _, org := range []string{"org-fb-alpha", "org-fb-beta"} {
		c := tenant.WithOrg(ctxBase, org)
		_ = tenant.WithTx(c, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(c, `DELETE FROM agent.message_feedback WHERE org_id = $1`, org)
			_, _ = tx.Exec(c, `DELETE FROM agent.eval_suite WHERE org_id = $1`, org)
			_, _ = tx.Exec(c, `DELETE FROM agent.session WHERE org_id = $1`, org)
			return nil
		})
	}

	ont := makeFeedbackAndBatchTestOntology()
	rt := NewRuntime(NewPGStore(pool), feedbackTestOntSource{ont: ont}, &ProviderRouter{}, RuntimeConfig{})

	sessA := &Session{
		OrgID:          "org-fb-alpha",
		SessionID:      "ags-fb-rls-alpha",
		Ontology:       "supply_chain",
		AgentType:      "supplyCopilot",
		ActorID:        "alice",
		Markings:       []string{"COMPARTMENT:FIN"},
		Surface:        SurfaceWebConsole,
		ToolDomain:     DomainBusiness,
		PermissionMode: ModeDefault,
		Status:         SessionIdle,
	}
	if err := rt.Store.CreateSession(ctxAlpha, sessA); err != nil {
		t.Fatalf("create alpha session: %v", err)
	}
	if err := rt.Store.AppendMessage(ctxAlpha, &Message{
		MessageID: "msg-u-alpha", SessionID: sessA.SessionID, Seq: 1, Role: "user",
		Content: []ContentBlock{{Type: "text", Text: "Expedite shipment for 13800138000 (ops@alpha.example.com)"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Store.AppendMessage(ctxAlpha, &Message{
		MessageID: "msg-a-alpha", SessionID: sessA.SessionID, Seq: 2, Role: "assistant",
		Content: []ContentBlock{{Type: "text", Text: "Confirmed no delay for 13800138000."}},
	}); err != nil {
		t.Fatal(err)
	}

	// Owner alice submits DOWN feedback with PII -> persisted redacted under org-fb-alpha.
	fb, err := rt.SubmitMessageFeedback(ctxAlpha, Caller{
		ID:       "alice",
		OrgID:    "org-fb-alpha",
		Groups:   []string{"analysts"},
		Markings: []string{"COMPARTMENT:FIN"},
	}, sessA.SessionID, "msg-a-alpha", SubmitFeedbackInput{
		Rating:           FeedbackRatingDown,
		ReasonTags:       []string{"HALLUCINATION"},
		GoldenCorrection: "Flag delay and contact 13800138000 immediately.",
	})
	if err != nil {
		t.Fatalf("SubmitMessageFeedback: %v", err)
	}
	if strings.Contains(fb.RedactedInput, "13800138000") || strings.Contains(fb.GoldenCorrection, "13800138000") {
		t.Fatalf("PII leaked in persisted PG feedback: %+v", fb)
	}

	// Cross-tenant isolation: org-fb-beta admin MUST see 0 rows and ErrNotFound on GetFeedback.
	betaList, err := rt.ListMessageFeedbackForReview(ctxBeta, Caller{
		ID:     "beta-admin",
		OrgID:  "org-fb-beta",
		Groups: []string{"sys_admin"},
	}, FeedbackFilter{Ontology: "supply_chain"})
	if err != nil {
		t.Fatalf("beta list: %v", err)
	}
	if len(betaList) != 0 {
		t.Fatalf("RLS leak: org-fb-beta saw %d rows from org-fb-alpha", len(betaList))
	}
	if _, err := rt.Feedback.GetFeedback(ctxBeta, fb.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RLS leak: org-fb-beta GetFeedback returned %v, want ErrNotFound", err)
	}

	// Alpha admin promotes into agent.eval_suite -> persisted & isolated to org-fb-alpha.
	promoted, err := rt.PromoteMessageFeedback(ctxAlpha, Caller{
		ID:       "alpha-admin",
		OrgID:    "org-fb-alpha",
		Groups:   []string{"sys_admin"},
		Markings: []string{"COMPARTMENT:FIN"},
	}, fb.ID, PromoteFeedbackInput{SuiteName: "alpha_prod_flywheel"})
	if err != nil {
		t.Fatalf("PromoteMessageFeedback: %v", err)
	}
	if promoted.Feedback.Status != FeedbackStatusPromoted || promoted.Suite == nil || len(promoted.Suite.Cases) != 1 {
		t.Fatalf("unexpected promoted state: %+v", promoted)
	}
	betaSuites, err := rt.Evals.ListSuites(ctxBeta, "supply_chain")
	if err != nil || len(betaSuites) != 0 {
		t.Fatalf("RLS leak: org-fb-beta saw suites %+v (err=%v)", betaSuites, err)
	}

	// Cleanup synthetic org rows.
	_ = tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctxAlpha, `DELETE FROM agent.message_feedback WHERE org_id = $1`, "org-fb-alpha")
		_, _ = tx.Exec(ctxAlpha, `DELETE FROM agent.eval_suite WHERE org_id = $1`, "org-fb-alpha")
		_, _ = tx.Exec(ctxAlpha, `DELETE FROM agent.session WHERE org_id = $1`, "org-fb-alpha")
		return nil
	})
}
