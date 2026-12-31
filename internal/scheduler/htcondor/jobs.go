package htcondor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// jobAd is the attributes of a job that are read. An attribute that is an expression reads as not set.
type jobAd struct {
	Cluster      adNumber `json:"ClusterId"`
	Proc         adNumber `json:"ProcId"`
	Universe     adNumber `json:"JobUniverse"`
	Procs        adNumber `json:"TotalSubmitProcs"`
	NextProc     adNumber `json:"JobMaterializeNextProcId"`
	Owner        adText   `json:"Owner"`
	Name         adText   `json:"JobName"`
	Cmd          adText   `json:"Cmd"`
	Status       adNumber `json:"JobStatus"`
	HoldCode     adNumber `json:"HoldReasonCode"`
	LastHoldCode adNumber `json:"LastHoldReasonCode"`
	HoldReason   adText   `json:"HoldReason"`
	RemoveReason adText   `json:"RemoveReason"`
	ExitCode     adNumber `json:"ExitCode"`
	BySignal     bool     `json:"ExitBySignal"`
	Signal       adNumber `json:"ExitSignal"`
	AskedCpus    adNumber `json:"RequestCpus"`
	AskedMemory  adNumber `json:"RequestMemory"`
	AskedGpus    adNumber `json:"RequestGPUs"`
	Cpus         adNumber `json:"CpusProvisioned"`
	Memory       adNumber `json:"MemoryProvisioned"`
	Gpus         adNumber `json:"GPUsProvisioned"`
	Host         adText   `json:"RemoteHost"`
	LastHost     adText   `json:"LastRemoteHost"`
	Submitted    adNumber `json:"QDate"`
	Started      adNumber `json:"JobCurrentStartDate"`
	Completed    adNumber `json:"CompletionDate"`
	StatusSince  adNumber `json:"EnteredCurrentStatus"`
	Now          adNumber `json:"ServerTime"`
	UserCpu      adNumber `json:"RemoteUserCpu"`
	SystemCpu    adNumber `json:"RemoteSysCpu"`
	WallClock    adNumber `json:"RemoteWallClockTime"`
	ResidentKB   adNumber `json:"ResidentSetSize"`
	MaxRuntime   adNumber `json:"MaxRuntime"`
	Out          adText   `json:"Out"`
	Err          adText   `json:"Err"`
	Dir          adText   `json:"Iwd"`
}

// jobAdAttributes is the names that the tools are asked for. A whole ad holds the job's environment.
const jobAdAttributes = "ClusterId,ProcId,JobUniverse,TotalSubmitProcs,JobMaterializeNextProcId,Owner,JobName,Cmd,JobStatus,HoldReasonCode," +
	"LastHoldReasonCode,HoldReason,RemoveReason,ExitCode,ExitBySignal,ExitSignal,RequestCpus,RequestMemory,RequestGPUs," +
	"CpusProvisioned,MemoryProvisioned,GPUsProvisioned,RemoteHost,LastRemoteHost,QDate,JobCurrentStartDate,CompletionDate," +
	"EnteredCurrentStatus,ServerTime,RemoteUserCpu,RemoteSysCpu,RemoteWallClockTime,ResidentSetSize,MaxRuntime,Out,Err,Iwd"

// adNumber is a number of an ad. set is false for an attribute that is missing, null or an expression.
type adNumber struct {
	value float64
	set   bool
}

func (n *adNumber) UnmarshalJSON(data []byte) error {
	n.set = string(data) != "null" && json.Unmarshal(data, &n.value) == nil
	return nil
}

func (n adNumber) int() int { return int(n.value) }

// date is seconds since 1970, and the zero time for 0.
func (n adNumber) date() time.Time {
	if n.value <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(n.value), 0)
}

func (n adNumber) seconds() time.Duration { return time.Duration(n.value * float64(time.Second)) }

// adText is a text of an ad, "" for an attribute that is missing or no text.
type adText string

