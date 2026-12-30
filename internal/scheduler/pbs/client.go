package pbs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// pbsClient is the Client of PBS.
//
// NOTE: Only PBS Pro/OpenPBS is supported; Torque is not in the plan.
//
// EXPERIMENTAL: PBS is tested on a small test cluster only and may have edge cases. Feedback welcome.
type pbsClient struct {
	qsubBin           string
	qstatBin          string
	pbsnodesBin       string
	cachedClusterInfo *model.ClusterInfo
}

// newPbsClient runs PBS through its commands, from the absolute path of qsub.
func newPbsClient(binPath string) *pbsClient {
	qstatCmd := command.Sibling(binPath, "qstat")
	pbsnodesCmd := command.Sibling(binPath, "pbsnodes")

	return &pbsClient{
		qsubBin:     binPath,
		qstatBin:    qstatCmd,
		pbsnodesBin: pbsnodesCmd,
	}
}

func (p *pbsClient) Kind() *model.Kind { return Kind }

func (p *pbsClient) Bin() string { return p.qsubBin }

// Version returns the PBS version string, or "" on failure.
func (p *pbsClient) Version(ctx context.Context) string {
	version, err := p.getPbsVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getPbsVersion attempts to get the PBS version
func (p *pbsClient) getPbsVersion(ctx context.Context) (string, error) {
	output, err := command.Run(ctx, "PBS", "get-version", p.qsubBin, "--version")
	if err != nil {
		return "", err
	}

	versionStr := strings.TrimSpace(string(output))
	return versionStr, nil
}

// buildPbsDepFlag returns the -W depend= flag string for qsub, or "" if deps is empty.
// Format: -W depend=afterok:ID1:ID2,afternotok:ID3,afterany:ID4
func buildPbsDepFlag(deps []model.Dependency) string {
	var parts []string
	for _, dep := range deps {
		if len(dep.JobIDs) > 0 {
			parts = append(parts, dep.Type+":"+strings.Join(dep.JobIDs, ":"))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("-W depend=%s", strings.Join(parts, ","))
}

var pbsIDRe = regexp.MustCompile(`^([0-9]+)(?:\[([0-9]*)\])?(\.[A-Za-z0-9._-]+)?$`)

// parsePbsJobID reads the ID of a job, "123.server", an array, "123[].server", or a task, "123[4].server".
// The server may be left out.
func parsePbsJobID(text string) (model.JobID, bool) {
	m := pbsIDRe.FindStringSubmatch(text)
	switch {
	case m == nil:
		return model.JobID{}, false
	case m[2] != "":
		return model.JobID{Job: m[1] + "[]" + m[3], Task: text}, true
	}
	return model.JobID{Job: text}, true
}

// pbsJobIDRe matches the line of qsub's output that is the job ID, such as "123.server" or "123[].server".
// A site can print notes on lines around it.
var pbsJobIDRe = regexp.MustCompile(`(?m)^[0-9]+(\[\])?(\.\S+)?[ \t\r]*$`)

// openDependencies returns the dependencies that still have to be waited for.
//   - qsub accepts a job that waits for an ended one, and PBS may then hold it for ever or delete it without a word.
//   - A dependency that an ended job already meets is left out, and one it can never meet is an error.
//   - So is a job PBS has no record of, since how it ended is not known.
//   - A job whose state cannot be read is kept, and qsub answers for it.
func (p *pbsClient) openDependencies(ctx context.Context, deps []model.Dependency) ([]model.Dependency, error) {
	var open []model.Dependency
	for _, dep := range deps {
		var waiting []string
		for _, id := range dep.JobIDs {
			state, err := model.StateOf(ctx, p, id)
			switch {
			case err != nil || !state.Gone():
				waiting = append(waiting, id)
			case state == model.JobNotFound:
				return nil, fmt.Errorf("%w: PBS has no record of job %s, which may have ended; nothing was submitted", model.ErrDependencyEnded, id)
			case dep.Type == model.DependencyAfterOK && state != model.JobSuccess, dep.Type == model.DependencyAfterNotOK && state == model.JobSuccess:
				return nil, fmt.Errorf("%w: job %s has already ended (%s), so %s cannot be met; nothing was submitted", model.ErrDependencyEnded, id, state, dep.Type)
			}
		}
		if len(waiting) > 0 {
			open = append(open, model.Dependency{Type: dep.Type, JobIDs: waiting})
		}
	}
	return open, nil
}

// pbsLimitedArray matches an array directive of tasks 1 to N with a limit, the form of --array-limit.
var pbsLimitedArray = regexp.MustCompile(`(?m)^#PBS (-J 1-(?:[2-9]|[1-9][0-9]+)%[1-9][0-9]*)$`)

// limitedPbsArray returns the array option of a job script that has a limit, or "".
func limitedPbsArray(scriptPath string) string {
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		return ""
	}
	if m := pbsLimitedArray.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}

// Submit submits a job with qsub and returns its ID.
func (p *pbsClient) Submit(ctx context.Context, scriptPath string, deps []model.Dependency) (model.JobID, error) {
	if err := Kind.CheckDependencies(deps); err != nil {
		return model.JobID{}, err
	}
	deps, err := p.openDependencies(ctx, deps)
	if err != nil {
		return model.JobID{}, err
	}
	args := []string{scriptPath}

	// Add dependency flag if provided
	if flag := buildPbsDepFlag(deps); flag != "" {
		args = append([]string{flag}, args...)
	}

	// Execute qsub
	output, err := command.Run(ctx, "PBS", "submit", p.qsubBin, args...)
	if err != nil {
		// The range is valid without its %limit, so the limit is what this PBS refuses.
		if strings.Contains(string(output), "illegal -J value") {
			if limited := limitedPbsArray(scriptPath); limited != "" {
				return model.JobID{}, fmt.Errorf("%w: qsub refused %q", model.ErrArrayLimitUnsupported, limited)
			}
		}
		return model.JobID{}, model.NewSubmissionError("PBS", filepath.Base(scriptPath), string(output), err)
	}

	jobID, ok := parsePbsJobID(strings.TrimSpace(pbsJobIDRe.FindString(string(output))))
	if !ok {
		return model.JobID{}, fmt.Errorf("%w: %s", model.ErrJobIDParseFailed, string(output))
	}

	return jobID, nil
}

// ClusterInfo reads the nodes, the queues and the server of PBS, each with one call.
//   - What a failed call would have told is left out, and such an answer is not remembered.
func (p *pbsClient) ClusterInfo(ctx context.Context) (*model.ClusterInfo, error) {
	if p.cachedClusterInfo != nil {
		return p.cachedClusterInfo, nil
	}

	var nodes struct {
		Nodes map[string]pbsNode `json:"nodes"`
	}
	var queues struct {
		Queues map[string]pbsQueue `json:"Queue"`
	}
	var server struct {
		Servers map[string]pbsServer `json:"Server"`
	}
	calls := []struct {
		what, bin, args string
		into            any
	}{
		{"query nodes", p.pbsnodesBin, "-av", &nodes},
		{"query queues", p.qstatBin, "-Qf", &queues},
		{"query server", p.qstatBin, "-Bf", &server},
	}
	errs := make([]error, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		if c.bin != "" {
			wg.Go(func() { errs[i] = readPbsJSON(ctx, c.into, c.what, c.bin, c.args) })
		}
	}
	wg.Wait()
	failed := slices.DeleteFunc(errs, func(err error) bool { return err == nil })

	info := &model.ClusterInfo{AvailableGpus: []model.GpuInfo{}, Limits: []model.ResourceLimits{}}
	for _, t := range pbsNodeTypes(nodes.Nodes, func(pbsNode) bool { return true }) {
		info.MaxCpusPerNode = max(info.MaxCpusPerNode, t.Cpus)
		info.MaxMemMBPerNode = max(info.MaxMemMBPerNode, t.MemMB)
	}
	var defaults pbsServer
	for _, s := range server.Servers {
		defaults = s
	}
	info.Limits = pbsLimits(queues.Queues, nodes.Nodes, defaults)
	for _, l := range info.Limits {
		if l.MaxGpus > 0 {
			info.AvailableGpus = append(info.AvailableGpus, model.GpuInfo{Type: "gpu", Total: l.MaxGpus, Partition: l.Partition})
		}
	}

	if err := info.Check(failed); err != nil {
		return nil, err
	}
	if len(failed) == 0 {
		p.cachedClusterInfo = info
	}
	return info, nil
}

// readPbsJSON runs a PBS query with JSON output and decodes it.
func readPbsJSON(ctx context.Context, into any, what, bin, args string) error {
	output, err := command.Run(ctx, "PBS", what, bin, args, "-F", "json")
	if err != nil {
		return model.NewClusterError("PBS", what, command.WithOutput(err, output))
	}
	// The output holds what the tool printed on stderr too, which comes before or after the document.
	start := max(bytes.IndexByte(output, '{'), 0)
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(into); err != nil {
		return model.NewClusterError("PBS", what, fmt.Errorf("unreadable output: %w", err))
	}
	return nil
}

// pbsValue is a value of a PBS document, which has a whole number bare and any other value quoted.
type pbsValue string

func (v *pbsValue) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) != nil {
		text = string(data)
	}
	*v = pbsValue(text)
	return nil
}

