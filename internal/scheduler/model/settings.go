package model

import (
	"fmt"
	"regexp"

	"github.com/condatainer/condatainer/internal/settings"
)

var (
	keyNcpu = settings.Int("scheduler.ncpu",
		settings.Order(7),
		settings.Default(1), settings.Min(1),
		settings.Help("CPUs for a job or a run when the script does not set them."))

	keyMem = settings.MemoryMB("scheduler.mem",
		settings.Order(8),
		settings.Default("2G"),
		settings.Help("Memory for a job or a run when the script does not set it."),
		settings.Suggest("2g", "4g", "8g", "16g"))

	keyTime = settings.Walltime("scheduler.time",
		settings.Order(9),
		settings.Default("2h"),
		settings.Help("Time limit for a job when the script does not set one."),
		settings.Suggest("1h", "2h", "4h", "8h"))

	keyExcludeNodes = settings.List("scheduler.exclude_nodes",
		settings.Order(10), settings.MergeLists(),
		settings.Validate(ValidateNodeName),
		settings.Help("Nodes jobs must not run on, as the scheduler names them. PBS refuses it."))
)

// ExcludeNodes is the nodes every submitted job is kept off, in the scheduler's own names.
func ExcludeNodes() []string { return keyExcludeNodes.Get() }

// nodeNamePattern is a host name: letters, digits, dots, dashes and underscores. The
// name is written into a job script, so nothing the shell or a submit file reads is allowed.
var nodeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidateNodeName returns an error for a name that is not a plain host name.
func ValidateNodeName(name string) error {
	if !nodeNamePattern.MatchString(name) {
		return fmt.Errorf("%q is not a node name", name)
	}
	return nil
}

// ValidateNodeNames returns an error for the first name that is not a plain host name.
func ValidateNodeNames(names []string) error {
	for _, n := range names {
		if err := ValidateNodeName(n); err != nil {
			return err
		}
	}
	return nil
}

// DefaultSpec is the resource request for what a script does not set.
func DefaultSpec() ResourceSpec {
	return ResourceSpec{CpusPerRank: keyNcpu.Get(), MemPerNodeMB: keyMem.Get(), Time: keyTime.Get()}
}
