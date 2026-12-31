package slurm

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// slurmFailures is why a job that SLURM reports as failed failed.
var slurmFailures = map[string]string{
	"FAILED": model.FailureNonzeroExit, "SPECIAL_EXIT": model.FailureNonzeroExit,
	"TIMEOUT": model.FailureTimeout, "OUT_OF_MEMORY": model.FailureOutOfMemory,
	"NODE_FAIL": model.FailureNodeFailure, "BOOT_FAIL": model.FailureNodeFailure,
	"PREEMPTED": model.FailurePreempted, "DEADLINE": model.FailureDeadline,
}

// squeueLookupFields are the fields of a lookup: the full listing, and the exit code of a job that ended.
var squeueLookupFields = append(append(append([]squeueField{}, squeueListFields...), squeueFullFields...),
	squeueField{"exit_code", 12})

// sacctFields are the columns of the sacct call. The job name is last, since it may hold the delimiter and the
// reader joins what is left after the other columns.
var sacctFields = []string{
	"JobID", "State", "ExitCode", "Submit", "Start", "End", "Elapsed", "Timelimit", "Partition", "NodeList",
	"AllocTRES", "ReqTRES", "TotalCPU", "MaxRSS", "StdOut", "StdErr", "JobName",
}

// unknownSlurmJob is what squeue prints for one ID the controller has no record of. With several IDs it leaves
// out the ones it does not know and succeeds.
const unknownSlurmJob = "Invalid job id specified"

// States asks for the state of every ID with one squeue -t all, which also answers for a job that ended a short time ago.
//   - The user's defaults for squeue are removed, since a filter among them would hide a live job.
//   - An ID squeue does not return is JobNotFound.
//   - The ID of an array has the state of its tasks together, and the ID of a task its own.
func (s *slurmClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	squeueBin := command.Sibling(s.sbatchBin, "squeue")
	if squeueBin == "" {
		return nil, model.NewClusterError("SLURM", "job status", fmt.Errorf("squeue not found"))
	}
	args := []string{"-h", "-t", "all", "-j", joinIDs(ids), "-o", "%A|%F|%K|%T|%r"}
	if slices.ContainsFunc(ids, model.JobID.IsTask) {
		args = append(args, "-r") // the tasks that wait are one row without it
	}
	out, err := command.RunEnv(ctx, slurmToolEnv("SQUEUE_", false), "SLURM", "job-status", squeueBin, args...)
	if err != nil {
		if _, ok := err.(*model.TimeoutError); ok {
			return nil, err
		}
		if !strings.Contains(string(out), unknownSlurmJob) {
			return nil, model.NewClusterError("SLURM", "job status", command.WithOutput(err, out))
		}
		out = nil
	}
	return parseSqueueStates(ids, string(out)), nil
}

// joinIDs is the IDs as one argument.
func joinIDs(ids []model.JobID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = id.String()
	}
	return strings.Join(parts, ",")
}

// parseSqueueStates reads the "job|array|index|state|reason" lines of States.
//   - The job is the ID that SLURM_JOB_ID has in a task, which is a number of its own.
func parseSqueueStates(ids []model.JobID, output string) map[model.JobID]model.JobState {
	own := map[model.JobID]model.JobState{}
	arrays := map[string]*model.ArrayTasks{}
	for _, line := range strings.Split(output, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), "|", 5)
		if len(f) != 5 {
			continue
		}
		state := slurmJobState(f[3], f[4])
		own[model.JobID{Job: f[0]}] = state
		own[slurmTaskID(f[1], f[2])] = state
		if arrays[f[1]] == nil {
			arrays[f[1]] = &model.ArrayTasks{}
		}
		arrays[f[1]].Add(model.JobInfo{State: state})
	}
	states := make(map[model.JobID]model.JobState, len(ids))
	for _, id := range ids {
		states[id] = model.JobNotFound
		if tasks := arrays[id.Job]; tasks != nil && !id.IsTask() {
			states[id] = tasks.State()
		} else if state, ok := own[id]; ok {
			states[id] = state
		}
	}
	return states
}

