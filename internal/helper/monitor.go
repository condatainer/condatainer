package helper

import "reflect"

// PollResult is the outcome of one non-blocking pass over a helper's events file.
type PollResult struct {
	NewMessages []MessageLine
	NewOffset   int64
	Start       *StartState // non-nil when a "start" event appears in this window
	Ready       *ReadyState // non-nil when a "ready" event appears in this window
	Done        *DoneState  // non-nil when a "done" event appears in this window
}

// PollOnce reads new events from the helper's events file starting at offset.
// Returns new messages, a start state, a ready state and a done state (each if its event
// fell within this window), and the advanced byte offset for the next call.
// A start begins a new run of the job, so a ready or done event before it does not count.
func PollOnce(id string, offset int64) PollResult {
	events, newOffset, _ := ReadEventsFrom(id, offset)
	result := PollResult{NewOffset: newOffset}
	for _, ev := range events {
		switch ev.Type {
		case "msg":
			result.NewMessages = append(result.NewMessages, MessageLine{
				Level: ev.Level, Text: ev.Text, Ts: ev.Ts, End: ev.End,
			})
		case "start":
			result.Start = &StartState{Node: ev.Node, JobID: ev.JobID, Timestamp: ev.Ts}
			result.Ready, result.Done = nil, nil
		case "ready":
			result.Ready = &ReadyState{
				Port:        ev.Port,
				Node:        ev.Node,
				Timestamp:   ev.Ts,
				WalltimeSec: ev.WalltimeSec,
				JobID:       ev.JobID,
				URLPath:     ev.URLPath,
				ExternalURL: ev.ExternalURL,
			}
		case "done":
			result.Done = ev.done()
		}
	}
	return result
}

// RecordStartReady records the start and ready events of a run that its history record does not hold yet, and applies them to r.
//   - It lets a command show the node and link of a run no watcher or dashboard recorded.
func RecordStartReady(r *HelperRun) {
	polled := PollOnce(r.ID, 0)
	if polled.Start == nil && polled.Ready == nil {
		return
	}
	apply := func(run *HelperRun) {
		if polled.Start != nil {
			run.ApplyStart(polled.Start)
		}
		if polled.Ready != nil && run.LastStart == nil { // else it is of the run before
			run.ApplyReady(polled.Ready)
		}
	}
	recorded := *r
	apply(r)
	if !reflect.DeepEqual(recorded, *r) {
		_ = UpdateHistoryRun(r.ID, apply)
	}
}
