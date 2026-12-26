package build

import (
	"context"
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/catalog"
)

// ErrForeignArch reports a plan made for another architecture that was asked to run.
var ErrForeignArch = errors.New("plan is for another architecture")

// ErrPlanOnly reports a plan that skipped the recipes' questions and was asked to run.
var ErrPlanOnly = errors.New("plan was made without asking the recipes' questions")

// ForArch returns a context that plans for arch: recipes are checked against it,
// the catalog serves its #PH: lists, and prebuilts are looked up for it. A graph
// planned this way can be read but not run unless arch is this machine's. Empty
// is this machine's.
func ForArch(ctx context.Context, arch string) context.Context {
	return catalog.ForArch(ctx, arch)
}

// planArch is the architecture ctx plans for.
func planArch(ctx context.Context) string {
	return catalog.ArchOf(ctx)
}

type planOnlyKey struct{}

// PlanOnly returns a context for a plan that is read and never run: a recipe's
// questions are not asked, and its answers stay empty. They change what a build
// downloads, never the equivalence a plan reports.
func PlanOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, planOnlyKey{}, true)
}

type tagOnlyKey struct{}

// TagOnly returns a context whose prebuilt check goes by the equivalence tag
// alone: a copy is there when its tag is, and its manifest is not read. The
// plan is for reading, so it carries no digest or identity of the copy. A
// registry that refuses the read is an error, not a copy that is not there, and
// one that cannot be reached is not warned about: PlannedStep.Unreachable says it.
func TagOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, tagOnlyKey{}, true)
}

func tagOnly(ctx context.Context) bool {
	only, _ := ctx.Value(tagOnlyKey{}).(bool)
	return only
}

// planOnly reports whether ctx is for a plan that is never run.
func planOnly(ctx context.Context) bool {
	only, _ := ctx.Value(planOnlyKey{}).(bool)
	return only
}

// refuseUnrunnable refuses to act on a plan made only to be read: one made
// without the recipes' answers, or for another architecture.
func refuseUnrunnable(ctx context.Context) error {
	if planOnly(ctx) {
		return ErrPlanOnly
	}
	if arch := planArch(ctx); arch != meta.NativeArch() {
		return fmt.Errorf("%w: %s, and this machine is %s", ErrForeignArch, arch, meta.NativeArch())
	}
	return nil
}
