package catalog

import (
	"context"
	"runtime"
)

type archKey struct{}

// ForArch returns a context whose lookups serve the #PH: lists written for arch. Empty is this machine's.
func ForArch(ctx context.Context, arch string) context.Context {
	return context.WithValue(ctx, archKey{}, arch)
}

// ArchOf is the architecture ctx serves: the one ForArch set, else this machine's.
func ArchOf(ctx context.Context) string {
	if arch, _ := ctx.Value(archKey{}).(string); arch != "" {
		return arch
	}
	return runtime.GOARCH
}
