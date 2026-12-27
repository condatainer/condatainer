package scheduler

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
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
func parseHTCondor(_ string, lines []string) (*ScriptSpecs, error) {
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

// htcondorKnownKeys is the whitelist of submit-file keys that carry resource or
// control information. Structural keys (universe, executable, queue) are left out:
// extractHTCondorHeader handles the executable, and the rest are not directives.
var htcondorKnownKeys = map[string]bool{
	// Runtime config (parseHTCondorControl)
	"output": true, "log": true, "error": true,
	"notify_user": true, "accounting_group": true, "notification": true,
	"initialdir": true,
	// Resource spec (parseHTCondorResources)
	"request_cpus": true, "request_memory": true, "request_gpus": true,
	"+maxruntime": true, "allowed_execute_duration": true,
}

// htcondorDirectiveLines parses native HTCondor submit file lines.
//   - Comments (#), empty lines, and lines whose key is not in htcondorKnownKeys are skipped.
//   - Returns key=value directive strings for parsing by parseHTCondorControl and parseHTCondorResources.
func htcondorDirectiveLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		// Skip comments, empty lines
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Parse key from key=value or bare keyword
		key := trimmed
		if idx := strings.IndexByte(trimmed, '='); idx >= 0 {
			key = strings.TrimSpace(trimmed[:idx])
		}
		// Only collect lines with a recognized HTCondor key.
		if !htcondorKnownKeys[strings.ToLower(key)] {
			continue
		}
		out = append(out, trimmed)
	}
	return out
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
		TasksPerNode: 1,
		CpusPerTask:  defaults.CpusPerTask,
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
			rs.CpusPerTask = n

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
	one := &ResourceSpec{Nodes: 1, TasksPerNode: 1}
	if rs != nil {
		one.CpusPerTask = rs.CpusPerTask
		one.MemPerNodeMB = rs.GetMemPerTaskMB()
	}
	return one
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

	// Write unrecognized flags (RemainingFlags only contains flags not parsed into typed fields)
	for _, flag := range htcondorFullEnv(specs.RemainingFlags) {
		fmt.Fprintf(w, "%s\n", flag)
	}

	// Write resource specifications
	if specs.Control.JobName != "" {
		fmt.Fprintf(w, "+JobName = \"%s\"\n", specs.Control.JobName)
	}
	if specs.Control.Partition != "" {
		fmt.Fprintf(w, "accounting_group = %s\n", specs.Control.Partition)
	}
	if nodes := specs.Control.ExcludedNodes(); len(nodes) > 0 {
		clauses := make([]string, len(nodes))
		for i, n := range nodes {
			clauses[i] = fmt.Sprintf("(Machine != %q)", n)
		}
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

	// Resource directives -- only when Spec is available
	if specs.Spec != nil {
		if specs.Spec.CpusPerTask > 0 {
			fmt.Fprintf(w, "request_cpus = %d\n", specs.Spec.CpusPerTask)
		}
		// The one rank's memory, whether the spec gave it per node or per CPU.
		if mem := specs.Spec.GetMemPerTaskMB(); mem > 0 {
			fmt.Fprintf(w, "request_memory = %d\n", mem)
		}
		if specs.Spec.Gpu != nil && specs.Spec.Gpu.Count > 0 {
			fmt.Fprintf(w, "request_gpus = %d\n", specs.Spec.Gpu.Count)
		}
		if specs.Spec.Time > 0 {
			secs := int64(specs.Spec.Time.Seconds())
			fmt.Fprintf(w, "+MaxRuntime = %d\n", secs)
			// Only some sites act on MaxRuntime, so the job also carries the rule that ends it.
			fmt.Fprintf(w, "periodic_remove = JobStatus == 2 && time() - JobCurrentStartDate > %d\n", secs)
		}
	}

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
//   - The GPUs are GpusProvisioned (jobGpuCount).
//   - A vanilla job is one rank on one node, so Nodes and TasksPerNode are not set.
//   - https://htcondor.readthedocs.io/en/latest/users-manual/env-of-job.html
func htcondorJobResources() *ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.HTCondor.Job); !ok {
		return nil
	}
	res := &ResourceSpec{}
	if n, ok := jobAdInt("CpusProvisioned", "RequestCpus"); ok && n > 0 {
		res.CpusPerTask = int(n)
	}
	if n, ok := jobAdInt("MemoryProvisioned", "RequestMemory"); ok && n > 0 {
		res.MemPerNodeMB = n
	}
	if n := jobGpuCount(); n != nil && *n > 0 {
		res.Gpu = &GpuSpec{Count: *n}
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
