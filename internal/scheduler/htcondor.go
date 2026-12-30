package scheduler

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/utils"
)

// A dependency needs DAGMan, which is out of scope, so none is listed.
var htcondorKind = &Kind{
	Type:   SchedulerHTCondor,
	submit: "condor_submit",
	open:   func(bin string) Client { return newHTCondorClient(bin) },
	env:    jobenv.HTCondor,

	JobID:        func() string { return jobAdValue("ClusterId") },
	Resources:    htcondorJobResources,
	JobIDExpr:    jobAdExpr("ClusterId"),
	NodeNameExpr: `$(sed -n 's/^Machine = "\(.*\)"/\1/p' "$_CONDOR_MACHINE_AD" 2>/dev/null)`,

	parse:     parseHTCondor,
	parseOnly: ".sub",
	script: scriptParts{
		ext: ".sh", submitFile: htcondorSubmitFile, exports: htcondorSpec,
		jobID: jobAdLabelExpr, arrayIndex: jobAdExpr("ProcId"), arrayLine: "$((" + jobAdExpr("ProcId") + " + 1))",
	},
}

// jobAdLabelExpr is the cluster and process ID, "12.0", for the job header.
var jobAdLabelExpr = jobAdExpr("ClusterId") + "." + jobAdExpr("ProcId")

// jobAdExpr is a shell expression for an integer attribute of the job ad file, $_CONDOR_JOB_AD.
func jobAdExpr(attr string) string {
	return `$(sed -n 's/^` + attr + ` = //p' "$_CONDOR_JOB_AD" 2>/dev/null)`
}

// jobAdValue reads an attribute of the job ad file, $_CONDOR_JOB_AD, or "" outside a job.
func jobAdValue(attr string) string {
	data, err := os.ReadFile(os.Getenv(jobenv.HTCondor.Job))
	if err != nil {
		return ""
	}
	prefix := attr + " = "
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// jobAdInt is the first of attrs in the job ad that holds a whole number, and whether one did.
//   - An attribute that is an expression, such as a RequestMemory computed at match time, is skipped.
func jobAdInt(attrs ...string) (int64, bool) {
	for _, attr := range attrs {
		if n, err := strconv.ParseInt(jobAdValue(attr), 10, 64); err == nil && n >= 0 {
			return n, true
		}
	}
	return 0, false
}

// parseHTCondor reads a submit file, in its own key = value lines.
//   - ScriptPath is the executable it names. A relative one is resolved against initialdir, else against the current directory.
//   - A line that is neither read nor replaced goes to RemainingFlags, and so to the job.
func parseHTCondor(path string, lines []string, _ Host) (*ScriptSpecs, error) {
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
	return parseScript(executable, lines, htcondorDirectiveLines, parseHTCondorControl, parseHTCondorResources)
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
			initialDir = absPath(val)
		}
		if executable != "" && initialDir != "" {
			break
		}
	}
	return
}

// parseHTCondorControl consumes job control directives (name, I/O, email) from the directive list.
// Returns the populated RuntimeConfig, unconsumed directives, and any critical error.
func parseHTCondorControl(directives []string) (RuntimeConfig, []string, error) {
	var rc RuntimeConfig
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
			rc.WorkDir = absPath(value)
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
//   - Returns a nil ResourceSpec and the reason on a parse error (unparsed).
func parseHTCondorResources(directives []string) (*ResourceSpec, []string, error) {
	defaults := GetSpecDefaults()
	rs := &ResourceSpec{
		Nodes:        1, // HTCondor is inherently single-node
		RanksPerNode: 1,
		CpusPerRank:  defaults.CpusPerRank,
		MemPerNodeMB: defaults.MemPerNodeMB,
		Time:         defaults.Time,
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
				return nil, directives, directiveError(flag, err)
			}
			rs.CpusPerRank = n

		case "request_memory":
			mem, err := parseHTCondorMemory(value)
			if err != nil {
				return nil, directives, directiveError(flag, err)
			}
			rs.MemPerNodeMB = mem

		case "request_gpus":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, directives, directiveError(flag, err)
			}
			rs.Gpu = &GpuSpec{
				Type:  "gpu",
				Count: n,
				Raw:   value,
			}

		case "+maxruntime", "allowed_execute_duration":
			secs, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, directives, directiveError(flag, err)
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
			noteEnvOverride("Your script sets "+strings.TrimSpace(flag), full)
		}
	}
	return append(rest, full)
}

