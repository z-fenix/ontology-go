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

// PropertyMaskCompiler builds a parameterized SQL boolean predicate that evaluates to TRUE when
// the caller is allowed to read the unmasked value of prop on the current row.
// Attached via WithPropertyMaskCompiler by internal/query so internal/objstore stays decoupled from authz.
type PropertyMaskCompiler func(
	ot *spec.ObjectType,
	prop *spec.Property,
	colFn func(propName string) (string, *spec.Property, error),
	argFn func(val any, cast string) string,
) (string, error)

type propertyMaskHookKey struct{}

// WithPropertyMaskCompiler binds a cell-level property masking SQL pushdown compiler onto ctx.
func WithPropertyMaskCompiler(ctx context.Context, fn PropertyMaskCompiler) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, propertyMaskHookKey{}, fn)
}

// WithoutPropertyMaskCompiler clears any cell-level property masking SQL compiler from ctx.
func WithoutPropertyMaskCompiler(ctx context.Context) context.Context {
	return context.WithValue(ctx, propertyMaskHookKey{}, PropertyMaskCompiler(nil))
}

// PropertyMaskCompilerFrom extracts the bound PropertyMaskCompiler from ctx, if any.
func PropertyMaskCompilerFrom(ctx context.Context) PropertyMaskCompiler {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(propertyMaskHookKey{}).(PropertyMaskCompiler)
	return fn
}
