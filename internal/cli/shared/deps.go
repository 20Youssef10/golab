package shared

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/20Youssef10/golab/internal/app"
)

// depsContextKey is the single context key for the dependency graph. It is
// moved here, not duplicated (B-12 step 2): a second key type in another
// package would silently lose the injected graph. Package cli delegates to
// WithDeps/DepsFromContext/DepsOf below.
type depsContextKey struct{}

// WithDeps injects a pre-built dependency graph. It is intended for tests and
// for embedding golab's CLI inside another program.
func WithDeps(ctx context.Context, d *app.Deps) context.Context {
	return context.WithValue(ctx, depsContextKey{}, d)
}

func DepsFromContext(ctx context.Context) (*app.Deps, bool) {
	d, ok := ctx.Value(depsContextKey{}).(*app.Deps)
	return d, ok
}

// DepsOf is called from RunE only after PersistentPreRunE has installed deps.
func DepsOf(cmd *cobra.Command) *app.Deps {
	d, ok := DepsFromContext(cmd.Context())
	if !ok || d == nil {
		panic("cli: dependency graph missing from command context")
	}
	return d
}