// LookupJobs finds the jobs the IDs name with at most two calls.
//   - One squeue -t all answers for every job the controller still holds, whatever its state.
//   - One sacct answers for the IDs squeue did not return, for those it returned as ended, which
//     squeue has no CPU time for, and for arrays, whose tasks that left the queue only it lists.
func (s *slurmClient) LookupJobs(ctx context.Context, ids []model.JobID) ([]model.JobInfo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	squeueBin := command.Sibling(s.sbatchBin, "squeue")
	if squeueBin == "" {
		return nil, model.NewClusterError("SLURM", "look up jobs", fmt.Errorf("squeue not found"))
	}
	args := []string{"--me", "-r", "-h", "-t", "all", "-j", joinIDs(ids),
		"-O", squeueFormat(squeueLookupFields)}
	out, err := squeueExpanded(ctx, "look-up-jobs", squeueBin, args...)
	if err != nil {
		if _, ok := err.(*model.TimeoutError); ok {
			return nil, err
		}
		if !strings.Contains(string(out), unknownSlurmJob) {
			return nil, model.NewClusterError("SLURM", "look up jobs", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out))))
		}
		out = nil
	}
	queued, err := parseSqueueJobs(string(out), squeueLookupFields)
	if err != nil {
		return nil, err
	}

	var history []model.JobInfo
	var historyErr error
	if need := idsNeedingHistory(ids, queued); len(need) > 0 {
		history, historyErr = s.sacctJobs(ctx, need)
		if _, ok := historyErr.(*model.TimeoutError); ok {
			return nil, historyErr
		}
	}
	return mergeLookup(ids, queued, history, historyErr), nil
}

// idsNeedingHistory is the requested IDs that squeue did not answer completely: those it did not return,
// those it returned as ended, and arrays, whose earlier tasks may have left the queue.
func idsNeedingHistory(ids []model.JobID, queued []model.JobInfo) []model.JobID {
	var need []model.JobID
	for _, id := range ids {
		rows := rowsOf(id, queued)
		if len(rows) == 0 {
			need = append(need, id)
			continue
		}
		for _, r := range rows {
			if r.State.Ended() || (r.IsTask() && r.ID != id) {
				need = append(need, id)
				break
			}
		}
	}
	return need
}

// rowsOf is the jobs an ID names: the job itself, or the tasks of an array of that ID.
func rowsOf(id model.JobID, jobs []model.JobInfo) []model.JobInfo {
	var rows []model.JobInfo
	for _, j := range jobs {
		if id.Covers(j.ID) {
			rows = append(rows, j)
		}
	}
	return rows
}

// mergeLookup answers each requested ID, in order, from squeue's rows and sacct's.
//   - squeue's row is kept for a job it holds. sacct adds the usage of one that ended.
//   - A job only sacct knows comes from sacct.
//   - An ID nobody knows is not found. When sacct failed it is unknown, except where accounting is off.
func mergeLookup(ids []model.JobID, queued, history []model.JobInfo, historyErr error) []model.JobInfo {
	all := append([]model.JobInfo{}, queued...)
	at := map[model.JobID]int{}
	for i, j := range all {
		at[j.ID] = i
	}
	for _, h := range history {
		i, held := at[h.ID]
		switch {
		case !held:
			at[h.ID] = len(all)
			all = append(all, h)
		case all[i].State.Ended():
			all[i].CpuTime, all[i].PeakMemMB, all[i].Source = h.CpuTime, h.PeakMemMB, model.SourceHistory
		}
	}

	var out []model.JobInfo
	seen := map[model.JobID]bool{}
	for _, id := range ids {
		rows := rowsOf(id, all)
		if len(rows) == 0 {
			rows = []model.JobInfo{{ID: id, State: lookupMiss(historyErr)}}
		}
		for _, r := range rows {
			if !seen[r.ID] {
				seen[r.ID] = true
				out = append(out, r)
			}
		}
	}
	return out
}

// lookupMiss is the state of an ID no source returned. A failed sacct cannot say it never existed,
// unless the site keeps no accounting at all.
func lookupMiss(historyErr error) model.JobState {
	if historyErr != nil && !strings.Contains(historyErr.Error(), "accounting storage is disabled") {
		return model.JobUnknown
	}
	return model.JobNotFound
}

// sacctJobs reads the jobs named by ids from the accounting records with one sacct call.
// A release that lacks --array or the log path fields is asked again without them, and tells no log path.
func (s *slurmClient) sacctJobs(ctx context.Context, ids []model.JobID) ([]model.JobInfo, error) {
	sacctBin := command.Sibling(s.sbatchBin, "sacct")
	if sacctBin == "" {
		return nil, model.NewClusterError("SLURM", "look up job history", fmt.Errorf("sacct not found"))
	}
	env := slurmToolEnv("SACCT_", true)
	ask := func(fields []string, options ...string) ([]byte, error) {
		args := append(options, "-n", "-P", "-j", joinIDs(ids), "-o", strings.Join(fields, ","))
		return command.RunEnv(ctx, env, "SLURM", "look-up-history", sacctBin, args...)
	}
	fields := sacctFields
	out, err := ask(fields, "--array")
	if slurmLacksOption(err, out) {
		fields = slices.DeleteFunc(slices.Clone(fields), func(f string) bool { return f == "StdOut" || f == "StdErr" })
		out, err = ask(fields)
	}
	if err != nil {
		if _, ok := err.(*model.TimeoutError); ok {
			return nil, err
		}
		return nil, model.NewClusterError("SLURM", "look up job history", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out))))
	}
	return parseSacctJobs(string(out), fields), nil
}

