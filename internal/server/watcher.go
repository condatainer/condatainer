package server

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// autoDoneBuffer is added to the estimated end before synthesizing a done file.
// Covers the SIGTERM→SIGKILL grace period (~30s) and NFS write latency.
const autoDoneBuffer = 3 * time.Minute

// watchInterval is how often the watcher reads every active helper's events file.
const watchInterval = time.Second

// schedPollInterval is the minimum time between scheduler queries for pending helpers.
const schedPollInterval = 30 * time.Second

// runningSchedPollInterval is the minimum time between scheduler queries for helpers whose job has started.
// Used as a backstop for SIGKILL/OOM-kill/node-crash; normal exits are caught via the done-event trap.
const runningSchedPollInterval = 5 * time.Minute

// unrecordedRecheck is how long a state directory with no history entry is left alone before
// the history is read for it again.
//   - A directory younger than this is read on every tick, because its entry follows within moments.
//   - An older one is left by a pruned run and never gets an entry.
const unrecordedRecheck = time.Minute

// tunnelReopenInterval is the minimum time between tunnel reopen attempts for a helper
// whose SSH connection has dropped. Open() dials in a background goroutine so this
// just prevents hammering the SSH server on persistent auth failures.
const tunnelReopenInterval = 30 * time.Second

// tunnelReopenMax caps the backoff between reopen attempts.
const tunnelReopenMax = 5 * time.Minute

// reopenInterval is the wait before the next reopen attempt after failures
// consecutive failed dials: tunnelReopenInterval for the first two, then
// doubling up to tunnelReopenMax.
func reopenInterval(failures int) time.Duration {
	d := tunnelReopenInterval
	for i := 1; i < failures && d < tunnelReopenMax; i++ {
		d *= 2
	}
	return min(d, tunnelReopenMax)
}

// helperInfo caches scheduler job ID, status, timing, and service address for an active helper.
// Avoids re-reading history.jsonl on every tick.
type helperInfo struct {
	jobID     string
	runner    string // the scheduler type of the job
	headless  bool   // a local process, not a scheduler job
	name      string // helper script name (e.g. "code-server")
	status    string
	startedAt time.Time
	walltime  time.Duration
	port      int    // service port; 0 = URL-only (no tunnel needed)
	node      string // compute node hostname
	connect   string // helper.connect recorded at submission
	urlMode   string // helper.URLMode* recorded at submission
}

// watcher polls NFS helper state directories every watchInterval.
// It opens SSH tunnels when ready files appear and closes them when done files appear.
// When a helper's walltime expires and no done file appears (e.g. SIGKILL), the watcher
// synthesizes one so history and tunnels are cleaned up automatically.
//   - A stop from the dashboard runs beside the loop, so mu guards every map but lastMsg.
//   - mu is held for one helper at a time, and never during a scheduler query.
type watcher struct {
	s               *srv
	mu              sync.Mutex
	offsets         map[string]int64      // per-helper message file byte offset
	done            map[string]struct{}   // IDs that have reached a terminal state
	unrecorded      map[string]time.Time  // state directories with no history entry: when each was last looked up
	lastSchedPoll   map[string]time.Time  // last scheduler query time per helper
	schedCheckedAt  map[string]time.Time  // when the last scheduler answer was applied per helper
	schedInflight   map[string]struct{}   // helpers with a scheduler query running
	schedResults    chan schedResult      // answers from the query goroutines, applied on the next tick
	lastOpenAttempt map[string]time.Time  // last proxies.Open() attempt time per helper
	info            map[string]helperInfo // cached status+timing for active helpers
	lastMsg         sync.Map              // string → string; last log message per helper (read by HTTP handlers)
}

func newWatcher(s *srv) *watcher {
	return &watcher{
		s:               s,
		offsets:         make(map[string]int64),
		done:            make(map[string]struct{}),
		unrecorded:      make(map[string]time.Time),
		lastSchedPoll:   make(map[string]time.Time),
		schedCheckedAt:  make(map[string]time.Time),
		schedInflight:   make(map[string]struct{}),
		schedResults:    make(chan schedResult, 64),
		lastOpenAttempt: make(map[string]time.Time),
		info:            make(map[string]helperInfo),
	}
}

