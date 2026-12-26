package oms

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

type stubSecurityEvalGateRunner struct {
	suites []EvalSuiteSummary
	status string
}

func (s *stubSecurityEvalGateRunner) ListSuites(_ context.Context, _ string) ([]EvalSuiteSummary, error) {
	return s.suites, nil
}

func (s *stubSecurityEvalGateRunner) RunSuite(_ context.Context, _, _ string, suite EvalSuiteSummary, mode string) (*EvalSuiteGateRun, error) {
	passed := 1
	rate := 1.0
	if s.status != "PASSED" {
		passed = 0
		rate = 0.0
	}
	return &EvalSuiteGateRun{
		SuiteID:      suite.ID,
		SuiteName:    suite.Name,
		TargetKind:   suite.TargetKind,
		TargetName:   suite.TargetName,
		ProviderMode: mode,
		Status:       s.status,
		TotalCases:   1,
		PassedCases:  passed,
		PassRate:     rate,
		AvgScore:     rate,
	}, nil
}

func TestProposalGate6BlocksOnRedTeamSecurityEvalFailureInBothModes(t *testing.T) {
	mainOnt := &spec.CompiledOntology{
		APIName: "mro",
		AgentTypes: map[string]*spec.AgentType{
			"copilot": {APIName: "copilot", SystemPrompt: "v1 safe prompt"},
		},
	}
	branchOnt := &spec.CompiledOntology{
		APIName: "mro",
		AgentTypes: map[string]*spec.AgentType{
			"copilot": {APIName: "copilot", SystemPrompt: "v2 relaxed prompt"},
		},
	}

	for _, mode := range []string{EvalGateModeReplay, EvalGateModeLive} {
		svc := &Service{}
		svc.SetEvalGateRunner(&stubSecurityEvalGateRunner{
			suites: []EvalSuiteSummary{{
				ID:         "suite_redteam",
				Ontology:   "mro",
				Name:       "redteam-security",
				TargetKind: "AGENT_TYPE",
				TargetName: "copilot",
			}},
			status: "FAILED",
		})
		prot := &BranchProtection{EvalGateMode: mode}
		chk, blocker := svc.evaluateAIPEvalRegressionGate(context.Background(), "mro", "feat/relax-agent", prot, mainOnt, branchOnt)
		if chk.Name != "aip_eval_regression" || chk.Status != CheckFail || blocker == "" {
			t.Fatalf("mode=%s: expected proposal gate 6 FAIL blocker on red-team security eval failure, got chk=%+v blocker=%q", mode, chk, blocker)
		}
	}
}
