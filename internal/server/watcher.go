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

// stoppedPollInterval is the minimum time between scheduler queries for a helper whose job a signal stopped.
const stoppedPollInterval = 10 * time.Second

// requeueSettle is how long after a start the scheduler may still report the job as waiting, from a record it has not refreshed.
const requeueSettle = 30 * time.Second

// endedRecheck is how often the ended helpers are checked for a job that started again.
const endedRecheck = 30 * time.Second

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

	lastStart *time.Time        // the start of the run before, for a job that waits to run again
	startSeen time.Time         // when this server read the start or ready event, zero when it did not
	stopped   *helper.DoneState // how a run that a signal stopped ended, until the scheduler says whether the job runs again
}

// infoOf is what the watcher holds of a run.
func infoOf(r *helper.HelperRun) helperInfo {
	return helperInfo{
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
		lastStart: r.LastStart,
	}
}

// change applies fn to the record of a helper and to what the watcher holds of it.
// node is the address a tunnel dials, "" to keep it. The caller holds mu.
func (w *watcher) change(id, node string, fn func(*helper.HelperRun)) {
	if inf, ok := w.info[id]; ok {
		run := helper.HelperRun{Status: inf.status, StartedAt: inf.startedAt, WalltimeSecs: int64(inf.walltime / time.Second), Port: inf.port, LastStart: inf.lastStart}
		fn(&run)
		inf.status, inf.startedAt, inf.walltime, inf.port, inf.lastStart = run.Status, run.StartedAt, run.Walltime(), run.Port, run.LastStart
		if node != "" {
			inf.node = node
		}
		w.info[id] = inf
	}
	_ = helper.UpdateHistoryRun(id, fn)
	invalidateHistoryCache()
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
	endedChecked    time.Time             // when the ended helpers were last checked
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
			w.catchUp(r)
		}
	}
}

// catchUp takes up an active helper, with what it wrote before this server read it. The caller holds mu.
//   - The first tick reads on from here, so messages already in the file are not published again.
//   - The done event of a job that waits to run again is of the run before, so it does not count.
func (w *watcher) catchUp(r *helper.HelperRun) {
	past := helper.PollOnce(r.ID, 0)
	w.offsets[r.ID] = past.NewOffset
	helper.RecordStartReady(r)
	invalidateHistoryCache()
	w.info[r.ID] = infoOf(r)
	if past.Done != nil && r.LastStart == nil {
		w.runEnded(r.ID, past.Done)
	}
}

// reopenEnded takes up again the ended helpers whose job has started since.
func (w *watcher) reopenEnded() {
	if time.Since(w.endedChecked) < endedRecheck {
		return
	}
	w.endedChecked = time.Now()
	runs, err := helper.LoadHistory()
	if err != nil {
		return
	}
	for _, r := range runs {
		w.mu.Lock()
		if _, ended := w.done[r.ID]; ended && helper.Reopen(r) {
			logging.FromContext(w.s.ctx).Debug("server: the job runs again", "id", r.ID)
			delete(w.done, r.ID)
			w.s.proxies.Restart(r.ID)
			w.catchUp(r)
			notifyJobsChanged()
		}
		w.mu.Unlock()
	}
}

// runEnded handles the done event of a run. The caller holds mu.
//   - A job that a signal stopped may run again. Its tunnel closes and the scheduler is asked.
//   - Any other run is closed, and so is one whose job this host cannot ask about.
func (w *watcher) runEnded(id string, d *helper.DoneState) {
	inf := w.info[id]
	if !d.Stopped || inf.jobID == "" || scheduler.JobScheduler(inf.runner) == nil {
		w.closeDone(id, d.ExitCode, d.Ts)
		return
	}
	inf.stopped = d
	w.info[id] = inf
	w.s.proxies.Close(id)
	w.requestSchedulerStatus(id, true)
}

// reconcileOnStart does a one-time check for all non-terminal jobs at server startup.
// It catches jobs that died during a server outage. The scheduler is queried once per job while it may still have a record.
// Without an answer to ask for, a run past its walltime is closed.
func (w *watcher) reconcileOnStart(ctx context.Context) {
	w.mu.Lock()
	infos := maps.Clone(w.info)
	w.mu.Unlock()

	for id, inf := range infos {
		sched := scheduler.JobScheduler(inf.runner)
		if inf.jobID == "" || sched == nil {
			if !w.walltimeExpired(inf) {
				continue
			}
			logging.FromContext(w.s.ctx).Debug("server: startup reconcile — walltime expired", "id", id)
			w.mu.Lock()
			w.closeLost(id, inf.startedAt.Add(inf.walltime))
			w.mu.Unlock()
			continue
		}

		asked := time.Now()
		qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		state, err := model.StateOf(qCtx, sched, inf.jobID)
		cancel()
		w.mu.Lock()
		w.applySchedResult(schedResult{id: id, asked: asked, state: state, err: err})
		w.mu.Unlock()
	}
}

