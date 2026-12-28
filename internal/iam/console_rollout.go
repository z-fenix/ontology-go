package iam

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// ConsoleRolloutScope defines which users are eligible to load the redesigned console and portal UI.
type ConsoleRolloutScope string

const (
	ConsoleRolloutOff           ConsoleRolloutScope = "off"
	ConsoleRolloutPlatformAdmin ConsoleRolloutScope = "platform_admin"
	ConsoleRolloutOrgs          ConsoleRolloutScope = "orgs"
	ConsoleRolloutAll           ConsoleRolloutScope = "all"
)

// ConsoleRollout holds the validated deployment-level rollout configuration for the redesigned console UI.
type ConsoleRollout struct {
	scope       ConsoleRolloutScope
	allowedOrgs map[string]struct{}
}

// ParseConsoleRolloutFromEnv reads and validates ONTO_CONSOLE_ROLLOUT_SCOPE and ONTO_CONSOLE_ROLLOUT_ORGS.
func ParseConsoleRolloutFromEnv() (ConsoleRollout, error) {
	return ParseConsoleRollout(os.Getenv("ONTO_CONSOLE_ROLLOUT_SCOPE"), os.Getenv("ONTO_CONSOLE_ROLLOUT_ORGS"))
}

// ParseConsoleRollout parses and validates the rollout scope and organization allowlist.
// Empty scope defaults to "off". Unknown scopes or scope="orgs" with an empty org list fail fast.
func ParseConsoleRollout(scopeRaw, orgsRaw string) (ConsoleRollout, error) {
	norm := strings.ToLower(strings.TrimSpace(scopeRaw))
	if norm == "" {
		return ConsoleRollout{scope: ConsoleRolloutOff}, nil
	}
	scope := ConsoleRolloutScope(norm)
	switch scope {
	case ConsoleRolloutOff, ConsoleRolloutPlatformAdmin, ConsoleRolloutAll:
		return ConsoleRollout{scope: scope}, nil
	case ConsoleRolloutOrgs:
		orgs := make(map[string]struct{})
		for _, part := range strings.Split(orgsRaw, ",") {
			if id := strings.TrimSpace(part); id != "" {
				orgs[id] = struct{}{}
			}
		}
		if len(orgs) == 0 {
			return ConsoleRollout{}, fmt.Errorf("ONTO_CONSOLE_ROLLOUT_ORGS must list at least one organization ID when ONTO_CONSOLE_ROLLOUT_SCOPE=orgs")
		}
		return ConsoleRollout{scope: scope, allowedOrgs: orgs}, nil
	default:
		return ConsoleRollout{}, fmt.Errorf("invalid ONTO_CONSOLE_ROLLOUT_SCOPE %q: expected off, platform_admin, orgs, or all", scopeRaw)
	}
}

// UseNewLoginPage reports whether unauthenticated browsers should render the redesigned login view.
// Only enabled when rollout scope is "all".
func (r ConsoleRollout) UseNewLoginPage() bool {
	return r.scope == ConsoleRolloutAll
}

// IsPlatformAdminOnly checks whether the identity holds platform_admin role or belongs to sys_admin group.
// Organization administrators (org_admin) are explicitly excluded.
func IsPlatformAdminOnly(roles, effectiveGroups []string) bool {
	return slices.Contains(roles, "platform_admin") || slices.Contains(effectiveGroups, "sys_admin")
}

// CanUseNewConsole evaluates whether a signed-in user is eligible to use the redesigned console and portal.
func (r ConsoleRollout) CanUseNewConsole(roles, effectiveGroups []string, orgID string) bool {
	switch r.scope {
	case ConsoleRolloutAll:
		return true
	case ConsoleRolloutPlatformAdmin:
		return IsPlatformAdminOnly(roles, effectiveGroups)
	case ConsoleRolloutOrgs:
		if IsPlatformAdminOnly(roles, effectiveGroups) {
			return true
		}
		_, ok := r.allowedOrgs[strings.TrimSpace(orgID)]
		return ok
	default:
		return false
	}
}
