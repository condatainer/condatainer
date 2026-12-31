package lsf

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// lsfDelimiter separates the fields of a row. A dependency holds "|" and a path or a name may hold any
// printable character.
const lsfDelimiter = "\x1f"

// lsfStateFields are the fields that the state of a job is read from.
var lsfStateFields = []string{"jobid", "jobindex", "stat", "exit_reason"}

// lsfJobFields are the fields of a listing and a lookup.
var lsfJobFields = append(slices.Clone(lsfStateFields),
	"exit_code", "user", "queue", "slots", "min_req_proc", "combined_resreq", "gpu_num", "exec_host", "runtimelimit", "run_time",
	"submit_time", "start_time", "finish_time", "cpu_used", "max_mem", "pend_reason", "suspend_reason", "dependency",
	"output_file", "error_file", "sub_cwd", "job_name")

// lsfRow is the fields of one job by name. A field that LSF prints as "-" is empty.
type lsfRow map[string]string

var (
	lsfNotFoundRe = regexp.MustCompile(`Job <([^>]+)> is not found`)
	lsfBadFieldRe = regexp.MustCompile(`<([^>]+)> in the format string is not a valid field name`)
	lsfNoJobRe    = regexp.MustCompile(`No (unfinished )?job found`)
)

// askJobs runs one bjobs for fields and returns its rows, one for each task of an array, and the IDs that bjobs has no record of.
//   - A field this release does not know is left out, and bjobs is asked again.
//   - The exit status does not say which ID is missing, so the words are read. Any other failure is an error.
func (l *lsfClient) askJobs(ctx context.Context, what string, fields []string, args ...string) ([]lsfRow, []string, error) {
	if l.bjobsBin == "" {
		return nil, nil, model.NewClusterError("LSF", what, fmt.Errorf("bjobs not found"))
	}
	env := command.Env()
	if env == nil {
		env = os.Environ()
	}
	// Times have no year and no seconds without it.
	env = append(slices.Clone(env), "LSB_DISPLAY_YEAR=Y")

	fields = slices.Clone(fields)
	for {
		format := strings.Join(fields, " ") + " delimiter='" + lsfDelimiter + "'"
		out, said, err := command.RunSplit(ctx, env, "LSF", what, l.bjobsBin, append([]string{"-noheader", "-o", format}, args...)...)
		if err != nil && !command.Exited(err) {
			return nil, nil, err
		}
		if m := lsfBadFieldRe.FindStringSubmatch(string(said) + string(out)); m != nil && slices.Contains(fields, m[1]) {
			fields = slices.DeleteFunc(fields, func(f string) bool { return f == m[1] })
			continue
		}
		var missing []string
		answered := err == nil
		for _, m := range lsfNotFoundRe.FindAllStringSubmatch(string(said), -1) {
			missing, answered = append(missing, m[1]), true
		}
		if !answered && !lsfNoJobRe.Match(said) {
			return nil, nil, model.NewClusterError("LSF", what, command.WithOutput(err, append(said, out...)))
		}
		return splitLsfRows(string(out), fields), missing, nil
	}
}