// closeLost closes a helper found to have ended at endedAt, unless it is closed already. The caller holds mu.
//   - A done event of its last run decides the exit code and the time.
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
	if w.info[id].lastStart != nil {
		return false // its events are those of the run before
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
	w.reopenEnded()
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
		w.info[id] = infoOf(run)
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
		w.runEnded(id, r.Done)
		return
	}
	if w.info[id].stopped != nil {
		w.requestSchedulerStatus(id, false)
		return
	}

	// Walltime elapsed: the scheduler says whether the job ended or waits to run again. With none to ask, it ended.
	if inf, ok := w.info[id]; ok && w.walltimeExpired(inf) {
		if inf.jobID != "" && scheduler.JobScheduler(inf.runner) != nil {
			w.requestSchedulerStatus(id, false)
			return
		}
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
	w.change(id, rs.Node, func(run *helper.HelperRun) { run.ApplyReady(rs) })
	w.startWasSeen(id)
}

// endOf is start plus walltime, or zero when the walltime is unknown.
func endOf(start time.Time, walltime time.Duration) time.Time {
	if walltime <= 0 {
		return time.Time{}
	}
	return start.Add(walltime)
}

// startWasSeen notes that this server read an event of the job's current run. The caller holds mu.
func (w *watcher) startWasSeen(id string) {
	if inf, ok := w.info[id]; ok {
		inf.startSeen, inf.stopped = time.Now(), nil
		w.info[id] = inf
	}
}

// applyStart records the node a helper's job started on and moves the run to starting. The tunnel to the run before it closes.
func (w *watcher) applyStart(id string, st *helper.StartState) {
	w.s.proxies.Close(id)
	w.change(id, "", func(run *helper.HelperRun) { run.ApplyStart(st) })
	if w.info[id].lastStart == nil {
		w.startWasSeen(id)
	}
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
	asked time.Time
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
	if inf.stopped != nil {
		interval = stoppedPollInterval
	} else if w.walltimeExpired(inf) {
		interval = schedPollInterval
	}

	if last, ok := w.lastSchedPoll[id]; ok && !force && time.Since(last) < interval {
		return false
	}
	sched := scheduler.JobScheduler(inf.runner)
	if sched == nil {
		return false
	}
	asked := time.Now()
	w.lastSchedPoll[id] = asked
	w.schedInflight[id] = struct{}{}
	jobID := inf.jobID
	go func() {
		ctx, cancel := context.WithTimeout(w.s.ctx, 30*time.Second)
		defer cancel()
		state, err := model.StateOf(ctx, sched, jobID)
		select {
		case w.schedResults <- schedResult{id: id, asked: asked, state: state, err: err}:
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
	case r.state.Started():
		if inf.status == "pending" {
			now := time.Now()
			w.change(r.id, "", func(run *helper.HelperRun) { run.ApplyRunning(now) })
		}
	case r.state.Waiting():
		if inf.status == "pending" || inf.stopped == nil && r.asked.Before(inf.startSeen.Add(requeueSettle)) || r.asked.Before(inf.startSeen) {
			return
		}
		logging.FromContext(w.s.ctx).Debug("server: the job is in the queue again", "id", r.id, "jobID", inf.jobID)
		inf.stopped = nil
		w.info[r.id] = inf
		now := time.Now()
		w.change(r.id, "", func(run *helper.HelperRun) { run.ApplyRequeue(now) })
		w.s.proxies.Close(r.id)
	case r.state.Gone():
		ended := time.Now()
		if w.walltimeExpired(inf) {
			ended = inf.startedAt.Add(inf.walltime)
		}
		w.closeLost(r.id, ended)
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
		if r.Status != "running" {
			continue
		}
		if done, _ := helper.ReadDoneEvent(r.ID); done != nil {
			continue // its app is gone, and the scheduler has not said what the job does next
		}
		rs, err := helper.ReadReadyEvent(r.ID)
		if err != nil || rs == nil || rs.Port == 0 {
			continue
		}
		w.s.proxies.Open(r.ID, r.Name, r.URLMode, rs.Node, rs.Port, r.Connect, r.JobID, r.EstimatedEnd())
		logging.FromContext(w.s.ctx).Debug("server: restored tunnel", "id", r.ID, "node", rs.Node, "port", rs.Port)
	}
}
