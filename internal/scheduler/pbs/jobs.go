package pbs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// pbsJobs is the document of qstat -f -F json. The times of a running job are counted to Timestamp.
type pbsJobs struct {
	Timestamp int64             `json:"timestamp"`
	Jobs      map[string]pbsJob `json:"Jobs"`
}

type pbsJob struct {
	Name       string              `json:"Job_Name"`
	Owner      string              `json:"Job_Owner"`
	State      string              `json:"job_state"`
	Substate   pbsValue            `json:"substate"`
	ExitStatus pbsValue            `json:"Exit_status"`
	Queue      string              `json:"queue"`
	Request    map[string]pbsValue `json:"Resource_List"`
	Used       map[string]pbsValue `json:"resources_used"`
	ExecHost   string              `json:"exec_host"`
	Submitted  string              `json:"ctime"`
	Started    string              `json:"stime"`
	Ended      string              `json:"obittime"`
	Modified   string              `json:"mtime"`
	Depend     string              `json:"depend"`
	Comment    string              `json:"comment"`
	Hold       string              `json:"Hold_Types"`
	Output     string              `json:"Output_Path"`
	Error      string              `json:"Error_Path"`
	ArrayIndex pbsValue            `json:"array_index"`
	Arguments  string              `json:"Submit_arguments"`
}

var pbsUnknownJobRe = regexp.MustCompile(`Unknown Job Id (\S+)`)

// askJobs runs one qstat -f with JSON output and returns the jobs, and the IDs that the server has no record of.
//   - The exit status is that of an ID that failed, so the document and the words on stderr are read.
//   - A line on stderr that is not about an ID is an error, since the document then says nothing about the jobs it lacks.
func (p *pbsClient) askJobs(ctx context.Context, what string, args ...string) (pbsJobs, []string, error) {
	var doc pbsJobs
	if p.qstatBin == "" {
		return doc, nil, model.NewClusterError("PBS", what, fmt.Errorf("qstat not found"))
	}
	out, said, err := command.RunSplit(ctx, command.Env(), "PBS", what, p.qstatBin, append([]string{"-f", "-F", "json"}, args...)...)
	if err != nil && !command.Exited(err) {
		return doc, nil, err
	}
	var missing []string
	for _, line := range strings.Split(string(said), "\n") {
		if m := pbsUnknownJobRe.FindStringSubmatch(line); m != nil {
			missing = append(missing, m[1])
		} else if err != nil && strings.TrimSpace(line) != "" && !strings.Contains(line, pbsJobFinished) {
			return doc, nil, model.NewClusterError("PBS", what, command.WithOutput(err, said))
		}
	}
	if err != nil && len(missing) == 0 && !bytes.Contains(said, []byte(pbsJobFinished)) {
		return doc, nil, model.NewClusterError("PBS", what, command.WithOutput(err, said))
	}
	if start := bytes.IndexByte(out, '{'); start >= 0 {
		if err := json.NewDecoder(bytes.NewReader(out[start:])).Decode(&doc); err != nil {
			return doc, nil, model.NewClusterError("PBS", what, fmt.Errorf("unreadable output: %w", err))
		}
	}
	return doc, missing, nil
}

// pbsJobFinished is what qstat and qdel say of a job that ended and that the server still has a record of.
const pbsJobFinished = "Job has finished"

// lookUp asks for ids whatever their state. One call with -x answers for every job where the server keeps a job history.
// Without a history -x prints nothing, not even for a running job, so the queue is asked.
func (p *pbsClient) lookUp(ctx context.Context, what string, ids []model.JobID, args ...string) (pbsJobs, []string, error) {
	for _, id := range ids {
		args = append(args, id.String())
	}
	doc, missing, err := p.askJobs(ctx, what, append([]string{"-x"}, args...)...)
	if err != nil || len(doc.Jobs) > 0 || len(missing) > 0 {
		return doc, missing, err
	}
	return p.askJobs(ctx, what, args...)
}

// States asks for the state of every ID with one qstat, or two where the server keeps no job history.
//   - A job the server says it has no record of is JobNotFound.
//   - An ID that qstat says nothing of is JobUnknown.
func (p *pbsClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	doc, missing, err := p.lookUp(ctx, "job-status", ids)
	if err != nil {
		return nil, err
	}
	return model.StatesOf(ids, doc.list(), pbsMissing(missing, nil)), nil
}

