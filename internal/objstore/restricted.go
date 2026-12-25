package objstore

import (
	"context"

	"github.com/acme/ontology/internal/spec"
)

// RestrictedViewCompiler builds a parameterized SQL WHERE predicate for ot on the given table alias.
// Attached via WithRestrictedViewCompiler by internal/query so internal/objstore stays decoupled from authz.
type RestrictedViewCompiler func(
	ot *spec.ObjectType,
	colFn func(propName string) (string, *spec.Property, error),
	argFn func(val any, cast string) string,
) (string, error)

type restrictedViewHookKey struct{}

// WithRestrictedViewCompiler binds a Restricted View SQL pushdown compiler onto ctx.
func WithRestrictedViewCompiler(ctx context.Context, fn RestrictedViewCompiler) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, restrictedViewHookKey{}, fn)
}

// WithoutRestrictedViewCompiler clears any Restricted View SQL pushdown compiler from ctx for
// internal existence probes (never expose returned row properties to callers).
func WithoutRestrictedViewCompiler(ctx context.Context) context.Context {
	return context.WithValue(ctx, restrictedViewHookKey{}, RestrictedViewCompiler(nil))
}

// RestrictedViewCompilerFrom extracts the bound RestrictedViewCompiler from ctx, if any.
func RestrictedViewCompilerFrom(ctx context.Context) RestrictedViewCompiler {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(restrictedViewHookKey{}).(RestrictedViewCompiler)
	return fn
}
