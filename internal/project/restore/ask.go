package restore

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/scheduler"
)

// ask puts the questions of every rebuild the plan attempts, dependency-first, and plans again with the replies.
//   - A rebuild another producer already holds asks nothing.
//   - A rebuild without a usable answer is skipped, and nothing over it is asked.
//   - With no one to ask, it only sets apart the rebuilds already held.
//   - The plan is shown before the first question.
//   - The options returned carry the replies, for the run to rebuild with.
//   - Beside an error the plan is the one the questions were taken from.
func ask(ctx context.Context, root string, l *lock.Lock, opts Options) (*Plan, Options, error) {
	verified, _ := lock.Verify(root, l)
	open := opts
	open.askable = true
	draft := Compute(root, l, open)
	claim(root, verified, draft, &opts)

	answers := maps.Clone(opts.Answers)
	if answers == nil {
		answers = map[string][]string{}
	}
	unanswered := map[string]string{}
	lost := map[string]bool{}
	for _, step := range draft.Steps {
		if opts.Ask == nil || step.Skipped() || step.Action != ActionBuild {
			continue
		}
		if slices.ContainsFunc(step.needs(), func(needed string) bool { return lost[needed] }) {
			lost[step.Artifact] = true
			continue
		}
		if opts.waived[stepKey(step)] {
			if opts.busy[stepKey(step)] != "" && step.Destination == "" {
				lost[step.Artifact] = true
			}
			continue
		}
		// Two project paths of one artifact are asked once.
		if !step.RequiresInput || len(answers[step.Artifact]) > 0 || lost[step.Artifact] {
			continue
		}
		entry := verified.Entries[step.Artifact]
		sources, err := lock.Sources(root, entry)
		if err != nil {
			unanswered[step.Artifact], lost[step.Artifact] = err.Error(), true
			continue
		}
		prompts, err := build.LockedPrompts(entry.Manifest, sources)
		if err != nil {
			unanswered[step.Artifact], lost[step.Artifact] = err.Error(), true
			continue
		}
		if opts.Show != nil && !opts.shown {
			preview := opts
			preview.askable = true
			show(ctx, root, l, Compute(root, l, preview), preview)
			opts.shown = true
		}
		logging.FromContext(ctx).Info(step.Name+" asks for input", "kind", "note")
		replies, err := opts.Ask(ctx, step.Name, prompts)
		if ctx.Err() != nil {
			return draft, opts, ctx.Err()
		}
		if err == nil {
			err = build.CheckAnswers(replies)
		}
		if err != nil {
			unanswered[step.Artifact], lost[step.Artifact] = err.Error(), true
			continue
		}
		answers[step.Artifact] = replies
	}
	opts.Answers, opts.unanswered, opts.Ask = answers, unanswered, nil
	return Compute(root, l, opts), opts, nil
}

// show hands plan to opts.Show with its jobs marked.
func show(ctx context.Context, root string, l *lock.Lock, plan *Plan, opts Options) {
	MarkJobs(ctx, root, l, plan, opts)
	opts.Show(plan)
}

// submitter is the scheduler this restore hands rebuilds to, or nil when every rebuild runs here.
func submitter(opts Options) scheduler.Scheduler {
	if !opts.SubmitJobs || scheduler.IsInsideJob() {
		return nil
	}
	return scheduler.ActiveScheduler()
}

// claim sets apart the rebuilds with a question that another producer already holds, and records them on opts.
//   - A rebuild has a question when its recipe asks one, or a build dependency it produces itself does.
//   - With a scheduler, a held rebuild is waited on as a queued job. Without one, or when its holder cannot be checked, it is skipped.
//   - A build dependency only held rebuilds would use asks nothing either.
//   - A job carries --only and its own claim, so none is looked for.
func claim(root string, verified *lock.Verified, plan *Plan, opts *Options) {
	if opts.Only != "" {
		return
	}
	queued, waived, busy := map[string]bool{}, map[string]bool{}, map[string]string{}
	submits := submitter(*opts) != nil

	asks := map[string]bool{}      // stepKey -> a question, its own or inside it
	transient := map[string]bool{} // stepKey -> a build dependency produced inside its dependent
	dependents := map[string][]string{}
	var steps []Step
	for _, step := range plan.Steps {
		if step.Action != ActionBuild || step.Skipped() {
			continue
		}
		steps = append(steps, step)
		key := stepKey(step)
		transient[key] = isTransient(step, *opts)
		asks[key] = step.RequiresInput && len(opts.Answers[step.Artifact]) == 0
		for _, dependency := range step.DependsOn {
			dependents[dependency] = append(dependents[dependency], key)
			if inner := artifactKey(dependency); transient[inner] {
				asks[key] = asks[key] || asks[inner]
			}
		}
		if !asks[key] || transient[key] {
			continue
		}
		held := claimable(root, verified.Entries[step.Artifact], step)
		if held == nil {
			continue
		}
		waived[key] = true
		if submits && errors.Is(held, producer.ErrProducing) {
			queued[key] = true
		} else {
			busy[key] = held.Error()
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		step := steps[i]
		above := dependents[step.Artifact]
		if transient[stepKey(step)] && len(above) > 0 &&
			!slices.ContainsFunc(above, func(key string) bool { return !waived[key] }) {
			waived[stepKey(step)] = true
		}
	}
	opts.queued, opts.waived, opts.busy = queued, waived, busy
}

// claimable reports why where step's rebuild publishes cannot be claimed now, such as another producer's lock, or nil.
//   - It keeps no claim of its own.
func claimable(root string, entry *lock.Entry, step Step) error {
	claimed, _, err := reserve(root, entry, step)
	if claimed != nil {
		claimed.release()
	}
	return err
}
