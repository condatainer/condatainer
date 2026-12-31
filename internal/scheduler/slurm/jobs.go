package slurm

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils/units"
)

var slurmJobIDRe = regexp.MustCompile(`^([0-9]+)(_[0-9]+)?$`)

// parseSlurmJobID reads the ID of a job or an array, "245068", or of a task, "245068_4".
func parseSlurmJobID(text string) (model.JobID, bool) {
	m := slurmJobIDRe.FindStringSubmatch(text)
	switch {
	case m == nil:
		return model.JobID{}, false
	case m[2] != "":
		return model.JobID{Job: m[1], Task: text}, true
	}
	return model.JobID{Job: m[1]}, true
}

// slurmTaskID is the ID of the task of array with this index.
func slurmTaskID(array, index string) model.JobID {
	return model.JobID{Job: array, Task: array + "_" + index}
}

// squeueField is a squeue -O field and the width it is printed in.
type squeueField struct {
	name  string
	width int
}

// squeueListFields are the fields every listing reads.
// A value is cut to its width, so each width is the longest value the field can hold in practice.
var squeueListFields = []squeueField{
	{"ArrayJobID", 20}, {"ArrayTaskID", 12}, {"Name", 128}, {"State", 24}, {"Reason", 48},
	{"Partition", 128}, {"NodeList", 512}, {"TimeUsed", 20}, {"TimeLimit", 20},
	{"tres-alloc", 200}, {"tres-per-node", 120}, {"tres-per-job", 120}, {"tres-per-socket", 120}, {"tres-per-task", 120}, {"sct", 16},
	{"Dependency", 300},
	{"NumTasks", 12}, {"NTPerNode", 8}, {"cpus-per-task", 12},
}

// squeueFullFields are the fields added when a listing is read in full.
var squeueFullFields = []squeueField{
	{"SubmitTime", 24}, {"StartTime", 24}, {"EndTime", 24}, {"STDOUT", 1024}, {"STDERR", 1024},
}

// squeueFormat is the -O argument for fields. Each field has a width and ends in "|", which the
// reader checks to know that no value was shifted.
func squeueFormat(fields []squeueField) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f.name + ":" + strconv.Itoa(f.width) + "|"
	}
	return strings.Join(parts, ",")
}

// squeueRecord is the values of one squeue line by field name. A value with no trailing padding
// filled its width and was cut, and its name is in cut.
type squeueRecord struct {
	value map[string]string
	cut   map[string]bool
}

// splitSqueueLine cuts a line at the widths of fields and checks the "|" that ends each.
func splitSqueueLine(line string, fields []squeueField) (squeueRecord, error) {
	rec := squeueRecord{value: make(map[string]string, len(fields)), cut: map[string]bool{}}
	pos := 0
	for _, f := range fields {
		end := pos + f.width
		if end >= len(line) || line[end] != '|' {
			return rec, fmt.Errorf("field %s is not %d wide: %q", f.name, f.width, line)
		}
		raw := line[pos:end]
		rec.value[f.name] = strings.TrimRight(raw, " ")
		rec.cut[f.name] = !strings.HasSuffix(raw, " ")
		pos = end + 1
	}
	return rec, nil
}

// slurmToolEnv is the environment of a call to a SLURM command. The user's defaults for that command,
// the variables that start with prefix, are removed: they filter, sort and reshape what the command
// does, and no option switches each of them off. standardTime sets the time format to the standard one.
// Variables that point at the cluster, such as SLURM_CONF, stay.
func slurmToolEnv(prefix string, standardTime bool) []string {
	env := command.Env()
	if env == nil {
		env = os.Environ()
	}
	kept := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) || (standardTime && strings.HasPrefix(entry, "SLURM_TIME_FORMAT=")) {
			continue
		}
		kept = append(kept, entry)
	}
	if standardTime {
		kept = append(kept, "SLURM_TIME_FORMAT=standard")
	}
	return kept
}

// slurmLacksOption reports whether a SLURM command failed since its release does not know an option or a sacct field.
func slurmLacksOption(err error, out []byte) bool {
	text := string(out)
	return err != nil && (strings.Contains(text, "unrecognized option") || strings.Contains(text, "Invalid field requested"))
}