// ListJobs lists the current user's jobs that wait, run or are suspended with one qstat.
// qstat lists the jobs of every user where the server lets it, so the owner is checked.
func (p *pbsClient) ListJobs(ctx context.Context, _ model.ListOptions) ([]model.JobInfo, error) {
	doc, _, err := p.askJobs(ctx, "list-jobs", "-t")
	if err != nil {
		return nil, err
	}
	doc.keepOwn()
	return slices.DeleteFunc(doc.list(), func(j model.JobInfo) bool { return j.State.Ended() }), nil
}

// LookupJobs finds the user's own jobs among ids. An array is answered with its tasks.
func (p *pbsClient) LookupJobs(ctx context.Context, ids []model.JobID) ([]model.JobInfo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	doc, missing, err := p.lookUp(ctx, "look-up-jobs", ids, "-t")
	if err != nil {
		return nil, err
	}
	others := doc.keepOwn()
	return model.AnswerIDs(ids, doc.list(), pbsMissing(missing, others)), nil
}

// keepOwn drops the jobs of other users and returns their IDs.
func (d pbsJobs) keepOwn() (others []string) {
	me := utils.CurrentUsername()
	for id, j := range d.Jobs {
		if owner, _, _ := strings.Cut(j.Owner, "@"); owner != me {
			others = append(others, id)
			delete(d.Jobs, id)
		}
	}
	return others
}

// pbsMissing is the state of an ID that has no record in the document. missing and others hold the IDs
// the server does not know and those of other users, with the server's name in them.
func pbsMissing(missing, others []string) func(model.JobID) model.JobState {
	gone := map[string]bool{}
	for _, id := range slices.Concat(missing, others) {
		gone[id] = true
		if parsed, ok := parsePbsJobID(id); ok {
			gone[pbsShortID(parsed).String()] = true
		}
	}
	return func(id model.JobID) model.JobState {
		if gone[id.String()] {
			return model.JobNotFound
		}
		return model.JobUnknown
	}
}

// pbsShortID is id without the name of the server, a form that the PBS commands take too.
func pbsShortID(id model.JobID) model.JobID {
	job, _, _ := strings.Cut(id.Job, ".")
	task, _, _ := strings.Cut(id.Task, ".")
	return model.JobID{Job: job, Task: task}
}

// list is the jobs in the order of their IDs. An array whose tasks are in the document is left out, since its tasks stand for it.
func (d pbsJobs) list() []model.JobInfo {
	var jobs []model.JobInfo
	arrays := map[model.JobID]bool{}
	for text, record := range d.Jobs {
		id, ok := parsePbsJobID(text)
		if !ok {
			continue
		}
		if id.IsTask() {
			arrays[id.Whole()] = true
			// A waiting task may not say that it is held. Its array does.
			if array, ok := d.Jobs[id.Whole().String()]; ok && record.State == "Q" && array.State == "H" {
				record.Substate = array.Substate
			}
		}
		jobs = append(jobs, record.info(id, d.Timestamp))
	}
	jobs = slices.DeleteFunc(jobs, func(j model.JobInfo) bool { return arrays[j.ID] })
	model.SortJobs(jobs)
	return jobs
}

// Substates of a job, which tell apart what job_state does not.
const (
	pbsSubstateHeld       = "20" // held, where a job that waits for another is H too
	pbsSubstateDependency = "22" // waits for another job
	pbsSubstateDeleted    = "91" // ended because a user deleted it
)

// state is the state of a job.
//   - B is an array with a task that has started, and S a suspended job.
//   - A task of a held array is Q, and its substate or that of its array says held.
//   - F is a job that ended, and X a task that ended in an array that still runs.
//   - A job without an Exit_status never ran: it was deleted while it waited, or its dependency could not be met.
func (r pbsJob) state() model.JobState {
	switch r.State {
	case "Q", "H", "W", "T":
		if r.Substate == pbsSubstateHeld {
			return model.JobHeld
		}
		return model.JobPending
	case "R", "E", "B":
		return model.JobRunning
	case "S":
		return model.JobSuspended
	case "C", "F", "X":
		switch {
		case r.Substate == pbsSubstateDeleted || r.ExitStatus == "":
			return model.JobCancelled
		case r.ExitStatus == "0":
			return model.JobSuccess
		}
		return model.JobFailed
	}
	return model.JobUnknown
}

