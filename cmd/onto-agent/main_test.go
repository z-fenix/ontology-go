package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/agent"
)

func TestLocalHeadlessCLIExecution(t *testing.T) {
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/objects/WorkbenchTask/TASK-FIN-202611"):
			_, _ = w.Write([]byte(`{"type":"WorkbenchTask","pk":"TASK-FIN-202611","properties":{"title":"11月核对","taskType":"FINANCE_RECON","dataClassification":"L3_SENSITIVE"}}`))
		case strings.HasSuffix(r.URL.Path, "/objects/ReconciliationItem/search"):
			_, _ = w.Write([]byte(`{"data":[{"type":"ReconciliationItem","pk":"REC-P001","properties":{"batchNo":"P001","conclusion":"QTY_DIFF","diffQty":20}}]}`))
		case strings.HasSuffix(r.URL.Path, "/functions/explainTaskContext/execute"):
			_, _ = w.Write([]byte(`{"output":{"summary":"任务 TASK-FIN-202611 共 1 项数量差异（REC-P001）。","suggestedNote":"复核源行"}}`))
		default:
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	defer backendSrv.Close()

	wsRoot, _ := filepath.Abs(filepath.Join("..", ".."))
	rt := agent.NewRuntime(agent.NewMemoryStore(), &localOntologySource{workspace: wsRoot}, &agent.ProviderRouter{Planner: &agent.DeterministicPlannerProvider{}}, agent.RuntimeConfig{
		QueryURL:          backendSrv.URL,
		ActionURL:         backendSrv.URL,
		WorkspaceRoot:     wsRoot,
		AllowDevWorkspace: true,
		HTTPClient:        backendSrv.Client(),
	})
	rt.Skills = agent.NewSkillRegistry(filepath.Join(wsRoot, ".ontology", "skills"))
	lb := &localBackend{rt: rt, caller: agent.Caller{ID: "finance_zhang", Groups: []string{"finance"}}}

	sess, err := lb.CreateSession(context.Background(), agent.CreateSessionInput{
		Ontology: "enterprise_agent", TaskID: "TASK-FIN-202611", Surface: agent.SurfaceCLI,
		ToolDomain: agent.DomainDev, PermissionMode: agent.ModePlan,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	res, err := lb.SendSync(context.Background(), sess.SessionID, "汇总任务 TASK-FIN-202611 异常差异", agent.ModePlan, "", "")
	if err != nil {
		t.Fatalf("SendSync: %v", err)
	}
	ans, _ := res["answer"].(string)
	if !strings.Contains(ans, "TASK-FIN-202611") || !strings.Contains(ans, "REC-P001") {
		t.Fatalf("unexpected headless answer: %s", ans)
	}
}
