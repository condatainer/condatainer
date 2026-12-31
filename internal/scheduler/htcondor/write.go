package htcondor

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// htcondorSubmitFile is the submit file of a job that runs script.
func htcondorSubmitFile(job *model.JobSpec, script string) []byte {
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
			// A site can refuse a number without a unit.
			fmt.Fprintf(w, "request_memory = %dMB\n", mem)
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

// htcondorMemoryRe is an amount of memory: a number and K, M, G or T, with or without a B.
var htcondorMemoryRe = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*(?:([KMGT])B?)?$`)

// parseHTCondorMemory reads the value of request_memory in MB, rounded up as HTCondor does. A number without a unit is MB.
func parseHTCondorMemory(memStr string) (int64, error) {
	m := htcondorMemoryRe.FindStringSubmatch(strings.TrimSpace(memStr))
	if m == nil {
		return 0, fmt.Errorf("%w: %q", model.ErrInvalidMemoryFormat, memStr)
	}
	value, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", model.ErrInvalidMemoryFormat, memStr)
	}
	switch strings.ToUpper(m[2]) {
	case "K":
		value /= 1024
	case "G":
		value *= 1024
	case "T":
		value *= 1024 * 1024
	}
	return int64(math.Ceil(value)), nil
}