// pbsHolds is what each letter of Hold_Types stands for.
var pbsHolds = []struct{ letter, words string }{{"u", "user hold"}, {"o", "operator hold"}, {"s", "system hold"}}

// info builds a JobInfo. now is the server's time in seconds since 1970.
func (r pbsJob) info(id model.JobID, now int64) model.JobInfo {
	j := model.JobInfo{
		ID: id, Name: r.Name, State: r.state(), Source: model.SourceQueue,
		Cpus: r.Request["ncpus"].count(), MemMB: r.Request["mem"].memMB(),
		SubmitTime: parsePbsTime(r.Submitted),
	}
	if short := pbsShortID(id); short != id {
		j.Alias = short
	}
	if id.IsTask() {
		j.ArrayIndex = string(r.ArrayIndex)
		if j.ArrayIndex == "" {
			_, rest, _ := strings.Cut(id.Task, "[")
			j.ArrayIndex, _, _ = strings.Cut(rest, "]")
		}
	}
	if r.Queue != "" {
		j.Partitions = []string{r.Queue}
	}
	if n := r.Request["ngpus"].count(); n > 0 {
		j.Gpus = []model.JobGpu{{Type: "gpu", Count: n}}
	}
	j.TimeLimit, _ = parsePbsWalltime(string(r.Request["walltime"]))
	r.setLayout(&j)
	j.DependsOn = r.dependencies(j.State)
	j.Stdout, j.Stderr = pbsLogPath(r.Output, j.ArrayIndex), pbsLogPath(r.Error, j.ArrayIndex)

	if j.State.Waiting() {
		j.Reason = r.Comment
		if j.Reason == "" && j.State == model.JobHeld {
			var holds []string
			for _, h := range pbsHolds {
				if strings.Contains(r.Hold, h.letter) {
					holds = append(holds, h.words)
				}
			}
			j.Reason = strings.Join(holds, ", ")
		}
		return j
	}
	j.StartTime = parsePbsTime(r.Started)
	j.Elapsed, _ = parsePbsWalltime(string(r.Used["walltime"]))
	if j.State == model.JobRunning && !j.StartTime.IsZero() && now > 0 {
		// The figure of a running job is 0 at first, and minutes old later.
		j.Elapsed = max(time.Unix(now, 0).Sub(j.StartTime), 0)
	}
	if j.State.Ended() {
		j.Source = model.SourceHistory
		r.setEnd(&j)
	}
	return j
}

// setLayout fills the nodes and the ranks.
//   - A chunk of the select may share a host with another, so the nodes of a job that waits are known only for one chunk.
func (r pbsJob) setLayout(j *model.JobInfo) {
	for _, slot := range strings.Split(r.ExecHost, "+") {
		if host, _, _ := strings.Cut(slot, "/"); host != "" && !slices.Contains(j.NodeList, host) {
			j.NodeList = append(j.NodeList, host)
		}
	}
	j.NodeCount = len(j.NodeList)
	if j.NodeCount == 0 && r.Request["nodect"].count() == 1 {
		j.NodeCount = 1
	}
	var spec model.ResourceSpec
	if _, err := parsePbsResourceList("select="+string(r.Request["select"]), &spec); err != nil || spec.Ranks <= 1 {
		return
	}
	j.Ranks, j.CpusPerRank = spec.Ranks, spec.CpusPerRank
	if j.NodeCount > 0 && spec.RanksPerNode*j.NodeCount == j.Ranks {
		j.RanksPerNode = spec.RanksPerNode
	}
}

// Exit statuses that PBS itself gives a job. A release without them gives a job over a limit the status of a kill.
const (
	pbsExitWalltime = -29
	pbsExitMemory   = -27
)