// LastMsg returns the cached last log message for a helper, or "".
// Safe to call from HTTP handler goroutines.
func (w *watcher) LastMsg(id string) string {
	if v, ok := w.lastMsg.Load(id); ok {
		return v.(string)
	}
	return ""
}

// prePopulateDone seeds the done-map and info-cache from history on startup.
//   - Completed helpers go into the done-map so they are skipped on every tick.
//   - Active helpers go into the info cache so history.jsonl is never re-read in the hot path.
//   - What an active helper wrote while no server ran is applied: its start, its ready and its done event.
func (w *watcher) prePopulateDone() {
	w.mu.Lock()
	defer w.mu.Unlock()
	runs, err := helper.LoadHistory()
	if err != nil {
		return
	}
	for _, r := range runs {
		if r.Status == "done" || r.Status == "failed" || r.Status == "cancelled" {
			w.done[r.ID] = struct{}{}
		} else {
			w.info[r.ID] = helperInfo{
				jobID:     r.JobID,
				runner:    r.Runner,
				headless:  r.Headless(),
				name:      r.Name,
				status:    r.Status,
				startedAt: r.StartedAt,
				walltime:  r.Walltime(),
				port:      r.Port,
				node:      connectNode(r.ID, r.Node),
				connect:   r.Connect,
				urlMode:   r.URLMode,
			}
			// The first tick reads on from here, so messages already in the file are not published again.
			past := helper.PollOnce(r.ID, 0)
			w.offsets[r.ID] = past.NewOffset
			if past.Start != nil && (r.Node == "" || r.Status == "pending") {
				w.applyStart(r.ID, past.Start)
			}
			if past.Ready != nil && r.Status != "running" {
				w.applyReady(r.ID, past.Ready)
			}
			if past.Done != nil {
				w.closeDone(r.ID, past.Done.ExitCode, past.Done.Ts)
			}
		}
	}
}

// reconcileOnStart does a one-time check for all non-terminal jobs at server startup.
// It catches jobs that died during a server outage: walltime-elapsed is checked first
// (free), then the scheduler is queried once per job while it may still have a record.
func (w *watcher) reconcileOnStart(ctx context.Context) {
	w.mu.Lock()
	infos := maps.Clone(w.info)
	w.mu.Unlock()

	for id, inf := range infos {
		if w.walltimeExpired(inf) {
			logging.FromContext(w.s.ctx).Debug("server: startup reconcile — walltime expired", "id", id)
			w.mu.Lock()
			w.closeLost(id, inf.startedAt.Add(inf.walltime))
			w.mu.Unlock()
			continue
		}

		if inf.jobID == "" {
			continue
		}
		sched := scheduler.JobScheduler(inf.runner)
		if sched == nil {
			continue
		}
		qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		state, err := model.StateOf(qCtx, sched, inf.jobID)
		cancel()
		if err != nil {
			continue // scheduler unavailable — conservative, don't mark done
		}
		if state.Gone() {
			logging.FromContext(w.s.ctx).Debug("server: startup reconcile — scheduler says done", "id", id, "jobID", inf.jobID)
			w.mu.Lock()
			w.closeLost(id, time.Now())
			w.mu.Unlock()
		}
	}
}

// closeLost closes a helper found to have ended at endedAt, unless it is closed already. The caller holds mu.
//   - A done event it wrote itself decides the exit code and the time.
//   - Without one, a run that history already marks as finished, such as one stopped on the command line, keeps that end.
//   - Any other gets the exit code helper.LostExitCode gives, and a done event is written on its behalf.
func (w *watcher) closeLost(id string, endedAt time.Time) {
	if w.closeEnded(id) {
		return
	}
	if run := helper.HistoryEntryForID(id); run != nil && !isActiveRunStatus(run.Status) {
		w.forget(id)
		return
	}
	inf := w.info[id]
	exitCode := helper.LostExitCode(inf.status, endOf(inf.startedAt, inf.walltime), endedAt)
	w.synthesizeDone(id, exitCode)
	w.closeDone(id, exitCode, endedAt)
}