// squeueExpanded runs squeue with log paths expanded. A release that cannot expand them is asked again
// without that, and prints a path with its pattern, such as %j.
func squeueExpanded(ctx context.Context, operation, bin string, args ...string) ([]byte, error) {
	env := slurmToolEnv("SQUEUE_", true)
	out, err := command.RunEnv(ctx, env, "SLURM", operation, bin, append([]string{"--expand-patterns"}, args...)...)
	if slurmLacksOption(err, out) {
		return command.RunEnv(ctx, env, "SLURM", operation, bin, args...)
	}
	return out, err
}

// ListJobs lists the current user's jobs that wait or run with one squeue call.
// -r gives each array task its own row, so no task range is read.
func (s *slurmClient) ListJobs(ctx context.Context, opts model.ListOptions) ([]model.JobInfo, error) {
	squeueBin := command.Sibling(s.sbatchBin, "squeue")
	if squeueBin == "" {
		return nil, model.NewClusterError("SLURM", "list jobs", fmt.Errorf("squeue not found"))
	}
	fields := squeueListFields
	args := []string{"--me", "-r", "-h"}
	if opts.Full {
		fields = append(append([]squeueField{}, fields...), squeueFullFields...)
	}
	args = append(args, "-O", squeueFormat(fields))

	var out []byte
	var err error
	if opts.Full {
		out, err = squeueExpanded(ctx, "list-jobs", squeueBin, args...)
	} else {
		out, err = command.RunEnv(ctx, slurmToolEnv("SQUEUE_", true), "SLURM", "list-jobs", squeueBin, args...)
	}
	if err != nil {
		if _, ok := err.(*model.TimeoutError); ok {
			return nil, err
		}
		return nil, model.NewClusterError("SLURM", "list jobs", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out))))
	}
	return parseSqueueJobs(string(out), fields)
}

// parseSqueueJobs reads the lines of a squeue call made with fields. A line that does not split is an error.
func parseSqueueJobs(output string, fields []squeueField) ([]model.JobInfo, error) {
	var jobs []model.JobInfo
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		rec, err := splitSqueueLine(line, fields)
		if err != nil {
			return nil, model.NewClusterError("SLURM", "list jobs", err)
		}
		jobs = append(jobs, jobFromSqueue(rec))
	}
	return jobs, nil
}

// jobFromSqueue builds a JobInfo from one squeue record.
func jobFromSqueue(rec squeueRecord) model.JobInfo {
	v := rec.value
	j := model.JobInfo{ID: model.JobID{Job: v["ArrayJobID"]}, Name: v["Name"]}
	if task := v["ArrayTaskID"]; task != "" && task != "N/A" {
		j.ID, j.ArrayIndex = slurmTaskID(v["ArrayJobID"], task), task
	}

	j.Source = model.SourceQueue
	j.State = slurmJobState(v["State"], v["Reason"])
	setEnd(&j, v["State"], v["exit_code"])
	if reason := v["Reason"]; reason != "None" && reason != "(null)" {
		j.Reason = reason
	}
	for _, p := range strings.Split(v["Partition"], ",") {
		if p != "" {
			j.Partitions = append(j.Partitions, p)
		}
	}

	j.Cpus, j.MemMB, j.NodeCount, j.Gpus = parseSlurmTRES(v["tres-alloc"])
	if len(j.Gpus) == 0 {
		j.Gpus = requestedGpus(rec, j.NodeCount)
	}
	if !rec.cut["NodeList"] {
		j.NodeList = expandSlurmNodeList(v["NodeList"])
		if j.NodeCount == 0 {
			j.NodeCount = len(j.NodeList)
		}
	}

	j.Elapsed = parseSlurmTime(v["TimeUsed"])
	switch limit := v["TimeLimit"]; limit {
	case "UNLIMITED":
		j.TimeUnlimited = true
	case "NOT_SET", "INVALID":
	default:
		j.TimeLimit = parseSlurmTime(limit)
	}

	j.DependsOn = parseSlurmDependencies(v["Dependency"], rec.cut["Dependency"])

	j.SubmitTime = parseSlurmTimestamp(v["SubmitTime"])
	// A waiting job's start and a running job's end are the scheduler's estimates, not what happened.
	if !j.State.Waiting() {
		j.StartTime = parseSlurmTimestamp(v["StartTime"])
	}
	if !j.State.Active() {
		j.EndTime = parseSlurmTimestamp(v["EndTime"])
	}
	if !rec.cut["STDOUT"] {
		j.Stdout = slurmPath(v["STDOUT"])
	}
	if !rec.cut["STDERR"] {
		j.Stderr = slurmPath(v["STDERR"])
	}
	if j.Stderr == "" {
		j.Stderr = j.Stdout
	}
	if ranks, err := strconv.Atoi(v["NumTasks"]); err == nil && ranks > 1 && ranks < 1<<31 {
		j.Ranks = ranks
		j.CpusPerRank, _ = strconv.Atoi(v["cpus-per-task"])
		// 0 says the user did not fix the ranks per node, so the scheduler may place them unevenly.
		if perNode, err := strconv.Atoi(v["NTPerNode"]); err == nil && perNode > 0 {
			j.RanksPerNode = perNode
		}
	}
	return j
}