func (v pbsValue) count() int {
	n, _ := strconv.Atoi(string(v))
	return n
}

func (v pbsValue) memMB() int64 {
	kb, _ := parsePbsMemory(string(v))
	return kb / 1024
}

// pbsNode is a vnode, a host or a part of one.
type pbsNode struct {
	State     string              `json:"state"`
	Queue     string              `json:"queue"`
	Jobs      []pbsValue          `json:"jobs"`
	Resv      pbsValue            `json:"resv"`
	Pcpus     pbsValue            `json:"pcpus"`
	Available map[string]pbsValue `json:"resources_available"`
	Assigned  map[string]pbsValue `json:"resources_assigned"`
}

type pbsQueue struct {
	Type         string              `json:"queue_type"`
	Enabled      string              `json:"enabled"`
	Started      string              `json:"started"`
	Max          map[string]pbsValue `json:"resources_max"`
	DefaultChunk map[string]pbsValue `json:"default_chunk"`
}

type pbsServer struct {
	DefaultQueue string              `json:"default_queue"`
	Max          map[string]pbsValue `json:"resources_max"`
}

// up reports whether the vnode works, with jobs or without. Its state can be a list, such as "down,offline".
func (n pbsNode) up() bool {
	for state := range strings.SplitSeq(n.State, ",") {
		switch strings.TrimSpace(state) {
		case "free", "busy", "job-busy", "job-exclusive", "resv-exclusive":
		default:
			return false
		}
	}
	return true
}