// closeEnded closes a helper that wrote a done event, by that event, and reports whether the helper is closed. The caller holds mu.
func (w *watcher) closeEnded(id string) bool {
	if _, done := w.done[id]; done {
		return true
	}
	own, _ := helper.ReadDoneEvent(id)
	if own != nil {
		w.closeDone(id, own.ExitCode, own.Ts)
	}
	return own != nil
}

// stopped closes a helper that the dashboard stopped, unless it ended by itself first. It is safe to call from an HTTP handler.
func (w *watcher) stopped(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closeEnded(id) {
		return
	}
	w.closeDone(id, 130, time.Now()) // the exit code the wrapper records for a stop
}

// walltimeExpired reports whether the helper's known walltime has elapsed (plus autoDoneBuffer). It never has for a job still in the queue.
func (w *watcher) walltimeExpired(inf helperInfo) bool {
	return inf.status != "pending" && inf.walltime > 0 && !inf.startedAt.IsZero() &&
		time.Now().After(inf.startedAt.Add(inf.walltime).Add(autoDoneBuffer))
}

// run is the main watcher loop. Blocks until ctx is cancelled.
func (w *watcher) run(ctx context.Context) {
	w.prePopulateDone()
	w.reconcileOnStart(ctx)
	w.restoreExisting()

	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.tick()
		}
	}
}

// tick scans all known helper state directories.
func (w *watcher) tick() {
	w.mu.Lock()
	w.applySchedResults()
	w.mu.Unlock()
	baseDir := filepath.Join(config.GetUserStateDir(), "helper")
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		w.mu.Lock()
		w.pollHelper(e.Name())
		w.mu.Unlock()
	}
}

// newStateDir reports whether the state directory of id was made less than unrecordedRecheck ago.
func newStateDir(id string) bool {
	info, err := os.Stat(helper.StateDir(id))
	return err == nil && time.Since(info.ModTime()) < unrecordedRecheck
}

// pollHelper reads what is new of one helper and applies it. The caller holds mu.
func (w *watcher) pollHelper(id string) {
	if _, isDone := w.done[id]; isDone {
		return
	}
	// Seed info cache on first encounter (helpers submitted after server start).
	if _, known := w.info[id]; !known {
		if last, seen := w.unrecorded[id]; seen && time.Since(last) < unrecordedRecheck {
			return
		}
		run := helper.HistoryEntryForID(id)
		if run == nil {
			if !newStateDir(id) {
				w.unrecorded[id] = time.Now()
			}
			return
		}
		delete(w.unrecorded, id)
		w.info[id] = helperInfo{
			jobID:     run.JobID,
			runner:    run.Runner,
			headless:  run.Headless(),
			name:      run.Name,
			status:    run.Status,
			startedAt: run.StartedAt,
			walltime:  run.Walltime(),
			port:      run.Port,
			node:      connectNode(id, run.Node),
			connect:   run.Connect,
			urlMode:   run.URLMode,
		}
		notifyJobsChanged() // a run another process recorded
	}

	r := helper.PollOnce(id, w.offsets[id])
	w.offsets[id] = r.NewOffset

	for _, m := range r.NewMessages {
		w.s.brokers.publish(id, m)
		w.lastMsg.Store(id, m.Text)
	}
	if len(r.NewMessages) > 0 {
		notifyJobsChanged() // the job card shows the last message
	}

	// Before done, so a job that ends within one window still records its node.
	if r.Start != nil {
		w.applyStart(id, r.Start)
	}

	if r.Done != nil {
		w.closeDone(id, r.Done.ExitCode, r.Done.Ts)
		return
	}

	// Walltime-elapsed: synthesize done without querying the scheduler.
	if inf, ok := w.info[id]; ok && w.walltimeExpired(inf) {
		logging.FromContext(w.s.ctx).Debug("server: helper walltime expired, synthesizing done", "id", id)
		w.closeLost(id, inf.startedAt.Add(inf.walltime))
		return
	}

	// Headless crash detection: the wrapper's lock was released without a done
	// event, so it was killed; synthesize done rather than wait for walltime.
	if inf, ok := w.info[id]; ok && inf.headless {
		if live, _ := helper.HeadlessLiveness(id); live == helper.LivenessGone {
			logging.FromContext(w.s.ctx).Debug("server: headless lock released, synthesizing done", "id", id)
			w.closeLost(id, time.Now())
			return
		}
	}

	w.requestSchedulerStatus(id, false)

	// Reopen tunnel if it dropped (SSH disconnect or initial dial failure).
	// Open() is called in a goroutine so the watcher is not blocked by the SSH dial.
	// Backs off with consecutive failures (reopenInterval) so a persistently
	// failing tunnel is not hammered. After a failed dial the job is usually
	// gone, so the scheduler's answer is awaited before dialling once more.
	if inf, ok := w.info[id]; ok && inf.status == "running" && inf.port > 0 && w.s.proxies.Get(id) == nil {
		if last, seen := w.lastOpenAttempt[id]; !seen || time.Since(last) >= reopenInterval(w.s.proxies.Failures(id)) {
			if w.s.proxies.LastError(id) != "" && !w.schedCheckedAt[id].After(w.lastOpenAttempt[id]) &&
				w.requestSchedulerStatus(id, true) {
				return
			}
			w.lastOpenAttempt[id] = time.Now()
			go w.s.proxies.Open(id, inf.name, inf.urlMode, inf.node, inf.port, inf.connect, inf.jobID, endOf(inf.startedAt, inf.walltime))
		}
	}

	if r.Ready != nil {
		w.applyReady(id, r.Ready)
		if inf, ok := w.info[id]; ok && inf.port > 0 && w.s.proxies.Get(id) == nil {
			go w.s.proxies.Open(id, inf.name, inf.urlMode, inf.node, inf.port, inf.connect, inf.jobID, endOf(inf.startedAt, inf.walltime))
		}
	}
}

