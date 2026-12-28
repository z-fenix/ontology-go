package config

import (
	"slices"
	"testing"
)

func TestScenarioApproversAreNeverTheAuditors(t *testing.T) {
	t.Setenv("ONTO_AUDIT_GROUPS", "auditors")
	for set, want := range map[string][]string{
		"":              {"platform_admin", "sys_admin"},
		" , ":           {"platform_admin", "sys_admin"},
		"approvers, qa": {"approvers", "qa"},
	} {
		t.Setenv("ONTO_SCENARIO_APPROVER_GROUPS", set)
		if got := ScenarioApproverGroups(); !slices.Equal(got, want) {
			t.Errorf("with %q the approvers are %v, want %v", set, got, want)
		}
	}
}
