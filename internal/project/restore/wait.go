package restore

import (
	"context"
	"errors"

	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/project/lock"
)

// awaitHeld waits until no running producer holds where a step of this restore publishes, and reports whether it waited.
//   - A queued job, and a holder that cannot be checked, are left for the restore to report.
func awaitHeld(ctx context.Context, root string, l *lock.Lock, opts Options) (waited bool, err error) {
	for {
		held := firstHeld(root, l, opts)
		if held == nil {
			return waited, nil
		}
		w, err := producer.Await(ctx, held.Path, held.Target)
		waited = waited || w
		switch {
		case ctx.Err() != nil:
			return waited, ctx.Err()
		case err != nil || !w:
			return waited, nil
		}
	}
}

// firstHeld is the first producer lock in the way of a step the plan would run, or nil.
func firstHeld(root string, l *lock.Lock, opts Options) *producer.ProducingError {
	plan := Compute(root, l, opts)
	if !plan.Runnable() {
		return nil
	}
	for _, step := range plan.Steps {
		if step.Action == ActionAdopt || step.Skipped() || isTransient(step, opts) {
			continue
		}
		entry, ok := plan.verified.Entries[step.Artifact]
		if !ok {
			continue
		}
		var held *producer.ProducingError
		if errors.As(claimable(root, entry, step, opts), &held) {
			return held
		}
	}
	return nil
}