// splitLsfRows reads the rows of a bjobs call made with fields. A line with another number of fields is no row.
func splitLsfRows(out string, fields []string) []lsfRow {
	var rows []lsfRow
	for _, line := range strings.Split(out, "\n") {
		values := strings.Split(line, lsfDelimiter)
		if len(values) != len(fields) {
			continue
		}
		row := lsfRow{}
		for i, f := range fields {
			if v := strings.TrimSpace(values[i]); v != "-" {
				row[f] = v
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// States asks for the state of every ID with one bjobs, which also has the jobs that ended a short time ago.
//   - A job LSF says it has no record of is JobNotFound.
//   - An ID that bjobs says nothing of is JobUnknown.
func (l *lsfClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, missing, err := l.askJobs(ctx, "job-status", lsfStateFields, lsfLookupArgs(ids)...)
	if err != nil {
		return nil, err
	}
	jobs := make([]model.JobInfo, len(rows))
	for i, r := range rows {
		jobs[i].ID, _ = r.id()
		jobs[i].State = lsfJobState(r["stat"], r["exit_reason"])
	}
	return model.StatesOf(ids, jobs, lsfMissing(missing)), nil
}

// ListJobs lists the current user's jobs that wait, run or are suspended with one bjobs.
func (l *lsfClient) ListJobs(ctx context.Context, _ model.ListOptions) ([]model.JobInfo, error) {
	rows, _, err := l.askJobs(ctx, "list-jobs", lsfJobFields)
	if err != nil {
		return nil, err
	}
	return l.jobsFromRows(rows), nil
}

// LookupJobs finds the user's own jobs among ids with one bjobs. LSF forgets a job some time after it ended.
func (l *lsfClient) LookupJobs(ctx context.Context, ids []model.JobID) ([]model.JobInfo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, missing, err := l.askJobs(ctx, "look-up-jobs", lsfJobFields, lsfLookupArgs(ids)...)
	if err != nil {
		return nil, err
	}
	me := utils.CurrentUsername()
	rows = slices.DeleteFunc(rows, func(r lsfRow) bool {
		if r["user"] == me {
			return false
		}
		id, _ := r.id()
		missing = append(missing, id.String(), id.Whole().String())
		return true
	})
	return model.AnswerIDs(ids, l.jobsFromRows(rows), lsfMissing(missing)), nil
}

// lsfLookupArgs asks bjobs for ids, whatever their state.
func lsfLookupArgs(ids []model.JobID) []string {
	args := []string{"-a"}
	for _, id := range ids {
		args = append(args, id.String())
	}
	return args
}

// lsfMissing is the state of an ID that has no row, from the IDs bjobs said it has no record of.
func lsfMissing(missing []string) func(model.JobID) model.JobState {
	return func(id model.JobID) model.JobState {
		if slices.Contains(missing, id.String()) {
			return model.JobNotFound
		}
		return model.JobUnknown
	}
}

// id is the ID of the job and its index in its array, "" outside an array.
func (r lsfRow) id() (model.JobID, string) {
	index := r["jobindex"]
	if index == "" || index == "0" {
		return model.JobID{Job: r["jobid"]}, ""
	}
	return model.JobID{Job: r["jobid"], Task: r["jobid"] + "[" + index + "]"}, index
}

// lsfJobStates maps the STAT of bjobs to the job state. A word not listed is JobUnknown.
var lsfJobStates = map[string]model.JobState{
	"PEND": model.JobPending, "WAIT": model.JobPending, "PSUSP": model.JobHeld,
	"RUN": model.JobRunning, "UNKWN": model.JobRunning, "SSUSP": model.JobSuspended, "USUSP": model.JobSuspended,
	"DONE": model.JobSuccess, "EXIT": model.JobFailed, "ZOMBI": model.JobRunning,
}

// lsfExitStates maps the start of an exit reason to the state of an EXIT job that did not fail.
var lsfExitStates = map[string]model.JobState{
	"TERM_REQUEUE_": model.JobPending, "TERM_OWNER": model.JobCancelled, "TERM_ADMIN": model.JobCancelled,
	"TERM_ORPHAN_SYSTEM": model.JobCancelled,
}

// lsfJobState is the state of a job from its STAT and its exit reason, such as "TERM_OWNER: job killed by owner".
func lsfJobState(stat, exitReason string) model.JobState {
	state, ok := lsfJobStates[stat]
	if !ok {
		return model.JobUnknown
	}
	if state == model.JobFailed {
		for reason, other := range lsfExitStates {
			if strings.HasPrefix(exitReason, reason) {
				return other
			}
		}
	}
	return state
}

// unread reports whether LSF has yet to read the request of a new job. Until then the time limit is multiplied by the speed of a host.
func (r lsfRow) unread() bool {
	return r["combined_resreq"] == "" && strings.HasPrefix(r["pend_reason"], "New job is waiting for scheduling")
}

func (l *lsfClient) jobsFromRows(rows []lsfRow) []model.JobInfo {
	jobs := make([]model.JobInfo, len(rows))
	for i, r := range rows {
		jobs[i] = l.jobFromRow(r, time.Now())
	}
	return jobs
}

// jobFromRow builds a JobInfo from a row of lsfJobFields. now dates a time that LSF prints without a year.
//   - A reason to wait is read only while the job waits, since bjobs prints the last one for as long as it knows the job.
//   - The end of a running job is an estimate, so it is left out.
func (l *lsfClient) jobFromRow(r lsfRow, now time.Time) model.JobInfo {
	j := model.JobInfo{Name: r["job_name"], State: lsfJobState(r["stat"], r["exit_reason"]), Source: model.SourceQueue}
	j.ID, j.ArrayIndex = r.id()
	if j.ArrayIndex != "" {
		j.Name = strings.TrimSuffix(j.Name, "["+j.ArrayIndex+"]")
	}
	if r["queue"] != "" {
		j.Partitions = []string{r["queue"]}
	}
	l.setRequest(&j, r)

	if !r.unread() {
		j.TimeLimit = parseLsfDuration(r["runtimelimit"], time.Minute)
	}
	j.Elapsed = parseLsfDuration(r["run_time"], time.Second)
	j.SubmitTime = parseLsfTime(r["submit_time"], now)
	if !j.State.Waiting() {
		j.StartTime = parseLsfTime(r["start_time"], now)
	}

	switch {
	case j.State.Waiting():
		j.Reason = strings.TrimSuffix(r["pend_reason"], ";")
	case j.State == model.JobSuspended:
		j.Reason = strings.TrimSuffix(r["suspend_reason"], ";")
	}
	j.DependsOn = parseLsfDependency(r["dependency"], j.Reason, r["exit_reason"])

	j.Stdout, j.Stderr = lsfLogPath(r["output_file"], r["sub_cwd"]), lsfLogPath(r["error_file"], r["sub_cwd"])
	if j.Stderr == "" {
		j.Stderr = j.Stdout
	}
	if j.State.Ended() {
		j.Source = model.SourceHistory
		j.EndTime = parseLsfTime(r["finish_time"], now)
		if r["cpu_used"] != "" {
			cpu := parseLsfDuration(r["cpu_used"], time.Second)
			j.CpuTime = &cpu
		}
		j.PeakMemMB = lsfMemoryMB(r["max_mem"])
		setLsfEnd(&j, r)
	}
	return j
}

// lsfFractionRe matches the fraction bjobs prints after the memory of a request, as in "rusage[mem=150.00]".
var lsfFractionRe = regexp.MustCompile(`(mem=[0-9]+)\.[0-9]+`)

// setRequest fills the nodes, CPUs, memory and GPUs.
//   - A slot is a rank of N CPUs with affinity[core(N)]. Without it the slots may be ranks or threads, so no layout is given.
//   - The memory of rusage[mem=X] is for each slot or for each host, as the site has it. It is left out when the number of
//     hosts is not known, which is so for a job that waits and has no span.
func (l *lsfClient) setRequest(j *model.JobInfo, r lsfRow) {
	hosts := strings.FieldsFunc(r["exec_host"], func(c rune) bool { return c == ':' })
	for _, h := range hosts {
		if _, name, found := strings.Cut(h, "*"); found {
			h = name // "4*node1" is 4 slots
		}
		if !slices.Contains(j.NodeList, h) {
			j.NodeList = append(j.NodeList, h)
		}
	}

	slots, err := strconv.Atoi(r["slots"])
	if err != nil || slots == 0 {
		// It is "-" for a job that gave no number.
		slots, _ = strconv.Atoi(r["min_req_proc"])
		slots = max(slots, 1)
	}
	var span lsfSpanInfo
	var asked model.ResourceSpec
	if parseLsfRequirement(lsfFractionRe.ReplaceAllString(r["combined_resreq"], "$1"), &asked, &span) != nil {
		span.memMB = 0
	}
	switch {
	case len(j.NodeList) > 0:
		j.NodeCount = len(j.NodeList)
	case span.singleNode || slots == 1:
		j.NodeCount = 1
	case span.ptile > 0:
		j.NodeCount = (slots + span.ptile - 1) / span.ptile
	}
	j.Cpus = slots * max(span.cores, 1)
	if span.cores > 1 && slots > 1 {
		j.Ranks, j.CpusPerRank, j.RanksPerNode = slots, span.cores, span.ptile
	}
	switch {
	case span.memMB == 0:
	case span.memPer == "job":
		j.MemMB = span.memMB
	case lsfReservesPerTask(model.Host{Bin: l.bsubBin}):
		j.MemMB = span.memMB * int64(slots)
	default:
		j.MemMB = span.memMB * int64(j.NodeCount)
	}
	if n, err := strconv.Atoi(r["gpu_num"]); err == nil && n > 0 {
		j.Gpus = []model.JobGpu{{Type: "gpu", Count: n}}
	}
}

// setLsfEnd fills how an ended job ended. A job LSF ended has no exit code, since the code is LSF's kill.
func setLsfEnd(j *model.JobInfo, r lsfRow) {
	if j.State == model.JobSuccess {
		zero := 0
		j.ExitCode = &zero
		return
	}
	if j.State != model.JobFailed {
		return
	}
	code, err := strconv.Atoi(r["exit_code"])
	switch reason := r["exit_reason"]; {
	case strings.HasPrefix(reason, "TERM_RUNLIMIT"):
		j.Failure = model.FailureTimeout
	case strings.HasPrefix(reason, "TERM_MEMLIMIT"):
		j.Failure = model.FailureOutOfMemory
	case strings.HasPrefix(reason, "TERM_EXTERNAL_SIGNAL") && err == nil:
		j.Failure, j.ExitSignal = model.FailureNonzeroExit, &code
	case reason != "":
		j.Reason = reason
	case err == nil:
		j.Failure, j.ExitCode = model.FailureNonzeroExit, &code
	}
}

// lsfDependencyTypes maps the conditions of bsub -w to the dependency types. Any other keeps its name.
var lsfDependencyTypes = map[string]string{
	"done": model.DependencyAfterOK, "exit": model.DependencyAfterNotOK, "ended": model.DependencyAfterAny,
}

var lsfDependencyRe = regexp.MustCompile(`([a-z]+)\(\s*"?([^,)"]*)"?[^)]*\)`)

// parseLsfDependency reads the conditions of a dependency, such as "done(131) && ended(132)".
//   - They are open while the reason to wait names the dependency. LSF does not say which one is.
//   - Only a condition that is alone is known to be the one that can never hold.
func parseLsfDependency(expr, pendReason, exitReason string) []model.JobDependency {
	never := strings.Contains(pendReason, "never satisfied") || strings.HasPrefix(exitReason, "TERM_ORPHAN_SYSTEM")
	open := never || strings.Contains(pendReason, "ependency condition")
	var deps []model.JobDependency
	for _, m := range lsfDependencyRe.FindAllStringSubmatch(expr, -1) {
		dep := model.JobDependency{Type: m[1], JobID: m[2], Satisfied: !open}
		if t, ok := lsfDependencyTypes[m[1]]; ok {
			dep.Type = t
		}
		deps = append(deps, dep)
	}
	if never && len(deps) == 1 {
		deps[0].Failed = true
	}
	return deps
}

// parseLsfTime reads "Dec 31 01:36:46 2026", or "Dec 31 01:36" from an LSF that prints no year, which is
// then the last such day before now. A letter after an estimate is ignored.
func parseLsfTime(s string, now time.Time) time.Time {
	fields := strings.Fields(s)
	if len(fields) >= 4 {
		if t, err := time.ParseInLocation("Jan 2 15:04:05 2006", strings.Join(fields[:4], " "), now.Location()); err == nil {
			return t
		}
	}
	if len(fields) < 3 {
		return time.Time{}
	}
	t, err := time.ParseInLocation("Jan 2 15:04 2006", strings.Join(fields[:3], " ")+" "+strconv.Itoa(now.Year()), now.Location())
	if err != nil {
		return time.Time{}
	}
	if t.After(now.Add(24 * time.Hour)) {
		t = t.AddDate(-1, 0, 0)
	}
	return t
}

// parseLsfDuration reads a number of unit, such as "8 second(s)" or "10.0/node1", or hours:minutes:seconds. Any other text is 0.
func parseLsfDuration(s string, unit time.Duration) time.Duration {
	number, _, _ := strings.Cut(s, " ")
	number, _, _ = strings.Cut(number, "/") // the host whose speed the time is for
	parts := strings.Split(number, ":")
	if len(parts) == 3 {
		unit = time.Hour
	} else if len(parts) != 1 {
		return 0
	}
	var total time.Duration
	for _, part := range parts {
		value, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0
		}
		total += time.Duration(value * float64(unit))
		unit /= 60
	}
	return total
}

// lsfMemoryMB reads "8 Mbytes" and "1.5 Gbytes".
func lsfMemoryMB(s string) int64 {
	number, unit, _ := strings.Cut(s, " ")
	value, _ := strconv.ParseFloat(number, 64)
	switch {
	case strings.HasPrefix(unit, "K"):
		value /= 1024
	case strings.HasPrefix(unit, "G"):
		value *= 1024
	case strings.HasPrefix(unit, "T"):
		value *= 1024 * 1024
	}
	return int64(value)
}

// lsfLogPath is a log file as an absolute path. A relative one is in the folder bsub ran in, which bjobs starts with $HOME.
func lsfLogPath(file, cwd string) string {
	if file == "" {
		return ""
	}
	if !path.IsAbs(file) {
		file = path.Join(cwd, file)
	}
	if rest, ok := strings.CutPrefix(file, "$HOME/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			file = path.Join(home, rest)
		}
	}
	return file
}

var bkillLineRe = regexp.MustCompile(`Job <([^>]+)>:? (.*)`)

// Cancel cancels ids with one bkill, which prints a line for each.
//   - An ID that bkill has no line for is an error, since nothing says it was cancelled.
func (l *lsfClient) Cancel(ctx context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	bkillBin := command.Sibling(l.bsubBin, "bkill")
	if bkillBin == "" {
		return nil, model.NewClusterError("LSF", "cancel jobs", fmt.Errorf("bkill not found"))
	}
	args := make([]string, len(ids))
	for i, id := range ids {
		args[i] = id.String()
	}
	out, err := command.Run(ctx, "LSF", "cancel-jobs", bkillBin, args...)
	if err != nil && !command.Exited(err) {
		return nil, err
	}
	said := map[string]string{}
	for _, m := range bkillLineRe.FindAllStringSubmatch(string(out), -1) {
		said[m[1]] = m[2]
	}
	if len(said) == 0 {
		return nil, model.NewClusterError("LSF", "cancel jobs", fmt.Errorf("bkill did not cancel: %s", strings.TrimSpace(string(out))))
	}
	results := make([]model.CancelResult, len(ids))
	for i, id := range ids {
		answer, ok := said[id.String()]
		switch {
		case strings.Contains(answer, "is being terminated"), strings.Contains(answer, "Operation is in progress"):
			results[i] = model.CancelResult{ID: id, Outcome: model.CancelSent}
		case ok:
			results[i] = model.CancelResult{ID: id, Outcome: model.CancelError, Message: answer}
		default:
			results[i] = model.CancelResult{ID: id, Outcome: model.CancelError, Message: "bkill said nothing about it"}
		}
	}
	return results, nil
}