func (t *adText) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) == nil {
		*t = adText(s)
	}
	return nil
}

// askAds runs condor_q or condor_history for the given IDs, or for the jobs its options pick. A job they have no record of gives no ad and no message.
func askAds(ctx context.Context, what, bin string, ids []string) ([]jobAd, error) {
	if bin == "" {
		return nil, model.NewClusterError("HTCondor", what, fmt.Errorf("condor_q or condor_history not found"))
	}
	out, said, err := command.RunSplit(ctx, command.Env(), "HTCondor", what, bin, append(slices.Clone(ids), "-json", "-attributes", jobAdAttributes)...)
	if err != nil {
		if !command.Exited(err) {
			return nil, err
		}
		return nil, model.NewClusterError("HTCondor", what, command.WithOutput(err, append(said, out...)))
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var ads []jobAd
	if err := json.Unmarshal(out, &ads); err != nil {
		return nil, model.NewClusterError("HTCondor", what, fmt.Errorf("unreadable output: %w", err))
	}
	return ads, nil
}

// queued asks condor_q once for the jobs of ids, or for the user's own jobs without ids.
//   - It asks for whole clusters, since a task that is not made yet is known only from the others of its cluster.
func (h *htcondorClient) queued(ctx context.Context, what string, ids []model.JobID) ([]jobAd, error) {
	var clusters []string
	for _, id := range ids {
		if !slices.Contains(clusters, id.Job) {
			clusters = append(clusters, id.Job)
		}
	}
	return askAds(ctx, what, h.condorQBin, clusters)
}

// States asks for the state of every ID with one condor_q. A job that has left the queue is JobNotFound.
func (h *htcondorClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ads, err := h.queued(ctx, "job-status", ids)
	if err != nil {
		return nil, err
	}
	return model.StatesOf(ids, jobsFromAds(ads), func(model.JobID) model.JobState { return model.JobNotFound }), nil
}

// ListJobs lists the current user's jobs in the queue with one condor_q. A held job that reads as failed is one of them,
// since it stays there until it is cancelled.
func (h *htcondorClient) ListJobs(ctx context.Context, _ model.ListOptions) ([]model.JobInfo, error) {
	ads, err := h.queued(ctx, "list-jobs", nil)
	if err != nil {
		return nil, err
	}
	ads = slices.DeleteFunc(ads, func(ad jobAd) bool { return ad.Status.int() == statusRemoved || ad.Status.int() == statusCompleted })
	return jobsFromAds(ads), nil
}

// historyGap is how long a job that ended can be in neither the queue nor the history.
var historyGap = 2 * time.Second

// LookupJobs finds the user's own jobs among ids.
//   - One condor_q answers for the jobs in the queue.
//   - One condor_history answers for the other IDs, and for arrays, whose ended tasks are only there.
//   - An ID that neither has is looked up in the history once more after historyGap.
//   - When the history cannot be read, an ID that is not in the queue is JobUnknown.
//   - The jobs of a DAG follow it, those DAGMan has submitted so far.
func (h *htcondorClient) LookupJobs(ctx context.Context, ids []model.JobID) ([]model.JobInfo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ads, err := h.queued(ctx, "look-up-jobs", ids)
	if err != nil {
		return nil, err
	}
	jobs := jobsFromAds(ads)

	missing := model.JobNotFound
	ask := func(want []string) {
		if len(want) == 0 || missing != model.JobNotFound {
			return
		}
		past, err := askAds(ctx, "job-history", command.Sibling(h.condorSubmitBin, "condor_history"), want)
		if err != nil {
			missing = model.JobUnknown
			return
		}
		ads = append(ads, past...)
		for _, j := range jobsFromAds(past) {
			if !slices.ContainsFunc(jobs, func(have model.JobInfo) bool { return have.ID == j.ID }) {
				jobs = append(jobs, j)
			}
		}
	}
	unknown := func(arrays bool) (want []string) {
		for _, id := range ids {
			i := slices.IndexFunc(jobs, func(j model.JobInfo) bool { return j.Named(id) })
			if i < 0 || (arrays && jobs[i].IsTask() && !id.IsTask()) {
				want = append(want, id.String())
			}
		}
		return want
	}
	ask(unknown(true))
	if again := unknown(false); len(again) > 0 && missing == model.JobNotFound {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(historyGap):
		}
		ask(again)
	}
	for _, dag := range ads {
		if dag.Universe.int() != universeScheduler || !slices.Contains(ids, model.JobID{Job: strconv.Itoa(dag.Cluster.int())}) {
			continue
		}
		for _, j := range h.dagJobs(ctx, dag) {
			if !slices.ContainsFunc(jobs, func(have model.JobInfo) bool { return have.ID == j.ID }) {
				jobs = append(jobs, j)
			}
			ids = append(ids, j.ID)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	me := utils.CurrentUsername()
	others := map[string]bool{}
	for _, ad := range ads {
		if string(ad.Owner) != me {
			others[strconv.Itoa(ad.Cluster.int())] = true
		}
	}
	jobs = slices.DeleteFunc(jobs, func(j model.JobInfo) bool { return others[j.ID.Job] })
	return model.AnswerIDs(ids, jobs, func(id model.JobID) model.JobState {
		if others[id.Job] {
			return model.JobNotFound
		}
		return missing
	}), nil
}

// universeScheduler is the JobUniverse of a job that runs on the submit host, as DAGMan does.
const universeScheduler = 7

// dagJobs is the jobs of a DAG in the queue and the history, by ID. What cannot be read is left out.
// The history is read back to the submission of the DAG, not to its start.
func (h *htcondorClient) dagJobs(ctx context.Context, dag jobAd) []model.JobInfo {
	inDag := []string{"-constraint", fmt.Sprintf("DAGManJobId == %d", dag.Cluster.int())}
	since := append(slices.Clone(inDag), "-since", fmt.Sprintf("EnteredCurrentStatus < %d", dag.Submitted.date().Unix()))
	ads, _ := askAds(ctx, "dag-jobs", h.condorQBin, inDag)
	past, _ := askAds(ctx, "dag-history", command.Sibling(h.condorSubmitBin, "condor_history"), since)
	var jobs []model.JobInfo
	for _, j := range jobsFromAds(append(ads, past...)) {
		if !slices.ContainsFunc(jobs, func(have model.JobInfo) bool { return have.ID == j.ID }) {
			jobs = append(jobs, j)
		}
	}
	slices.SortFunc(jobs, func(a, b model.JobInfo) int { return model.CompareJobIDs(a.ID, b.ID) })
	return jobs
}

// The values of JobStatus.
const (
	statusIdle         = 1
	statusRunning      = 2
	statusRemoved      = 3
	statusCompleted    = 4
	statusHeld         = 5
	statusTransferring = 6 // the output of a job that ended is on its way
	statusSuspended    = 7
)

// The values of HoldReasonCode of a job that will not run again by itself.
const (
	holdExecFailed    = 6  // its script could not be run
	holdMemory        = 34 // it used more than its memory
	holdJobTime       = 46 // it was over allowed_job_duration
	holdExecutionTime = 47 // it was over allowed_execute_duration
)

// holdFailures is the holds that end a job, and the failure each one is.
var holdFailures = map[int]string{
	holdExecFailed: "", holdMemory: model.FailureOutOfMemory, holdJobTime: model.FailureTimeout, holdExecutionTime: model.FailureTimeout,
}

// removedByRule starts the RemoveReason of a job that its own periodic_remove ended.
const removedByRule = "The job attribute PeriodicRemove"

// state is the state of a job. A job that a rule of its own removed failed, and one removed by condor_rm is cancelled.
func (ad jobAd) state() model.JobState {
	switch ad.Status.int() {
	case statusIdle:
		return model.JobPending
	case statusRunning, statusTransferring:
		return model.JobRunning
	case statusSuspended:
		return model.JobSuspended
	case statusHeld:
		if _, ended := holdFailures[ad.HoldCode.int()]; ended {
			return model.JobFailed
		}
		return model.JobHeld
	case statusRemoved:
		if strings.HasPrefix(string(ad.RemoveReason), removedByRule) {
			return model.JobFailed
		}
		return model.JobCancelled
	case statusCompleted:
		if ad.BySignal || ad.ExitCode.int() != 0 {
			return model.JobFailed
		}
		return model.JobSuccess
	}
	return model.JobUnknown
}

// jobsFromAds is the jobs of ads.
//   - A cluster of several procs is an array, and each proc a task.
//   - With max_materialize the queue makes the tasks one after the other. The ones that are not made yet are added as waiting.
func jobsFromAds(ads []jobAd) []model.JobInfo {
	jobs := make([]model.JobInfo, 0, len(ads))
	expanded := map[int]bool{}
	for _, ad := range ads {
		jobs = append(jobs, ad.info())
		switch ad.Status.int() {
		case statusRemoved, statusCompleted:
			continue // its next task is as it was when this one ended
		}
		if expanded[ad.Cluster.int()] || !ad.NextProc.set {
			continue
		}
		expanded[ad.Cluster.int()] = true
		for proc := ad.NextProc.int(); proc < ad.Procs.int(); proc++ {
			waiting := jobAd{
				Cluster: ad.Cluster, Proc: adNumber{float64(proc), true}, Procs: ad.Procs, Status: adNumber{statusIdle, true},
				Name: ad.Name, Cmd: ad.Cmd, AskedCpus: ad.AskedCpus, AskedMemory: ad.AskedMemory, AskedGpus: ad.AskedGpus,
				MaxRuntime: ad.MaxRuntime, Submitted: ad.Submitted,
			}
			jobs = append(jobs, waiting.info())
		}
	}
	return jobs
}

// info builds a JobInfo. The ID that condor_q prints for a single job, "196.0", is its alias.
func (ad jobAd) info() model.JobInfo {
	cluster, proc := strconv.Itoa(ad.Cluster.int()), strconv.Itoa(ad.Proc.int())
	j := model.JobInfo{
		ID: model.JobID{Job: cluster}, Name: string(ad.Name), State: ad.state(), Source: model.SourceQueue,
		Cpus: ad.AskedCpus.int(), MemMB: int64(ad.AskedMemory.value), NodeCount: 1,
		TimeLimit: ad.MaxRuntime.seconds(), SubmitTime: ad.Submitted.date(),
		Stdout: ad.path(ad.Out), Stderr: ad.path(ad.Err),
	}
	task := model.JobID{Job: cluster, Task: cluster + "." + proc}
	if ad.Procs.int() > 1 || ad.Proc.int() > 0 {
		j.ID, j.ArrayIndex = task, proc
	} else {
		j.Alias = task
	}
	if j.Name == "" {
		j.Name = path.Base(string(ad.Cmd))
	}
	gpus := ad.AskedGpus.int()
	if !j.State.Waiting() {
		if ad.Cpus.set {
			j.Cpus, j.MemMB, gpus = ad.Cpus.int(), int64(ad.Memory.value), max(ad.Gpus.int(), 0)
		}
		if host := string(ad.Host + ad.LastHost); host != "" {
			if ad.Host != "" {
				host = string(ad.Host)
			}
			_, node, found := strings.Cut(host, "@")
			if !found {
				node = host
			}
			j.NodeList = []string{node}
		}
		j.StartTime = ad.Started.date()
		j.Elapsed = ad.WallClock.seconds()
	}
	if gpus > 0 {
		j.Gpus = []model.JobGpu{{Type: "gpu", Count: gpus}}
	}

	switch {
	case j.State.Started():
		// The wall clock of a run is added only when the run ends.
		if ad.Now.set && ad.Started.set {
			j.Elapsed = max(ad.Now.seconds()-ad.Started.seconds(), 0)
		}
	case j.State == model.JobHeld:
		j.Reason = string(ad.HoldReason)
	case j.State.Ended():
		ad.setEnd(&j)
	}
	return j
}

// setEnd fills the end, the usage and how an ended job ended.
//   - One rule can end a job for its time and for its memory. The last hold says memory, and the time it ran says time.
//     A rule of the user's own gives only the reason.
func (ad jobAd) setEnd(j *model.JobInfo) {
	j.EndTime = ad.Completed.date()
	if j.EndTime.IsZero() {
		j.EndTime = ad.StatusSince.date()
	}
	cpu := ad.UserCpu.seconds() + ad.SystemCpu.seconds()
	j.CpuTime, j.PeakMemMB = &cpu, int64(ad.ResidentKB.value)/1024
	if ad.Status.int() != statusHeld {
		j.Source = model.SourceHistory
	}

	switch ad.Status.int() {
	case statusHeld:
		j.Failure, j.Reason = holdFailures[ad.HoldCode.int()], string(ad.HoldReason)
	case statusRemoved:
		if j.State != model.JobFailed {
			return
		}
		switch {
		case ad.MaxRuntime.value > 0 && ad.WallClock.value >= ad.MaxRuntime.value:
			j.Failure = model.FailureTimeout
		case ad.LastHoldCode.int() == holdMemory:
			j.Failure = model.FailureOutOfMemory
		default:
			j.Reason = string(ad.RemoveReason)
		}
	case statusCompleted:
		if j.State == model.JobFailed {
			j.Failure = model.FailureNonzeroExit
		}
		if ad.BySignal {
			signal := ad.Signal.int()
			j.ExitSignal = &signal
		} else if ad.ExitCode.set {
			code := ad.ExitCode.int()
			j.ExitCode = &code
		}
	}
}

// path is a log file of the job as an absolute path, "" for one that is not kept.
func (ad jobAd) path(file adText) string {
	switch {
	case file == "" || file == "/dev/null":
		return ""
	case path.IsAbs(string(file)):
		return string(file)
	}
	return path.Join(string(ad.Dir), string(file))
}

// Cancel cancels the jobs and whole arrays among ids with one condor_rm, and each task with its own.
//   - condor_rm says one thing for a call with several clusters, and does not name one that is gone.
//   - A task it does not find is named, but only in the answer to a call of its own.
func (h *htcondorClient) Cancel(ctx context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	condorRmBin := command.Sibling(h.condorSubmitBin, "condor_rm")
	if condorRmBin == "" {
		return nil, model.NewClusterError("HTCondor", "cancel jobs", fmt.Errorf("condor_rm not found"))
	}
	var calls [][]model.JobID
	var whole []model.JobID
	for _, id := range ids {
		if id.IsTask() {
			calls = append(calls, []model.JobID{id})
		} else {
			whole = append(whole, id)
		}
	}
	if len(whole) > 0 {
		calls = append(calls, whole)
	}
	var results []model.CancelResult
	for _, call := range calls {
		args := make([]string, len(call))
		for i, id := range call {
			args[i] = id.String()
		}
		out, err := command.Run(ctx, "HTCondor", "cancel-jobs", condorRmBin, args...)
		if err != nil && !command.Exited(err) {
			return nil, err
		}
		for _, id := range call {
			result := model.CancelResult{ID: id, Outcome: model.CancelSent}
			if err != nil {
				result.Outcome, result.Message = model.CancelError, command.WithOutput(err, bytes.TrimSpace(out)).Error()
			}
			results = append(results, result)
		}
	}
	return results, nil
}
