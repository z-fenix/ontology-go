package config

import (
	"os"
	"strings"
)

// ScenarioApproverGroups returns the groups in ONTO_SCENARIO_APPROVER_GROUPS, whose members may see, approve and
// commit the scenarios of others. Without the setting these are the platform administrators.
func ScenarioApproverGroups() []string {
	var groups []string
	for _, g := range strings.Split(os.Getenv("ONTO_SCENARIO_APPROVER_GROUPS"), ",") {
		if g = strings.TrimSpace(g); g != "" {
			groups = append(groups, g)
		}
	}
	if len(groups) == 0 {
		return []string{"platform_admin", "sys_admin"}
	}
	return groups
}
