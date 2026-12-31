package model

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Common errors
var (
	// ErrSchedulerNotFound indicates that no scheduler's submit command is on PATH
	ErrSchedulerNotFound = errors.New("no job scheduler found")

	// ErrSchedulerBin indicates that scheduler.bin names a command that cannot be run here
	ErrSchedulerBin = errors.New("scheduler.bin cannot be run here")

	// ErrSchedulerType indicates that scheduler.bin is the submit command of another scheduler than scheduler.type
	ErrSchedulerType = errors.New("scheduler.bin and scheduler.type do not match")

	// ErrSchedulerUnsupported indicates a submit command of a scheduler with no support
	ErrSchedulerUnsupported = errors.New("scheduler not supported")

	// ErrSubmitOff indicates that the config or --no-submit turns submission off
	ErrSubmitOff = errors.New("job submission is off (scheduler.submit_job)")

	// ErrScriptNotFound indicates the script file was not found
	ErrScriptNotFound = errors.New("script file not found")

	// ErrInvalidHeader indicates a #KEY: header whose value does not parse
	ErrInvalidHeader = errors.New("invalid script header")

	// ErrInvalidScriptFormat indicates the script has invalid format
	ErrInvalidScriptFormat = errors.New("invalid script format")

	// ErrJobSubmissionFailed indicates job submission failed
	ErrJobSubmissionFailed = errors.New("job submission failed")

	// ErrJobIDUnknown indicates the scheduler took the job and its ID could not be read
	ErrJobIDUnknown = errors.New("the job was submitted and may run, but its ID is unknown")

	// ErrClusterInfoUnavailable indicates cluster information is not available
	ErrClusterInfoUnavailable = errors.New("cluster information unavailable")

	// ErrInvalidGpuSpec indicates GPU specification is invalid
	ErrInvalidGpuSpec = errors.New("invalid GPU specification")

	// ErrInvalidTimeFormat indicates time format is invalid
	ErrInvalidTimeFormat = errors.New("invalid time format")

	// ErrExecUnsupported indicates the scheduler has no way to run a command inside an existing job from outside it
	ErrExecUnsupported = errors.New("scheduler cannot run a command inside a job")

	// ErrExcludeNodesUnsupported indicates the scheduler has no way to keep a job off named nodes
	ErrExcludeNodesUnsupported = errors.New("scheduler cannot exclude nodes")

	// ErrDependencyEnded indicates a job to wait for has ended in a way that never lets the new job start
	ErrDependencyEnded = errors.New("the job would never start")

	// ErrArrayLimitUnsupported indicates the scheduler takes no limit on the running tasks of an array
	ErrArrayLimitUnsupported = errors.New("scheduler cannot limit the running tasks of an array")

	// ErrControlChar indicates a value for a job script line holds a control character
	ErrControlChar = errors.New("a job script line cannot hold a control character")

	// ErrInvalidMemoryFormat indicates memory format is invalid
	ErrInvalidMemoryFormat = errors.New("invalid memory format")
)

// SubmissionError represents an error during job submission
type SubmissionError struct {
	Scheduler string // Scheduler name
	JobName   string // Job name
	Output    string // Scheduler output
	Err       error  // Underlying error
}

func (e *SubmissionError) Error() string {
	if e.Output != "" {
		return fmt.Sprintf("%s submission failed for job %s: %v\nOutput: %s",
			e.Scheduler, e.JobName, e.Err, e.Output)
	}
	return fmt.Sprintf("%s submission failed for job %s: %v",
		e.Scheduler, e.JobName, e.Err)
}

func (e *SubmissionError) Unwrap() error {
	return e.Err
}

// ClusterError represents an error querying cluster information
type ClusterError struct {
	Scheduler string // Scheduler name
	Operation string // Operation that failed (e.g., "query GPUs", "get limits")
	Err       error  // Underlying error
}

func (e *ClusterError) Error() string {
	return fmt.Sprintf("%s cluster error during %s: %v",
		e.Scheduler, e.Operation, e.Err)
}

func (e *ClusterError) Unwrap() error {
	return e.Err
}

// ScriptCreationError represents an error creating a batch script
type ScriptCreationError struct {
	JobName string // Job name
	Path    string // Script path
	Err     error  // Underlying error
}

func (e *ScriptCreationError) Error() string {
	return fmt.Sprintf("failed to create script for job %s at %s: %v",
		e.JobName, e.Path, e.Err)
}

func (e *ScriptCreationError) Unwrap() error {
	return e.Err
}

// JobIDUnknown is ErrJobIDUnknown with what the scheduler printed, if anything.
func JobIDUnknown(output []byte) error {
	text := strings.TrimSpace(string(output))
	if text == "" {
		return ErrJobIDUnknown
	}
	return fmt.Errorf("%w\nOutput: %s", ErrJobIDUnknown, text)
}

// NewSubmissionError creates a new SubmissionError
func NewSubmissionError(scheduler string, jobName string, output string, err error) *SubmissionError {
	return &SubmissionError{
		Scheduler: scheduler,
		JobName:   jobName,
		Output:    output,
		Err:       err,
	}
}

// NewClusterError creates a new ClusterError
func NewClusterError(scheduler string, operation string, err error) *ClusterError {
	return &ClusterError{
		Scheduler: scheduler,
		Operation: operation,
		Err:       err,
	}
}

// NewScriptCreationError creates a new ScriptCreationError
func NewScriptCreationError(jobName string, path string, err error) *ScriptCreationError {
	return &ScriptCreationError{
		JobName: jobName,
		Path:    path,
		Err:     err,
	}
}

// TimeoutError represents a scheduler command that exceeded the configured timeout
type TimeoutError struct {
	Scheduler string
	Operation string
	Timeout   time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("%s: %q timed out after %s", e.Scheduler, e.Operation, e.Timeout)
}