// free reports whether the vnode takes more jobs. It may run some.
func (n pbsNode) free() bool { return n.State == "free" }

func (n pbsNode) cpus() int {
	if v, ok := n.Available["ncpus"]; ok {
		return v.count()
	}
	return n.Pcpus.count()
}

// pbsNodeTypes describes the hosts of the vnodes that serve picks, one per host. The vnodes of a host add up.
//   - A host is up when a vnode of it is, and idle when no job or reservation holds a vnode that is up.
//   - Only a vnode that takes more jobs has idle CPUs and GPUs.
//   - PBS names no GPU model, and a request carries a count alone, so every GPU is of type gpu.
func pbsNodeTypes(nodes map[string]pbsNode, serves func(pbsNode) bool) []model.NodeType {
	type host struct {
		cpus, idleCpus, gpus, idleGpus int
		memMB                          int64
		up, held                       bool
	}
	hosts := map[string]*host{}
	for name, n := range nodes {
		if !serves(n) {
			continue
		}
		if h := string(n.Available["host"]); h != "" {
			name = h
		}
		if hosts[name] == nil {
			hosts[name] = &host{}
		}
		h := hosts[name]
		cpus, gpus := n.cpus(), n.Available["ngpus"].count()
		h.cpus, h.gpus, h.memMB = h.cpus+cpus, h.gpus+gpus, h.memMB+n.Available["mem"].memMB()
		if n.free() {
			h.idleCpus += max(cpus-n.Assigned["ncpus"].count(), 0)
			h.idleGpus += max(gpus-n.Assigned["ngpus"].count(), 0)
		}
		if n.up() {
			h.up = true
			h.held = h.held || !n.free() || len(n.Jobs) > 0
		}
	}

	types := make([]model.NodeType, 0, len(hosts))
	for _, name := range slices.Sorted(maps.Keys(hosts)) {
		h := hosts[name]
		up, idle := 0, 0
		if h.up {
			up = 1
			if !h.held {
				idle = 1
			}
		}
		t := model.NodeType{Nodes: 1, NodesUp: &up, NodesIdle: &idle, CpusIdle: &h.idleCpus, CpusTotal: &h.cpus, Cpus: h.cpus, MemMB: h.memMB}
		if h.gpus > 0 {
			t.Gpus = []model.NodeGpu{{Type: "gpu", PerNode: h.gpus, Idle: &h.idleGpus}}
		}
		types = append(types, t)
	}
	return types
}