// slurmJobStates maps a SLURM job state to the job state.
// A state not listed is JobUnknown.
var slurmJobStates = map[string]model.JobState{
	"PENDING": model.JobPending, "CONFIGURING": model.JobPending, "STAGE_IN": model.JobPending,
	"REQUEUED": model.JobPending, "REQUEUE_HOLD": model.JobHeld, "RESV_DEL_HOLD": model.JobHeld,
	"RUNNING": model.JobRunning, "COMPLETING": model.JobRunning, "STAGE_OUT": model.JobRunning,
	"RESIZING": model.JobRunning, "SIGNALING": model.JobRunning, "SUSPENDED": model.JobSuspended, "STOPPED": model.JobSuspended,
	"COMPLETED": model.JobSuccess,
	"FAILED":    model.JobFailed, "TIMEOUT": model.JobFailed, "OUT_OF_MEMORY": model.JobFailed, "NODE_FAIL": model.JobFailed,
	"BOOT_FAIL": model.JobFailed, "PREEMPTED": model.JobFailed, "DEADLINE": model.JobFailed, "SPECIAL_EXIT": model.JobFailed,
	"CANCELLED": model.JobCancelled, "REVOKED": model.JobCancelled,
}

// slurmJobState reads a State field, and the Reason of a job that waits.
//   - A cancelled job reads "CANCELLED by 1000", so only the first word of the state counts.
//   - A held job is PENDING, and only its reason says held: "JobHeldUser", "job requeued in held state".
func slurmJobState(state, reason string) model.JobState {
	word, _, _ := strings.Cut(strings.TrimSpace(state), " ")
	word = strings.ToUpper(word)
	mapped, ok := slurmJobStates[word]
	if !ok {
		return model.JobUnknown
	}
	if mapped == model.JobPending && strings.Contains(strings.ToLower(reason), "held") {
		return model.JobHeld
	}
	return mapped
}

// parseSlurmTRES reads a tres-alloc field, such as "cpu=4,mem=400M,node=1,gres/gpu=1,gres/gpu:a100=1".
// A GPU with a type is counted under its type, and the untyped total is used only when no type is named.
func parseSlurmTRES(tres string) (cpus int, memMB int64, nodes int, gpus []model.JobGpu) {
	untyped := 0
	for _, entry := range strings.Split(tres, ",") {
		key, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		switch {
		case key == "cpu":
			cpus, _ = strconv.Atoi(value)
		case key == "mem":
			memMB, _ = units.ParseFractionalMemoryMB(value, "MB")
		case key == "node":
			nodes, _ = strconv.Atoi(value)
		case key == "gres/gpu":
			untyped, _ = strconv.Atoi(value)
		case strings.HasPrefix(key, "gres/gpu:"):
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				gpus = append(gpus, model.JobGpu{Type: strings.TrimPrefix(key, "gres/gpu:"), Count: n})
			}
		}
	}
	if len(gpus) == 0 && untyped > 0 {
		gpus = []model.JobGpu{{Type: "gpu", Count: untyped}}
	}
	return cpus, memMB, nodes, gpus
}

// requestedGpus is the GPUs a job asked for, for a site whose tres-alloc does not count GPUs.
//   - The first field that names a GPU counts, times what it is for: the job, a node, a socket or a task.
//   - A field that was cut is not trusted, and gives nothing.
func requestedGpus(rec squeueRecord, nodes int) []model.JobGpu {
	nodes = max(nodes, 1)
	perNode, _, _ := strings.Cut(rec.value["sct"], ":")
	sockets, _ := strconv.Atoi(perNode)
	tasks, _ := strconv.Atoi(rec.value["NumTasks"])
	for _, field := range []struct {
		name  string
		times int
	}{{"tres-per-job", 1}, {"tres-per-node", nodes}, {"tres-per-socket", sockets * nodes}, {"tres-per-task", tasks}} {
		gpus := parseSlurmGresRequest(rec.value[field.name])
		if len(gpus) == 0 {
			continue
		}
		if rec.cut[field.name] || field.times == 0 {
			return nil
		}
		for i := range gpus {
			gpus[i].Count *= field.times
		}
		return gpus
	}
	return nil
}

