package htcondor

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// parseHTCondor reads a submit file, in its own key = value lines.
//   - ScriptPath is the executable it names. A relative one is resolved against initialdir, else against the current directory.
//   - A line that is neither read nor replaced goes to RemainingFlags, and so to the job.
//   - The parallel universe leaves the file unparsed, since its job runs on several machines.
//   - A file with an executable asks for a job, also when no other line is a directive.
//   - A file with no time that is read here has none. Another scheduler gives it the default, since the site's own lines are lost there.
func parseHTCondor(path string, lines []string, h model.Host) (*model.ScriptSpecs, error) {
	lines, queue := submitStatements(lines)
	warnReplacedSubmitLines(path, lines, queue)
	executable, initialDir := extractHTCondorHeader(lines)
	if executable != "" && !filepath.IsAbs(executable) {
		if initialDir != "" {
			executable = filepath.Join(initialDir, executable)
		} else if abs, err := filepath.Abs(executable); err == nil {
			executable = abs
		}
	}
	resources := parseHTCondorResources
	if i := slices.IndexFunc(lines, isParallelUniverse); i >= 0 {
		resources = func(directives []string) (*model.ResourceSpec, []string, error) {
			return nil, directives, fmt.Errorf("%s: a job on several machines is not supported", lines[i])
		}
	}
	specs, err := directive.Parse(executable, lines, htcondorDirectiveLines, parseHTCondorControl, resources)
	if err != nil {
		return nil, err
	}
	specs.HasDirectives = specs.HasDirectives || executable != ""
	if h.Bin == "" && specs.Spec != nil && specs.Spec.Time == 0 {
		specs.Spec.Time = model.GetSpecDefaults().Time
	}
	return specs, nil
}

// isParallelUniverse reports whether a line asks for the parallel universe, which HTCondor also names by its number.
func isParallelUniverse(line string) bool {
	_, value, _ := strings.Cut(line, "=")
	value = strings.TrimSpace(value)
	return submitKey(line) == "universe" && (strings.EqualFold(value, "parallel") || value == "11")
}

// submitStatements returns the statements of a submit file before its first queue statement, and that statement.
//   - Comments and empty lines are left out.
//   - A line that ends in a backslash is joined with the next one.
func submitStatements(lines []string) (statements []string, queue string) {
	joined := ""
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if head, more := strings.CutSuffix(line, "\\"); more {
			joined += head
			continue
		}
		line, joined = joined+line, ""
		if word := strings.Fields(line)[0]; strings.EqualFold(word, "queue") && submitKey(line) == "" {
			return statements, line
		}
		statements = append(statements, line)
	}
	if joined != "" {
		statements = append(statements, joined)
	}
	return statements, ""
}

// submitKey is the key of a "key = value" line in lower case, or "" for another statement.
func submitKey(line string) string {
	key, _, ok := strings.Cut(line, "=")
	if key = strings.TrimSpace(key); !ok || strings.ContainsAny(key, " \t") {
		return ""
	}
	return strings.ToLower(key)
}

// htcondorReplacedKeys are the submit-file keys that describe the user's executable. The job runs a script of CondaTainer,
// which has lines of its own for them. The value is whether the user is told that the line has no effect.
var htcondorReplacedKeys = map[string]bool{
	"universe": false, "executable": false, "transfer_executable": false, "log": false,
	"arguments": true, "docker_image": true, "container_image": true,
}

var warnedSubmitLines sync.Map

// warnReplacedSubmitLines warns once per submit file about the lines that have no effect on the job.
func warnReplacedSubmitLines(path string, statements []string, queue string) {
	var ignored []string
	for _, line := range statements {
		if htcondorReplacedKeys[submitKey(line)] {
			ignored = append(ignored, strconv.Quote(line))
		}
	}
	if f := strings.Fields(queue); len(f) > 1 && !slices.Equal(f[1:], []string{"1"}) {
		ignored = append(ignored, strconv.Quote(queue))
	}
	if len(ignored) == 0 {
		return
	}
	if _, seen := warnedSubmitLines.LoadOrStore(path, true); !seen {
		utils.PrintWarning("%s: ignoring %s", path, strings.Join(ignored, ", "))
	}
}

// htcondorDirectiveLines returns the statements of a submit file but those CondaTainer replaces.
func htcondorDirectiveLines(statements []string) []string {
	return slices.DeleteFunc(slices.Clone(statements), func(line string) bool {
		_, replaced := htcondorReplacedKeys[submitKey(line)]
		return replaced
	})
}

// extractHTCondorHeader scans submit file lines for the executable and initialdir values.
// Both may affect relative path resolution: a relative executable is resolved against
// initialdir when present (HTCondor's documented behaviour).
func extractHTCondorHeader(lines []string) (executable, initialDir string) {
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || trimmed == "" {
			continue
		}
		parts := strings.SplitN(trimmed, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(strings.ToLower(parts[0]))
		val := strings.TrimSpace(parts[1])
		switch key {
		case "executable":
			executable = val
		case "initialdir":
			initialDir = directive.AbsPath(val)
		}
		if executable != "" && initialDir != "" {
			break
		}
	}
	return
}

