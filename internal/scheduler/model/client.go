package model

import "context"

// Client runs the commands of the scheduler on this machine. One exists only when its submit command was found.
type Client interface {
	// Kind is what is known of the scheduler without running a command.
	Kind() *Kind

	// Bin is the path of its submit command.
	Bin() string

	// Version asks the scheduler for its version, "" when it does not answer.
	Version(ctx context.Context) string

	// Submit submits a job script and returns the ID of the job. A dependency the scheduler cannot express is refused.
	Submit(ctx context.Context, scriptPath string, deps []Dependency) (JobID, error)

	// States returns the state of each job the IDs name.
	//   - JobNotFound says the scheduler answered and has no record of the job.
	//   - An error means it did not answer for them all, so nothing is known.
	States(ctx context.Context, ids []JobID) (map[JobID]JobState, error)

	// Cancel cancels the current user's jobs the IDs name and returns a result for each ID, in order.
	//   - An ID that is an array cancels every task, and a task ID cancels that task.
	//   - A failure of the call itself, as opposed to one ID, is an error.
	//   - A job that is already gone may be a CancelError. The caller asks States.
	Cancel(ctx context.Context, ids []JobID) ([]CancelResult, error)

	// ClusterInfo asks the cluster once for its partitions, their limits and its GPUs.
	//   - An error means nothing was learned, and says why. It is not remembered, so the next call asks again.
	//   - A scheduler that takes several queries returns what it learned when only some failed.
	ClusterInfo(ctx context.Context) (*ClusterInfo, error)
}

// JobLister is a Client that lists and looks up jobs.
//   - ListJobs returns the current user's jobs that wait or run, one JobInfo per array task.
//   - LookupJobs returns the jobs the IDs name, also after they left the queue, one JobInfo per array task.
//     An ID the scheduler has no record of is a JobInfo in state JobNotFound, and one it could not
//     look up is JobUnknown.
type JobLister interface {
	ListJobs(ctx context.Context, opts ListOptions) ([]JobInfo, error)
	LookupJobs(ctx context.Context, ids []JobID) ([]JobInfo, error)
}

// GraphSubmitter is a Client that submits jobs that wait for each other in one call, for a scheduler that has no dependency on a job that exists.
type GraphSubmitter interface {
	// SubmitGraph submits jobs, each after the ones it waits for, and returns the one ID that stands for all of them.
	SubmitGraph(ctx context.Context, jobs []WrittenNode) (JobID, error)
}

// NodeExec is a Client that can run a process on the node of a running job.
type NodeExec interface {
	// JobExecCommand is the command that runs a process there, with its stdin and stdout attached to the caller.
	// The caller appends the program and its arguments.
	JobExecCommand(jobID string) ([]string, error)
}
