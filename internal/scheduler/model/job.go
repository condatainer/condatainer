package model

import "fmt"

// ArraySpec describes an input-file-driven array job.
// Each task processes one line from InputFile using the scheduler's
// native array mechanism. Limit=0 means no concurrency cap.
type ArraySpec struct {
	InputFile  string   // Absolute path to input list (one entry per line)
	Count      int      // Non-empty line count; computed by cmd/run.go
	Limit      int      // Max concurrently running tasks (0 = unlimited)
	ArgCount   int      // Number of shell-split tokens per line (all lines must match)
	SampleArgs []string // Tokens from the first line, for dry-run display
	BlankLines []int    // 1-based line numbers of all blank lines (nil = none)
}

// Dependency types for job submission.
const (
	DependencyAfterOK    = "afterok"    // Run only if all dependency jobs succeeded
	DependencyAfterNotOK = "afternotok" // Run only if any dependency job failed
	DependencyAfterAny   = "afterany"   // Run regardless of dependency job outcome
)

// Dependency represents a typed job dependency for submission.
type Dependency struct {
	Type   string   // DependencyAfterOK, DependencyAfterNotOK, or DependencyAfterAny
	JobIDs []string // Job IDs to depend on
}

// HeaderRow is a named value in the header a job prints to its log.
type HeaderRow struct {
	Name, Value string
}

// JobSpec represents specifications for submitting a batch job
type JobSpec struct {
	Name           string       // Job name (for temp and log file naming)
	Command        string       // One simple command, which a here-document may follow. With HandlesStop it may be any shell text
	HandlesStop    bool         // Command traps a stop itself, so the script adds no trap
	Specs          *ScriptSpecs // Job specifications
	DepJobIDs      []string     // Job IDs this job depends on (always afterok, used by build chain)
	Metadata       []HeaderRow  // Extra rows of the log header, in the order printed
	OverrideOutput bool         // If true, always set Stdout/Stderr from Name (ignores script directives)
	Array          *ArraySpec   // Non-nil → emit array job directives
	KeepScript     bool         // If true, skip self-removal of the generated script after execution
	UniqueName     bool         // If true, the script is created only when its path is free; a taken path fails with os.ErrExist
}

// Range is the range of an array's tasks, such as "1-9", or "1-9%2" with at most 2 at once.
func (a *ArraySpec) Range() string {
	r := fmt.Sprintf("1-%d", a.Count)
	if a.Limit > 0 {
		r += fmt.Sprintf("%%%d", a.Limit)
	}
	return r
}