// parseHTCondorControl consumes job control directives (name, I/O, email) from the directive list.
// Returns the populated RuntimeConfig, unconsumed directives, and any critical error.
func parseHTCondorControl(directives []string) (model.RuntimeConfig, []string, error) {
	var rc model.RuntimeConfig
	var unconsumed []string

	for _, flag := range directives {
		parts := strings.SplitN(flag, "=", 2)
		if len(parts) != 2 {
			unconsumed = append(unconsumed, flag)
			continue
		}

		key := strings.TrimSpace(strings.ToLower(parts[0]))
		value := strings.TrimSpace(parts[1])
		consumed := true

		switch key {
		case "output":
			rc.Stdout = value
		case "error":
			rc.Stderr = value
		case "notify_user":
			rc.MailUser = value
		case "accounting_group":
			rc.Partition = value
		case "initialdir":
			rc.WorkDir = directive.AbsPath(value)
		case "notification":
			switch strings.ToLower(value) {
			case "always":
				rc.EmailOnBegin = true
				rc.EmailOnEnd = true
				rc.EmailOnFail = true
			case "complete":
				rc.EmailOnEnd = true
			case "error":
				rc.EmailOnFail = true
			case "never":
				rc.EmailOnBegin = false
				rc.EmailOnEnd = false
				rc.EmailOnFail = false
			}
		default:
			consumed = false
		}

		if !consumed {
			unconsumed = append(unconsumed, flag)
		}
	}

	return rc, unconsumed, nil
}

// parseHTCondorResources consumes compute resource directives from the directive list.
//   - Returns a populated ResourceSpec and any remaining (unrecognized) directives.
//   - Time is 0 when no line sets one.
//   - Returns a nil ResourceSpec and the reason on a parse error (unparsed).
func parseHTCondorResources(directives []string) (*model.ResourceSpec, []string, error) {
	defaults := model.GetSpecDefaults()
	rs := &model.ResourceSpec{
		Nodes:        1, // HTCondor is inherently single-node
		RanksPerNode: 1,
		CpusPerRank:  defaults.CpusPerRank,
		MemPerNodeMB: defaults.MemPerNodeMB,
	}

	var remaining []string

	for _, flag := range directives {
		parts := strings.SplitN(flag, "=", 2)
		if len(parts) != 2 {
			remaining = append(remaining, flag)
			continue
		}

		key := strings.TrimSpace(strings.ToLower(parts[0]))
		value := strings.TrimSpace(parts[1])
		recognized := true

		switch key {
		case "request_cpus":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, directives, directive.ValueError(flag, err)
			}
			rs.CpusPerRank = n

		case "request_memory":
			mem, err := parseHTCondorMemory(value)
			if err != nil {
				return nil, directives, directive.ValueError(flag, err)
			}
			rs.MemPerNodeMB = mem

		case "request_gpus":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, directives, directive.ValueError(flag, err)
			}
			rs.Gpu = &model.GpuSpec{
				Type:  "gpu",
				Count: n,
				Raw:   value,
			}

		case "+maxruntime", "allowed_execute_duration":
			secs, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, directives, directive.ValueError(flag, err)
			}
			rs.Time = time.Duration(secs) * time.Second

		default:
			recognized = false
		}

		if !recognized {
			remaining = append(remaining, flag)
		}
	}

	return rs, remaining, nil
}

// htcondorFullEnv returns flags with getenv set to True, so the job gets the
// whole submit environment. A script's own getenv that asked for less is
// replaced, and the user is told. A site that refuses getenv = True fails the
// submission with HTCondor's own message.
func htcondorFullEnv(flags []string) []string {
	const full = "getenv = True"
	rest := make([]string, 0, len(flags)+1)
	for _, flag := range flags {
		key, value, ok := strings.Cut(flag, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "getenv") {
			rest = append(rest, flag)
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(value), "true") {
			directive.NoteEnvOverride("Your script sets "+strings.TrimSpace(flag), full)
		}
	}
	return append(rest, full)
}

// htcondorSpec is what an HTCondor job exports: always one rank on one node, with the memory of that rank.
func htcondorSpec(rs *model.ResourceSpec) *model.ResourceSpec {
	one := &model.ResourceSpec{Nodes: 1, RanksPerNode: 1}
	if rs != nil {
		one.CpusPerRank = rs.CpusPerRank
		one.MemPerNodeMB = rs.GetMemPerRankMB()
	}
	return one
}

// htcondorHoldMemory is the HoldReasonCode of a job that went over the memory it asked for.
//   - https://htcondor.readthedocs.io/en/latest/classad-attributes/job-classad-attributes.html
const htcondorHoldMemory = 34

// takeSubmitValue returns the last value flags give key, or "", and the flags without it.
func takeSubmitValue(flags []string, key string) (value string, rest []string) {
	for _, flag := range flags {
		if submitKey(flag) != key {
			rest = append(rest, flag)
			continue
		}
		_, value, _ = strings.Cut(flag, "=")
		value = strings.TrimSpace(value)
	}
	return value, rest
}