// pbsChunkAmounts are the resources of a chunk that say how much, not which nodes.
var pbsChunkAmounts = []string{"ncpus", "mem", "vmem", "ngpus", "mpiprocs", "ompthreads"}

// servesPbsQueue returns whether a vnode runs the jobs of a queue.
//   - A vnode that names a queue serves that queue alone, and the queue has no other vnodes.
//   - A queue can send its jobs to the vnodes that offer a resource, such as Qlist=long, in default_chunk.
//     A resource that no vnode has ties nothing.
func servesPbsQueue(name string, q pbsQueue, nodes map[string]pbsNode) func(pbsNode) bool {
	own := false
	ties := map[string]string{}
	for _, n := range nodes {
		own = own || n.Queue == name
		for key, value := range q.DefaultChunk {
			if _, has := n.Available[key]; has && !slices.Contains(pbsChunkAmounts, key) {
				ties[key] = string(value)
			}
		}
	}
	return func(n pbsNode) bool {
		if own || n.Queue != "" {
			return n.Queue == name
		}
		for key, want := range ties {
			offered := strings.Split(string(n.Available[key]), ",")
			if !slices.ContainsFunc(offered, func(v string) bool { return strings.TrimSpace(v) == want }) {
				return false
			}
		}
		return true
	}
}

// pbsResvQueue matches the name of a reservation's queue in the reservation's ID, R12 in R12.server.
var pbsResvQueue = regexp.MustCompile(`[RSM][0-9]+`)

// pbsLimits describes the queues, by name.
//   - A queue is up when it takes jobs and runs them.
//   - A limit the queue does not set is the server's.
//   - A routing queue passes jobs on to other queues and has no nodes.
//   - The queue of a reservation is left out.
func pbsLimits(queues map[string]pbsQueue, nodes map[string]pbsNode, server pbsServer) []model.ResourceLimits {
	resvs := map[string]bool{}
	for _, n := range nodes {
		for _, id := range pbsResvQueue.FindAllString(string(n.Resv), -1) {
			resvs[id] = true
		}
	}
	limits := []model.ResourceLimits{}
	for _, name := range slices.Sorted(maps.Keys(queues)) {
		if resvs[name] {
			continue
		}
		q := queues[name]
		l := model.ResourceLimits{Partition: name, State: "up", Default: name == server.DefaultQueue}
		switch {
		case q.Enabled != "True":
			l.State = "disabled"
		case q.Started != "True":
			l.State = "stopped"
		}
		limit := func(resource string) pbsValue {
			if v, ok := q.Max[resource]; ok {
				return v
			}
			return server.Max[resource]
		}
		l.MaxTime, _ = parsePbsWalltime(string(limit("walltime")))
		l.MaxNodes = limit("nodect").count()
		if q.Type != "Route" {
			l.NodeTypes = pbsNodeTypes(nodes, servesPbsQueue(name, q, nodes))
		}
		for _, t := range l.NodeTypes {
			l.Nodes += t.Nodes
			l.MaxCpusPerNode = max(l.MaxCpusPerNode, t.Cpus)
			l.MaxMemMBPerNode = max(l.MaxMemMBPerNode, t.MemMB)
			for _, g := range t.Gpus {
				l.MaxGpus += g.PerNode
			}
		}
		limits = append(limits, l)
	}
	return limits
}