// parseSacctJobs reads sacct -P rows of fields into one JobInfo per job.
//   - A job row has an ID with no ".". Its step rows follow it, and the highest MaxRSS of them is the peak memory.
//   - A row for tasks not yet run, such as "9_[4-9%4]", is not a job and is skipped.
func parseSacctJobs(output string, fields []string) []model.JobInfo {
	var jobs []model.JobInfo
	at := map[string]int{}
	peak := map[string]int64{}
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		cols := strings.SplitN(line, "|", len(fields))
		if len(cols) < len(fields) {
			continue
		}
		row := map[string]string{}
		for i, name := range fields {
			row[name] = cols[i]
		}
		id := row["JobID"]
		if strings.ContainsAny(id, "[+") {
			continue
		}
		if job, _, isStep := strings.Cut(id, "."); isStep {
			if mb, err := units.ParseFractionalMemoryMB(row["MaxRSS"], "MB"); err == nil && mb > peak[job] {
				peak[job] = mb
			}
			continue
		}
		jobID, ok := parseSlurmJobID(id)
		if !ok {
			continue
		}
		at[id] = len(jobs)
		jobs = append(jobs, jobFromSacct(jobID, row))
	}
	for id, mb := range peak {
		if i, ok := at[id]; ok {
			jobs[i].PeakMemMB = mb
		}
	}
	return jobs
}

// jobFromSacct builds a JobInfo from the job row of a sacct call.
func jobFromSacct(id model.JobID, row map[string]string) model.JobInfo {
	j := model.JobInfo{ID: id, Name: row["JobName"], Source: model.SourceHistory}
	if id.IsTask() {
		j.ArrayIndex = strings.TrimPrefix(id.Task, id.Job+"_")
	}
	state := row["State"]
	j.State = slurmJobState(state, "")
	setEnd(&j, state, row["ExitCode"])

	for _, p := range strings.Split(row["Partition"], ",") {
		if p != "" {
			j.Partitions = append(j.Partitions, p)
		}
	}
	if nodes := row["NodeList"]; nodes != "None assigned" {
		j.NodeList = expandSlurmNodeList(nodes)
	}
	tres := row["AllocTRES"]
	if tres == "" {
		tres = row["ReqTRES"]
	}
	j.Cpus, j.MemMB, j.NodeCount, j.Gpus = parseSlurmTRES(tres)
	if j.NodeCount == 0 {
		j.NodeCount = len(j.NodeList)
	}

	j.SubmitTime = parseSlurmTimestamp(row["Submit"])
	j.StartTime = parseSlurmTimestamp(row["Start"])
	j.EndTime = parseSlurmTimestamp(row["End"])
	j.Elapsed = parseSlurmTime(row["Elapsed"])
	switch limit := row["Timelimit"]; limit {
	case "UNLIMITED":
		j.TimeUnlimited = true
	case "", "Partition_Limit", "NOT_SET", "INVALID":
	default:
		j.TimeLimit = parseSlurmTime(limit)
	}
	if !j.StartTime.IsZero() {
		cpu := parseSlurmCPUTime(row["TotalCPU"])
		j.CpuTime = &cpu
	}
	j.Stdout, j.Stderr = slurmPath(row["StdOut"]), slurmPath(row["StdErr"])
	if j.Stderr == "" {
		j.Stderr = j.Stdout
	}
	return j
}

// setEnd fills Failure, ExitCode and ExitSignal of an ended job from its SLURM state and "code:signal".
// Only a job whose own program ended it has an exit code. When SLURM ended it, the code is SLURM's kill.
func setEnd(j *model.JobInfo, state, exit string) {
	word, _, _ := strings.Cut(strings.TrimSpace(state), " ")
	word = strings.ToUpper(word)
	if j.State == model.JobFailed {
		j.Failure = slurmFailures[word]
	}
	if j.State != model.JobSuccess && j.Failure != model.FailureNonzeroExit {
		return
	}
	code, signal, found := strings.Cut(exit, ":")
	c, err := strconv.Atoi(code)
	if !found || err != nil {
		return
	}
	j.ExitCode = &c
	if sig, err := strconv.Atoi(signal); err == nil && sig != 0 {
		j.ExitSignal = &sig
	}
}

// parseSlurmCPUTime reads a TotalCPU such as "31:43.306", "02:57:00" or "1-02:03:04.500". An unreadable one is 0.
func parseSlurmCPUTime(s string) time.Duration {
	whole, frac, _ := strings.Cut(strings.TrimSpace(s), ".")
	d := parseSlurmTime(whole)
	if frac != "" {
		if f, err := strconv.ParseFloat("0."+frac, 64); err == nil {
			d += time.Duration(f * float64(time.Second))
		}
	}
	return d
}