// htcondorSpec is what an HTCondor job exports: always one rank on one node, with the memory of that rank.
func htcondorSpec(rs *ResourceSpec) *ResourceSpec {
	one := &ResourceSpec{Nodes: 1, RanksPerNode: 1}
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

// htcondorSubmitFile is the submit file of a job that runs script.
func htcondorSubmitFile(job *JobSpec, script string) []byte {
	specs := job.Specs
	w := &bytes.Buffer{}

	// Write submit file header
	fmt.Fprintln(w, "# HTCondor Submit File")
	fmt.Fprintln(w, "universe = vanilla")
	fmt.Fprintf(w, "executable = %s\n", script)
	fmt.Fprintln(w, "transfer_executable = false")
	if specs.Control.WorkDir != "" {
		fmt.Fprintf(w, "initialdir = %s\n", specs.Control.WorkDir)
	}
	fmt.Fprintln(w, "")

	// Write unrecognized flags (RemainingFlags only contains flags not parsed into typed fields).
	// A key counts once, so the script's own value of one written below is joined with it.
	requirements, flags := takeSubmitValue(specs.RemainingFlags, "requirements")
	remove, flags := takeSubmitValue(flags, "periodic_remove")
	for _, flag := range htcondorFullEnv(flags) {
		fmt.Fprintf(w, "%s\n", flag)
	}

	// Write resource specifications
	if specs.Control.JobName != "" {
		fmt.Fprintf(w, "+JobName = \"%s\"\n", specs.Control.JobName)
	}
	if specs.Control.Partition != "" {
		fmt.Fprintf(w, "accounting_group = %s\n", specs.Control.Partition)
	}
	var clauses []string
	if requirements != "" {
		clauses = append(clauses, "("+requirements+")")
	}
	for _, n := range specs.Control.ExcludedNodes() {
		clauses = append(clauses, fmt.Sprintf("(Machine != %q)", n))
	}
	if len(clauses) > 0 {
		fmt.Fprintf(w, "requirements = %s\n", strings.Join(clauses, " && "))
	}

	// Output/error/log
	if specs.Control.Stdout != "" {
		fmt.Fprintf(w, "output = %s\n", specs.Control.AbsStdout())
	}
	if specs.Control.Stderr != "" {
		fmt.Fprintf(w, "error = %s\n", specs.Control.AbsStderr())
	}
	fmt.Fprintf(w, "log = %s.condor.log\n", strings.TrimSuffix(script, ".sh"))

	// A job over its memory is held, and would stay in the queue. It is ended instead.
	ends := []string{fmt.Sprintf("(JobStatus == 5 && HoldReasonCode == %d)", htcondorHoldMemory)}

	// Resource directives -- only when Spec is available
	if specs.Spec != nil {
		if specs.Spec.CpusPerRank > 0 {
			fmt.Fprintf(w, "request_cpus = %d\n", specs.Spec.CpusPerRank)
		}
		// The one rank's memory, whether the spec gave it per node or per CPU.
		if mem := specs.Spec.GetMemPerRankMB(); mem > 0 {
			fmt.Fprintf(w, "request_memory = %d\n", mem)
		}
		if specs.Spec.Gpu != nil && specs.Spec.Gpu.Count > 0 {
			fmt.Fprintf(w, "request_gpus = %d\n", specs.Spec.Gpu.Count)
		}
		if specs.Spec.Time > 0 {
			secs := int64(specs.Spec.Time.Seconds())
			fmt.Fprintf(w, "+MaxRuntime = %d\n", secs)
			// Only some sites act on MaxRuntime, so the job also carries the rule that ends it.
			ends = append(ends, fmt.Sprintf("(JobStatus == 2 && time() - JobCurrentStartDate > %d)", secs))
		}
	}
	if remove != "" {
		ends = append(ends, "("+remove+")")
	}
	fmt.Fprintf(w, "periodic_remove = %s\n", strings.Join(ends, " || "))

	// Email notifications
	if specs.Control.EmailOnBegin || specs.Control.EmailOnEnd || specs.Control.EmailOnFail {
		if specs.Control.EmailOnBegin && specs.Control.EmailOnEnd && specs.Control.EmailOnFail {
			fmt.Fprintln(w, "notification = Always")
		} else if specs.Control.EmailOnEnd {
			fmt.Fprintln(w, "notification = Complete")
		} else if specs.Control.EmailOnFail {
			fmt.Fprintln(w, "notification = Error")
		}
	} else {
		fmt.Fprintln(w, "notification = Never")
	}
	if specs.Control.MailUser != "" {
		fmt.Fprintf(w, "notify_user = %s\n", specs.Control.MailUser)
	}

	// Queue directive
	fmt.Fprintln(w, "")
	if job.Array != nil {
		if job.Array.Limit > 0 {
			// At most this many jobs of the cluster are in the queue at once.
			fmt.Fprintf(w, "max_materialize = %d\n", job.Array.Limit)
		}
		fmt.Fprintf(w, "queue %d\n", job.Array.Count)
	} else {
		fmt.Fprintln(w, "queue")
	}

	return w.Bytes()
}

// htcondorJobResources reads what the slot gave the job from its job ad, $_CONDOR_JOB_AD.
//   - HTCondor sets no variable with the request. The job ad holds it.
//   - CpusProvisioned and MemoryProvisioned (MiB) are what the slot gave, which may be more than requested. RequestCpus and RequestMemory are read without them.
//   - The GPUs are GpusProvisioned. HTCondor sets CUDA_VISIBLE_DEVICES=10000 in a job without GPUs, to hide them.
//   - A vanilla job is one rank on one node, so Nodes and RanksPerNode are not set.
//   - https://htcondor.readthedocs.io/en/latest/users-manual/env-of-job.html
func htcondorJobResources() *ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.HTCondor.Job); !ok {
		return nil
	}
	res := &ResourceSpec{}
	if n, ok := jobAdInt("CpusProvisioned", "RequestCpus"); ok && n > 0 {
		res.CpusPerRank = int(n)
	}
	if n, ok := jobAdInt("MemoryProvisioned", "RequestMemory"); ok && n > 0 {
		res.MemPerNodeMB = n
	}
	if n, ok := jobAdInt("GpusProvisioned", "RequestGPUs"); ok && n > 0 {
		res.Gpu = &GpuSpec{Count: int(n)}
	}
	return res
}

// parseHTCondorMemory parses HTCondor memory specifications.
// HTCondor default unit is MB if no suffix is provided.
func parseHTCondorMemory(memStr string) (int64, error) {
	memStr = strings.TrimSpace(memStr)
	if memStr == "" {
		return 0, fmt.Errorf("%w: empty memory string", ErrInvalidMemoryFormat)
	}

	// Check if it's a plain number (default MB in HTCondor)
	if val, err := strconv.ParseInt(memStr, 10, 64); err == nil {
		return val, nil
	}

	// Try with unit suffix
	return parseMemoryMB(memStr)
}