// slurmGpuRe matches a GPU in a request, with its type and count, as each release writes it: "gpu:2", "gres:gpu:2", "gres/gpu:a100:2" or "gres/gpu:a100=2".
var slurmGpuRe = regexp.MustCompile(`^(?:gres[/:])?gpu(?::([^:=]+?))??(?:[:=](\d+))?$`)

// parseSlurmGresRequest reads the GPUs of a tres-per-* field, such as "cpu=2,gres/gpu:a100=1,gres/gpu:t4=1".
// A GPU with no type is "gpu", and a count that is left out is 1. Other resources and "N/A" give nothing.
func parseSlurmGresRequest(field string) []model.JobGpu {
	var gpus []model.JobGpu
	for _, entry := range strings.Split(field, ",") {
		m := slurmGpuRe.FindStringSubmatch(strings.TrimSpace(entry))
		if m == nil {
			continue
		}
		gpu := model.JobGpu{Type: cmp.Or(m[1], "gpu"), Count: 1}
		if m[2] != "" {
			gpu.Count, _ = strconv.Atoi(m[2])
		}
		if gpu.Count > 0 {
			gpus = append(gpus, gpu)
		}
	}
	return gpus
}

// parseSlurmDependencies reads a squeue Dependency field: entries such as
// "afterok:245070(unfulfilled)" joined by "," (all) or "?" (any), and "singleton(unfulfilled)".
// A "(failed)" entry can never hold. An entry with no state has held. When the field was cut, its
// last entry is partial and dropped.
func parseSlurmDependencies(field string, cut bool) []model.JobDependency {
	if field == "" || field == "(null)" {
		return nil
	}
	entries := strings.FieldsFunc(field, func(r rune) bool { return r == ',' || r == '?' })
	if cut && len(entries) > 0 {
		entries = entries[:len(entries)-1]
	}
	var deps []model.JobDependency
	for _, entry := range entries {
		dep := model.JobDependency{Satisfied: true}
		if open := strings.LastIndex(entry, "("); open >= 0 && strings.HasSuffix(entry, ")") {
			switch entry[open+1 : len(entry)-1] {
			case "unfulfilled":
				dep.Satisfied = false
			case "failed":
				dep.Satisfied, dep.Failed = false, true
			}
			entry = entry[:open]
		}
		dep.Type, dep.JobID, _ = strings.Cut(entry, ":")
		deps = append(deps, dep)
	}
	return deps
}

// parseSlurmTimestamp reads a squeue time in the standard format, "2026-11-12T14:52:25", as local time.
// "N/A", "Unknown" and anything unreadable give the zero time.
func parseSlurmTimestamp(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02T15:04:05", strings.TrimSpace(s), time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}

// slurmPath is a log path squeue printed. It reads "(null)" for a file that is not set.
func slurmPath(s string) string {
	if s == "(null)" || s == "N/A" {
		return ""
	}
	return s
}

// expandSlurmNodeList turns a node list such as "c[161-162],gpu3" into node names.
// A bracket holds numbers and ranges, and a range keeps its zero padding. A list that does not
// parse is returned as it was written.
func expandSlurmNodeList(list string) []string {
	var names []string
	for _, entry := range splitSlurmNodeList(list) {
		if entry == "(null)" || entry == "N/A" {
			continue
		}
		names = append(names, expandHostEntry(entry)...)
	}
	return names
}

// expandHostEntry expands the first bracket group of entry, then the rest of it.
func expandHostEntry(entry string) []string {
	open := strings.Index(entry, "[")
	closeAt := strings.Index(entry, "]")
	if open < 0 || closeAt < open {
		return []string{entry}
	}
	prefix, suffix := entry[:open], entry[closeAt+1:]
	var out []string
	for _, part := range strings.Split(entry[open+1:closeAt], ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		if !isRange {
			hi = lo
		}
		start, err1 := strconv.Atoi(lo)
		end, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || end < start || end-start > 100000 {
			return []string{entry}
		}
		for n := start; n <= end; n++ {
			out = append(out, expandHostEntry(prefix+fmt.Sprintf("%0*d", len(lo), n)+suffix)...)
		}
	}
	return out
}