// applyReady records the service of a helper that is ready: its address and its walltime. Its start time is the start event's, when one was seen.
func (w *watcher) applyReady(id string, rs *helper.ReadyState) {
	if inf, ok := w.info[id]; ok {
		if inf.status == "pending" {
			inf.startedAt = rs.Timestamp
		}
		inf.status = "running"
		inf.walltime = time.Duration(rs.WalltimeSec) * time.Second
		inf.port = rs.Port
		inf.node = rs.Node
		w.info[id] = inf
	}
	_ = helper.UpdateHistoryRun(id, func(run *helper.HelperRun) { run.ApplyReady(rs) })
	invalidateHistoryCache()
}

// endOf is start plus walltime, or zero when the walltime is unknown.
func endOf(start time.Time, walltime time.Duration) time.Time {
	if walltime <= 0 {
		return time.Time{}
	}
	return start.Add(walltime)
}

// applyStart records the node a helper's job started on and moves a pending run to starting.
func (w *watcher) applyStart(id string, st *helper.StartState) {
	if inf, ok := w.info[id]; ok && (inf.status == "pending" || inf.status == "starting") {
		inf.status = "starting"
		if !st.Timestamp.IsZero() {
			inf.startedAt = st.Timestamp
		}
		w.info[id] = inf
	}
	_ = helper.UpdateHistoryRun(id, func(run *helper.HelperRun) { run.ApplyStart(st) })
	invalidateHistoryCache()
}

// connectNode is the address a tunnel dials: the node of the ready event, else the recorded node.
// The recorded node is the scheduler's name and need not resolve from here.
func connectNode(id, recorded string) string {
	if rs, _ := helper.ReadReadyEvent(id); rs != nil && rs.Node != "" {
		return rs.Node
	}
	return recorded
}

// schedResult is the scheduler's answer about one helper's job.
type schedResult struct {
	id    string
	state model.JobState
	err   error
}

// requestSchedulerStatus starts a scheduler query for the helper's job in the background
// and reports whether one is running for it.
//   - It starts none while one is running, or inside the poll interval unless force is set.
//   - It starts none for a helper with no job, or when this host has no scheduler of its job's type.
//   - The answer arrives through schedResults and is applied by the next tick, so a slow
//     scheduler never delays the watcher's other work.
func (w *watcher) requestSchedulerStatus(id string, force bool) bool {
	inf, ok := w.info[id]
	if !ok || inf.jobID == "" {
		return false
	}
	if _, running := w.schedInflight[id]; running {
		return true
	}

	var interval time.Duration
	switch inf.status {
	case "pending":
		interval = schedPollInterval
	case "starting", "running":
		interval = runningSchedPollInterval
	default:
		return false
	}

	if last, ok := w.lastSchedPoll[id]; ok && !force && time.Since(last) < interval {
		return false
	}
	sched := scheduler.JobScheduler(inf.runner)
	if sched == nil {
		return false
	}
	w.lastSchedPoll[id] = time.Now()
	w.schedInflight[id] = struct{}{}
	jobID := inf.jobID
	go func() {
		ctx, cancel := context.WithTimeout(w.s.ctx, 30*time.Second)
		defer cancel()
		state, err := model.StateOf(ctx, sched, jobID)
		select {
		case w.schedResults <- schedResult{id: id, state: state, err: err}:
		case <-w.s.ctx.Done():
		}
	}()
	return true
}