// The low byte of a PBS server error is the exit status of qstat.
const (
	pbsExitUnknownJob  = 153 // PBSE_UNKJOBID: the server has no record of the job
	pbsExitFinishedJob = 35  // PBSE_HISTJOBID: the job has ended, and only qstat -x shows it
)

// States asks qstat for the state of each job.
//   - A job the server does not know is JobNotFound.
//   - An ended job is read from the job history.
//   - Any other failure is an error, since it says nothing about the job.
func (p *pbsClient) States(ctx context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	if p.qstatBin == "" {
		return nil, model.NewClusterError("PBS", "job status", fmt.Errorf("qstat not found"))
	}
	return command.StatesEach(ids, func(id string) (model.JobState, error) {
		out, err := command.Run(ctx, "PBS", "job-status", p.qstatBin, "-f", id)
		if pbsSaid(err, out, pbsExitFinishedJob, "Job has finished") {
			out, err = command.Run(ctx, "PBS", "job-history", p.qstatBin, "-x", "-f", id)
		}
		if pbsSaid(err, out, pbsExitUnknownJob, "Unknown Job Id") {
			return model.JobNotFound, nil
		}
		if err != nil {
			return model.JobUnknown, model.NewClusterError("PBS", "job status", command.WithOutput(err, out))
		}
		return pbsJobState(string(out)), nil
	})
}

// pbsSaid reports whether a PBS command failed with this exit status and these words.
func pbsSaid(err error, out []byte, status int, words string) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == status && strings.Contains(string(out), words)
}

// pbsSubstateDeleted is the substate of a job that ended because a user deleted it.
const pbsSubstateDeleted = "91"

// pbsSubstateHeld is the substate of a held job. A job that waits for another is H too, with a substate of its own.
const pbsSubstateHeld = "20"

// pbsJobState reads job_state from qstat -f. A finished job succeeded when its Exit_status is 0.
//   - B is an array with a task that has started, and S a suspended job.
//   - A task of a held array is Q, and only its substate says held.
//   - F is a job that ended, and X a task that ended in an array that still runs.
//   - A job without an Exit_status never ran: it was deleted while it waited, or its dependency could not be met.
func pbsJobState(out string) model.JobState {
	fields := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " = "); ok {
			fields[key] = value
		}
	}
	switch fields["job_state"] {
	case "Q", "H", "W", "T":
		if fields["substate"] == pbsSubstateHeld {
			return model.JobHeld
		}
		return model.JobPending
	case "R", "E", "B":
		return model.JobRunning
	case "S":
		return model.JobSuspended
	case "C", "F", "X":
		switch {
		case fields["substate"] == pbsSubstateDeleted || fields["Exit_status"] == "":
			return model.JobCancelled
		case fields["Exit_status"] == "0":
			return model.JobSuccess
		}
		return model.JobFailed
	}
	return model.JobUnknown
}

// Cancel runs qdel for each job.
func (p *pbsClient) Cancel(ctx context.Context, ids []model.JobID) ([]model.CancelResult, error) {
	qdelBin := command.Sibling(p.qsubBin, "qdel")
	if qdelBin == "" {
		return nil, model.NewClusterError("PBS", "cancel jobs", fmt.Errorf("qdel not found"))
	}
	return command.CancelEach(ctx, "PBS", qdelBin, ids)
}