// setEnd fills the times, the usage and how an ended job ended.
//   - Above 256 the status is a kill by PBS, which does not say why. Above 128 it is a signal, as a shell counts it.
//   - mtime is the end of the job on a release without obittime.
func (r pbsJob) setEnd(j *model.JobInfo) {
	j.EndTime = parsePbsTime(r.Ended)
	if j.EndTime.IsZero() {
		j.EndTime = parsePbsTime(r.Modified)
	}
	if cpu, err := parsePbsWalltime(string(r.Used["cput"])); err == nil {
		j.CpuTime = &cpu
	}
	j.PeakMemMB = r.Used["mem"].memMB()

	status, err := strconv.Atoi(string(r.ExitStatus))
	if err != nil || j.State == model.JobCancelled {
		return
	}
	switch {
	case status == pbsExitWalltime:
		j.Failure = model.FailureTimeout
	case status == pbsExitMemory:
		j.Failure = model.FailureOutOfMemory
	case status < 0:
		j.Reason = r.Comment
	case status == 0:
		j.ExitCode = &status
	case status <= 256:
		j.Failure, j.ExitCode = model.FailureNonzeroExit, &status
		if signal := status - 128; signal > 0 && signal <= 64 {
			j.ExitSignal = &signal
		}
	}
}

// dependencies reads the parents of a job, such as "afterok:3.head@head:4.head@head,afterany:5.head@head".
//   - The before rules name the jobs that wait for this one, so they are left out.
//   - PBS does not say which parent keeps a job waiting. Only a parent that is alone is known to be the one that failed.
func (r pbsJob) dependencies(state model.JobState) []model.JobDependency {
	dropped := state == model.JobCancelled && r.Substate != pbsSubstateDeleted
	open := dropped || r.Substate == pbsSubstateDependency
	var deps []model.JobDependency
	for _, rule := range strings.Split(r.Depend, ",") {
		kind, parents, _ := strings.Cut(rule, ":")
		if !strings.HasPrefix(kind, "after") {
			continue
		}
		for _, parent := range strings.Split(parents, ":") {
			id, _, _ := strings.Cut(parent, "@")
			deps = append(deps, model.JobDependency{Type: kind, JobID: id, Satisfied: !open})
		}
	}
	if dropped && len(deps) == 1 {
		deps[0].Failed = true
	}
	return deps
}

// parsePbsTime reads "Thu Dec 31 01:37:02 2026" as local time. Anything unreadable is the zero time.
func parsePbsTime(s string) time.Time {
	t, err := time.ParseInLocation(time.ANSIC, s, time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}

// pbsLogPath is the path in "host:path", for the task with this index.
func pbsLogPath(s, index string) string {
	if host, file, found := strings.Cut(s, ":"); found && !strings.Contains(host, "/") {
		s = file
	}
	if index == "" {
		return s
	}
	return strings.ReplaceAll(s, "^array_index^", index)
}

// Cancel cancels ids with one qdel, which deletes what it can and prints a line for each job it cannot.
//   - A line that says that a job has finished may not name the job. With one ID it is about that one.
//   - Any other line without an ID is about the call, so every ID that has no line of its own failed.
func (p *pbsClient) Cancel(ctx context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	qdelBin := command.Sibling(p.qsubBin, "qdel")
	if qdelBin == "" {
		return nil, model.NewClusterError("PBS", "cancel jobs", fmt.Errorf("qdel not found"))
	}
	args := make([]string, len(ids))
	for i, id := range ids {
		args[i] = id.String()
	}
	out, err := command.Run(ctx, "PBS", "cancel-jobs", qdelBin, args...)
	if err != nil && !command.Exited(err) {
		return nil, err
	}
	results := make([]model.CancelResult, len(ids))
	for i, id := range ids {
		results[i] = model.CancelResult{ID: id, Outcome: model.CancelSent}
	}
	if err == nil {
		return results, nil
	}
	refuse := func(r *model.CancelResult, line string) { r.Outcome, r.Message = model.CancelError, line }
	var general []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		words := strings.Fields(line)
		named := false
		for i, id := range ids {
			if slices.ContainsFunc(words, func(w string) bool {
				said, ok := parsePbsJobID(w)
				return ok && (said == id || pbsShortID(said) == id)
			}) {
				refuse(&results[i], line)
				named = true
			}
		}
		if !named && (len(ids) == 1 || !strings.Contains(line, pbsJobFinished)) {
			general = append(general, line)
		}
	}
	if len(general) > 0 {
		for i := range results {
			if results[i].Outcome == model.CancelSent {
				refuse(&results[i], command.WithOutput(err, []byte(strings.Join(general, "\n"))).Error())
			}
		}
	}
	return results, nil
}