// applySchedResults applies every scheduler answer that has arrived.
func (w *watcher) applySchedResults() {
	for {
		select {
		case r := <-w.schedResults:
			w.applySchedResult(r)
		default:
			return
		}
	}
}

func (w *watcher) applySchedResult(r schedResult) {
	delete(w.schedInflight, r.id)
	inf, ok := w.info[r.id]
	if !ok {
		return
	}
	w.schedCheckedAt[r.id] = time.Now()
	if r.err != nil {
		logging.FromContext(w.s.ctx).Debug("server: job state not read", "jobID", inf.jobID, "err", r.err)
		return
	}
	switch {
	case r.state == model.JobRunning:
		if inf.status == "pending" {
			// Its start event may not be readable here yet. The walltime counts from now until it is.
			st := &helper.StartState{Timestamp: time.Now()}
			inf.status, inf.startedAt = "starting", st.Timestamp
			w.info[r.id] = inf
			_ = helper.UpdateHistoryRun(r.id, func(run *helper.HelperRun) {
				if run.Status == "pending" {
					run.ApplyStart(st)
				}
			})
			invalidateHistoryCache()
		}
	case r.state.Gone():
		w.closeLost(r.id, time.Now())
	}
}

// closeDone closes the tunnel and marks history done/failed for the given helper. The caller holds mu.
// endedAt should be the time the job actually ended (done-event Ts, or StartedAt+Walltime
// for synthesised expiry) so the stored duration is accurate even after a server outage.
func (w *watcher) closeDone(id string, exitCode int, endedAt time.Time) {
	logging.FromContext(w.s.ctx).Debug("server: helper done", "id", id, "exit", exitCode)
	_ = helper.UpdateHistoryStatus(id, helper.EndStatus(exitCode), endedAt)
	w.forget(id)
}

// forget closes the tunnel of a helper that ended and drops what the watcher holds of it. The caller holds mu.
func (w *watcher) forget(id string) {
	if w.s.proxies.Get(id) != nil {
		logging.FromContext(w.s.ctx).Debug("server: closing the tunnel", "id", id)
	}
	w.s.proxies.End(id)
	invalidateHistoryCache()
	w.done[id] = struct{}{}
	delete(w.offsets, id)
	delete(w.lastSchedPoll, id)
	delete(w.schedCheckedAt, id)
	delete(w.schedInflight, id)
	delete(w.lastOpenAttempt, id)
	delete(w.info, id)
	w.lastMsg.Delete(id)
}

// synthesizeDone appends a done event with exitCode on behalf of a helper that ended without
// recording one itself (e.g. SIGKILL at walltime, node crash).
func (w *watcher) synthesizeDone(id string, exitCode int) {
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "done", ExitCode: &exitCode}); err != nil {
		logging.FromContext(w.s.ctx).Debug("server: synthesize done event failed", "id", id, "err", err)
	}
}

// restoreExisting opens tunnels for helpers that were already running before this server started.
func (w *watcher) restoreExisting() {
	runs, err := helper.RunningHelpers("")
	if err != nil {
		return
	}
	for _, r := range runs {
		rs, err := helper.ReadReadyEvent(r.ID)
		if err != nil || rs == nil || rs.Port == 0 {
			continue
		}
		w.s.proxies.Open(r.ID, r.Name, r.URLMode, rs.Node, rs.Port, r.Connect, r.JobID, r.EstimatedEnd())
		logging.FromContext(w.s.ctx).Debug("server: restored tunnel", "id", r.ID, "node", rs.Node, "port", rs.Port)
	}
}
