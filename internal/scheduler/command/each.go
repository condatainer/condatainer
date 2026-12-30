package command

import (
	"context"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// StatesEach asks for the state of each job with a call of its own, for a tool whose answer for several IDs is not known.
func StatesEach(ids []model.JobID, state func(id string) (model.JobState, error)) (map[model.JobID]model.JobState, error) {
	states := make(map[model.JobID]model.JobState, len(ids))
	for _, id := range ids {
		st, err := state(id.String())
		if err != nil {
			return nil, err
		}
		states[id] = st
	}
	return states, nil
}

// CancelEach cancels each job with a call of its own. A call that fails is a CancelError with what the tool printed.
func CancelEach(ctx context.Context, schedulerName, bin string, ids []model.JobID) ([]model.CancelResult, error) {
	results := make([]model.CancelResult, len(ids))
	for i, id := range ids {
		results[i] = model.CancelResult{ID: id, Outcome: model.CancelSent}
		out, err := Run(ctx, schedulerName, "cancel-job", bin, id.String())
		if _, timedOut := err.(*model.TimeoutError); timedOut {
			return nil, err
		}
		if err != nil {
			results[i] = model.CancelResult{ID: id, Outcome: model.CancelError, Message: WithOutput(err, out).Error()}
		}
	}
	return results, nil
}
