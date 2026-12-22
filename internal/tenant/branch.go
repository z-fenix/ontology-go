package tenant

import (
	"context"
	"strings"
)

const (
	// DefaultBranch is the canonical production branch name.
	DefaultBranch = "main"
	// BranchHeader is the HTTP header selecting an ontology draft branch context.
	BranchHeader = "X-Onto-Branch"
)

type branchKey struct{}

// NormalizeBranch returns DefaultBranch when raw is blank.
func NormalizeBranch(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultBranch
	}
	return s
}

// WithBranch attaches an ontology branch name to ctx (blank normalizes to "main").
func WithBranch(ctx context.Context, branch string) context.Context {
	return context.WithValue(ctx, branchKey{}, NormalizeBranch(branch))
}

// BranchFrom returns the active ontology branch on ctx, defaulting to "main".
func BranchFrom(ctx context.Context) string {
	if ctx == nil {
		return DefaultBranch
	}
	if s, ok := ctx.Value(branchKey{}).(string); ok && s != "" {
		return s
	}
	return DefaultBranch
}

// IsMainBranch reports whether ctx targets the production main branch.
func IsMainBranch(ctx context.Context) bool {
	return BranchFrom(ctx) == DefaultBranch
}
