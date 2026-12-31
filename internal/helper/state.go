package helper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// How a helper's link reaches its app, fixed when the run is submitted.
const (
	URLModeSubdomain = helperscript.URLModeSubdomain // the app is served at the root of {id}.localhost
	URLModeStrip     = helperscript.URLModeStrip     // the app is served at /h/{id}/, and the proxy removes the prefix
	URLModeBase      = helperscript.URLModeBase      // the app is served at /h/{id}/, and the app is given the prefix
)

// PathURLMode reports whether mode serves a helper under /h/{id}/. A run with no mode is a subdomain run.
func PathURLMode(mode string) bool {
	return mode == URLModeStrip || mode == URLModeBase
}

// BasePath is the prefix a path-mode helper is served under.
func BasePath(id string) string {
	return "/h/" + id
}

// HelperRun records one execution of a helper (stored in JSONL history).
type HelperRun struct {
	ID           string            `json:"id"`            // "{name}-YYYYMMDD-HHMMSS"
	Name         string            `json:"name"`          // helper script name
	JobID        string            `json:"job_id"`        // scheduler job ID or ""
	Runner       string            `json:"runner"`        // "local", or the scheduler type ("SLURM", "PBS", "LSF", "HTCondor")
	Node         string            `json:"node"`          // node name from the "start" event, else from "ready"
	Port         int               `json:"port"`          // 0 = URL-only service (vscode-tunnel)
	CWD          string            `json:"cwd"`           // working directory
	WalltimeSecs int64             `json:"walltime_secs"` // from #TIME: / -t flag, in seconds
	CPU          int               `json:"cpu,omitempty"`
	Mem          string            `json:"mem,omitempty"`         // e.g. "32G", "1536M" — via units.FormatSizeInput
	GPU          string            `json:"gpu,omitempty"`         // e.g. "a100:1"
	Account      string            `json:"account,omitempty"`     // scheduler account; a headless run has none
	Partition    string            `json:"partition,omitempty"`   // scheduler partition; a headless run has none
	NoProject    bool              `json:"no_project,omitempty"`  // the run ignored the project (--no-project)
	EnvOverlay   string            `json:"env_overlay,omitempty"` // writable .img (-e)
	Overlays     []string          `json:"overlays,omitempty"`    // read-only .sqf (-o)
	Params       map[string]string `json:"params,omitempty"`      // resolved #PARAM: values
	Slots        map[string]string `json:"slots,omitempty"`       // #SLOT: name to the exact overlay it mounted
	URLPath      string            `json:"url_path"`              // appended to proxy URL (e.g. "?token=abc123")
	ExternalURL  string            `json:"external_url"`          // shown as-is, no proxy (e.g. vscode-tunnel URL)
	Connect      string            `json:"connect,omitempty"`     // helper.connect at submission: "auto"|"ssh"|"scheduler"|"direct"
	URLMode      string            `json:"url_mode,omitempty"`    // how the link reaches the app, fixed at submission: "subdomain"|"strip"|"base"; empty is "subdomain"
	StartedAt    time.Time         `json:"started_at"`            // when the job started; until then, when it was submitted
	EndedAt      *time.Time        `json:"ended_at,omitempty"`
	LastStart    *time.Time        `json:"last_start,omitempty"` // when the last run of a job that waits to run again started
	Status       string            `json:"status"`               // "pending"|"starting"|"running"|"done"|"failed"
	Usage        *UsageStats       `json:"usage,omitempty"`      // what the run used, from the "usage" event
}

// UsageStats is what a helper run used, measured by its own process.
type UsageStats struct {
	WallSecs  int64 `json:"wall_secs"`
	CPUSecs   int64 `json:"cpu_secs"`
	PeakMemMB int64 `json:"peak_mem_mb"`
}

// Headless reports whether the run is a local process rather than a scheduler
// job. Runs recorded without a runner are judged by having no job ID.
func (r *HelperRun) Headless() bool {
	if r.Runner != "" {
		return r.Runner == "local"
	}
	return r.JobID == ""
}

// AccessURL returns the absolute link a terminal prints.
//   - ExternalURL comes first.
//   - With no server on this node, a run the site's dashboard can open has the link of the site.
//   - A path run is http://localhost:{port}/h/{id}/{urlPath}. Any other run is http://{id}.localhost:{port}/{urlPath}.
func (r *HelperRun) AccessURL(serverPort int) string {
	if r.ExternalURL != "" {
		return r.ExternalURL
	}
	if r.Port <= 0 {
		return ""
	}
	urlPath := strings.TrimPrefix(r.URLPath, "/")
	if serverPort <= 0 {
		if !openedBySite(r.URLMode, r.Headless()) {
			return ""
		}
		return SiteURL() + BasePath(r.ID) + "/" + urlPath
	}
	if PathURLMode(r.URLMode) {
		return fmt.Sprintf("http://localhost:%d%s/%s", serverPort, BasePath(r.ID), urlPath)
	}
	return fmt.Sprintf("http://%s.localhost:%d/%s", r.ID, serverPort, urlPath)
}

// openedBySite reports whether the site's dashboard can open a run.
//   - It serves every helper under /h/{id}/, so a run with no path mode cannot be opened there.
//   - It runs on another host, so it does not see a run with no job.
func openedBySite(mode string, headless bool) bool {
	return SiteURL() != "" && PathURLMode(mode) && !headless
}

// NeedsServer reports whether only a server of the user's own can open the run.
func (r *HelperRun) NeedsServer() bool {
	return r.ExternalURL == "" && !openedBySite(r.URLMode, r.Headless())
}

// PageURL returns the link a dashboard page uses.
// A path run is the relative h/{id}/{urlPath}, so it holds on any host. Any other run is its absolute AccessURL.
func (r *HelperRun) PageURL(serverPort int) string {
	if r.ExternalURL == "" && PathURLMode(r.URLMode) && serverPort > 0 && r.Port > 0 {
		return "h/" + r.ID + "/" + strings.TrimPrefix(r.URLPath, "/")
	}
	return r.AccessURL(serverPort)
}

// Walltime is the run's walltime limit; zero when it is unknown.
func (r *HelperRun) Walltime() time.Duration {
	return time.Duration(r.WalltimeSecs) * time.Second
}

// EstimatedEnd is when the walltime runs out. It is zero for a run still in the queue, and when the walltime is unknown.
func (r *HelperRun) EstimatedEnd() time.Time {
	if r.WalltimeSecs == 0 || r.Status == "pending" || r.StartedAt.IsZero() {
		return time.Time{}
	}
	return r.StartedAt.Add(r.Walltime())
}

// StateEvent is one entry in the unified events JSONL file per helper run.
// Type is one of "msg", "start", "ready", "gate", "usage", or "done".
type StateEvent struct {
	Type string    `json:"type"`
	Ts   time.Time `json:"ts"`

	// "msg" fields
	Level string `json:"level,omitempty"` // "info"|"warn"|"error"
	Text  string `json:"text,omitempty"`

	// "start" fields are Node and JobID. "ready" fields are all of the below.
	Port        int    `json:"port,omitempty"`
	Node        string `json:"node,omitempty"`
	WalltimeSec int64  `json:"walltime_secs,omitempty"`
	JobID       string `json:"job_id,omitempty"`
	URLPath     string `json:"url_path,omitempty"`
	ExternalURL string `json:"external_url,omitempty"`
	GateToken   string `json:"gate_token,omitempty"` // the token _helper gate asks for on GatePort
	Socket      string `json:"socket,omitempty"`     // the Unix socket on Node of the app behind the gate

	// "gate" field, also in a "ready" event whose gate has its port open from the start
	GatePort int `json:"gate_port,omitempty"` // the port the gate listens on

	// "done" fields — pointer so exit_code:0 is preserved in JSON (not omitted by omitempty)
	ExitCode *int `json:"exit_code,omitempty"`
	Stopped  bool `json:"stopped,omitempty"` // a signal ended a scheduler's job, which may run again

	// "usage" field, written before "done"
	Usage *UsageStats `json:"usage,omitempty"`

	// End is the byte offset in the events file just after this event's line.
	// It is set by ReadEventsFrom and is not part of the file.
	End int64 `json:"-"`
}

// StartState is derived from a "start" StateEvent.
type StartState struct {
	Node      string    `json:"node"`
	JobID     string    `json:"job_id"`
	Timestamp time.Time `json:"ts"`
}

// ApplyStart records the node the job started on and moves the run to starting. Its walltime counts from the start event.
//   - A run that waits to run again ignores the start it had before.
//   - One that is running or ended starts again only for a start after that. For any other it takes the node alone.
func (r *HelperRun) ApplyStart(st *StartState) {
	if r.LastStart != nil && !st.Timestamp.After(*r.LastStart) {
		return
	}
	if !isActiveStatus(r.Status) || r.Status == "running" {
		since := r.StartedAt
		if r.EndedAt != nil {
			since = *r.EndedAt
		}
		if !st.Timestamp.After(since) {
			if st.Node != "" {
				r.Node = st.Node
			}
			return
		}
		r.clearService()
	}
	if st.Node != "" {
		r.Node = st.Node
	}
	r.LastStart = nil
	r.Status = "starting"
	if !st.Timestamp.IsZero() {
		r.StartedAt = st.Timestamp
	}
}

// clearService drops what the last run of the job offered and how it ended.
func (r *HelperRun) clearService() {
	r.Node, r.Port, r.URLPath, r.ExternalURL = "", 0, "", ""
	r.EndedAt, r.Usage = nil, nil
}

// ApplyRequeue moves a run whose job went back to the queue to pending, at now.
func (r *HelperRun) ApplyRequeue(now time.Time) {
	if r.LastStart == nil {
		started := r.StartedAt
		r.LastStart = &started
	}
	r.clearService()
	r.Status, r.StartedAt = "pending", now
}

// ApplyRunning moves a pending run to starting when the scheduler says its job runs, before its start event is readable.
// Its walltime counts from now until that event is read.
func (r *HelperRun) ApplyRunning(now time.Time) {
	if r.Status == "pending" {
		r.Status, r.StartedAt = "starting", now
	}
}

// ApplyReady records the service a ready run offers. The node of a "start" event stays: it is
// the scheduler's name, while the ready node is only the address a tunnel dials. Its time stays too,
// since the walltime counts from it. A run that ended stays as it is.
func (r *HelperRun) ApplyReady(rs *ReadyState) {
	if r.EndedAt != nil {
		return
	}
	if r.Status == "pending" {
		r.StartedAt = rs.Timestamp
	}
	r.Status, r.LastStart = "running", nil
	if r.Node == "" {
		r.Node = rs.Node
	}
	r.Port = rs.Port
	r.URLPath = rs.URLPath
	r.ExternalURL = rs.ExternalURL
	r.WalltimeSecs = rs.WalltimeSec
}

// ShortNode is a node name up to its first dot, for display. An IPv4 address stays whole.
func ShortNode(node string) string {
	head, _, dotted := strings.Cut(node, ".")
	if !dotted || strings.Trim(node, "0123456789.") == "" {
		return node
	}
	return head
}

// ReadyState is derived from a "ready" StateEvent; used by callers that need
// the ready information as a typed struct.
type ReadyState struct {
	Port        int       `json:"port"`
	Node        string    `json:"node"`
	Timestamp   time.Time `json:"ts"`
	WalltimeSec int64     `json:"walltime_secs"`
	JobID       string    `json:"job_id"`
	URLPath     string    `json:"url_path"`
	ExternalURL string    `json:"external_url"`
}

// DoneState is derived from a "done" StateEvent.
type DoneState struct {
	ExitCode int       `json:"exit_code"`
	Ts       time.Time `json:"ts"`
	Stopped  bool      `json:"stopped"` // the job may run again, which only the scheduler knows
}

// MessageLine is derived from a "msg" StateEvent.
// End is the offset just after its line in the events file.
type MessageLine struct {
	Level string    `json:"level"`
	Text  string    `json:"text"`
	Ts    time.Time `json:"ts"`
	End   int64     `json:"end"`
}

// StateDir returns the state directory for a helper run.
//   - Inside the run's own job, CNT_HELPER_STATE_DIR is used as given.
//   - Messages then land where the server watcher reads, even when path resolution differs in the container.
func StateDir(id string) string {
	if envID := os.Getenv("CNT_HELPER_ID"); envID != "" && envID == id {
		if envDir := os.Getenv("CNT_HELPER_STATE_DIR"); envDir != "" {
			return envDir
		}
	}
	return config.GetHelperStateDir(id)
}

// EventsFilePath returns the path to the events JSONL file for a helper run.
func EventsFilePath(id string) string {
	return filepath.Join(StateDir(id), "events")
}

// JobLogFilePath returns the path to the job output log.
func JobLogFilePath(id string) string {
	return filepath.Join(StateDir(id), "job.log")
}

// AppendEvent appends a StateEvent to the events file for the given helper ID.
//   - Sets Ts to now if zero.
//   - The state directory must already exist (created by newHelperID).
//   - The file is created 0600, since an event may hold a link's token or a password.
func AppendEvent(id string, ev StateEvent) error {
	if ev.Ts.IsZero() {
		ev.Ts = time.Now()
	}
	path := EventsFilePath(id)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, utils.PermPrivate)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	return err
}

// ReadEventsFrom reads the events file from byte offset and returns the events and
// the new offset. A missing file returns nil events and the offset unchanged.
//   - Each event carries the offset just after its line.
//   - A last line without a newline that does not parse is a write in progress. It is left for the next read.
func ReadEventsFrom(id string, offset int64) ([]StateEvent, int64, error) {
	path := EventsFilePath(id)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, offset, nil
		}
		return nil, offset, err
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, 0); err != nil {
			return nil, offset, err
		}
	}
	var events []StateEvent
	pos := offset
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var ev StateEvent
			bad := json.Unmarshal(bytes.TrimSpace(line), &ev) != nil
			if bad && line[len(line)-1] != '\n' {
				break
			}
			pos += int64(len(line))
			if !bad {
				ev.End = pos
				events = append(events, ev)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return events, pos, err
		}
	}
	return events, pos, nil
}

// readRun returns the events of the job's last run: all from its last "start" on, or every event when there is none.
func readRun(id string) ([]StateEvent, error) {
	events, _, err := ReadEventsFrom(id, 0)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "start" {
			return events[i:], err
		}
	}
	return events, err
}

// ReadReadyEvent returns the first "ready" event of the last run of the given helper, or nil if none yet.
func ReadReadyEvent(id string) (*ReadyState, error) {
	events, err := readRun(id)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if ev.Type == "ready" {
			return &ReadyState{
				Port:        ev.Port,
				Node:        ev.Node,
				Timestamp:   ev.Ts,
				WalltimeSec: ev.WalltimeSec,
				JobID:       ev.JobID,
				URLPath:     ev.URLPath,
				ExternalURL: ev.ExternalURL,
			}, nil
		}
	}
	return nil, nil
}

// ReadUsageEvent returns the "usage" event of the last run of the given helper, or nil if there is none.
func ReadUsageEvent(id string) (*UsageStats, error) {
	events, err := readRun(id)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if ev.Type == "usage" && ev.Usage != nil {
			return ev.Usage, nil
		}
	}
	return nil, nil
}

// ReadDoneEvent returns the first "done" event of the last run of the given helper, or nil if none yet.
func ReadDoneEvent(id string) (*DoneState, error) {
	events, err := readRun(id)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if ev.Type == "done" {
			return ev.done(), nil
		}
	}
	return nil, nil
}

// done is the state of a "done" event.
func (ev StateEvent) done() *DoneState {
	d := &DoneState{Ts: ev.Ts, Stopped: ev.Stopped}
	if ev.ExitCode != nil {
		d.ExitCode = *ev.ExitCode
	}
	return d
}

// ReadMessages reads "msg" events from the events file starting at byte offset.
// Returns message lines, the new offset, and any error.
func ReadMessages(id string, offset int64) ([]MessageLine, int64, error) {
	events, newOffset, err := ReadEventsFrom(id, offset)
	var msgs []MessageLine
	for _, ev := range events {
		if ev.Type == "msg" {
			msgs = append(msgs, MessageLine{Level: ev.Level, Text: ev.Text, Ts: ev.Ts, End: ev.End})
		}
	}
	return msgs, newOffset, err
}

// HistoryPath returns the JSONL history file path.
func HistoryPath() string {
	return config.GetHelperHistoryPath()
}

// AppendHistory appends a HelperRun record to the JSONL history file.
//   - It takes the history lock, since a record added to a file that is being rewritten would be lost.
//   - The file is created 0600 and never shared with the group, since a run records the parameters it was given, such as a password.
func AppendHistory(run *HelperRun) error {
	path := HistoryPath()
	if path == "" {
		return fmt.Errorf("cannot determine history path")
	}
	dir := filepath.Dir(path)
	if err := utils.MkdirAllShared(dir); err != nil {
		return err
	}
	data, err := json.Marshal(run)
	if err != nil {
		return err
	}
	return withHistoryLock(path, func() error {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, utils.PermPrivate)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(append(data, '\n'))
		return err
	})
}

// LoadHistory reads the JSONL history file and returns all records (oldest first).
func LoadHistory() ([]*HelperRun, error) {
	path := HistoryPath()
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var runs []*HelperRun
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var run HelperRun
		if err := json.Unmarshal(scanner.Bytes(), &run); err == nil {
			runs = append(runs, &run)
		}
	}
	return runs, scanner.Err()
}

// UpdateHistoryStatus rewrites the JSONL history, setting status and endedAt for the given ID.
// endedAt should reflect when the job actually ended (e.g. the done-event timestamp or
// StartedAt+Walltime for synthesised expiry), not merely when the server noticed.
// The run's "usage" event, when it wrote one, is copied into the record.
// Prunes old completed entries when helper.history_limit is above 0.
func UpdateHistoryStatus(id, status string, endedAt time.Time) error {
	used, _ := ReadUsageEvent(id)
	err := UpdateHistoryRun(id, func(r *HelperRun) {
		r.Status = status
		r.EndedAt = &endedAt
		r.LastStart = nil
		if used != nil {
			r.Usage = used
		}
	})
	if limit := HistoryLimit(); err == nil && limit > 0 {
		_ = pruneHistory(limit)
	}
	return err
}

// finishedAt is when a run ended, or when it started if no end time was recorded.
func finishedAt(r *HelperRun) time.Time {
	if r.EndedAt != nil {
		return *r.EndedAt
	}
	return r.StartedAt
}

// pruneHistory trims the history file so that at most limit completed entries
// are retained, and removes the state directories of the entries it drops.
//   - It drops the entries that ended first. A run with no end time counts as ended when it started.
//   - Active entries (pending/starting/running) are always kept.
//   - The entries that stay keep their order in the file.
func pruneHistory(limit int) error {
	path := HistoryPath()
	if path == "" {
		return nil
	}
	var dropped []string
	err := withHistoryLock(path, func() error {
		runs, err := LoadHistory()
		if err != nil {
			return err
		}
		var done []*HelperRun
		for _, r := range runs {
			if !isActiveStatus(r.Status) {
				done = append(done, r)
			}
		}
		if len(done) <= limit {
			return nil
		}
		sort.SliceStable(done, func(i, j int) bool { return finishedAt(done[i]).Before(finishedAt(done[j])) })
		drop := make(map[*HelperRun]bool, len(done)-limit)
		for _, r := range done[:len(done)-limit] {
			drop[r] = true
			dropped = append(dropped, r.ID)
		}
		kept := make([]*HelperRun, 0, len(runs)-len(drop))
		for _, r := range runs {
			if !drop[r] {
				kept = append(kept, r)
			}
		}
		return rewriteHistory(path, kept)
	})
	if err == nil {
		removeStateDirs(dropped)
	}
	return err
}

// withHistoryLock acquires an exclusive flock on path+".lock" for the duration of fn.
func withHistoryLock(path string, fn func() error) error {
	lf, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_WRONLY, utils.PermFile)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) //nolint:errcheck
	return fn()
}

// UpdateHistoryRun rewrites the JSONL history, applying fn to the record for id.
//   - If no record with that ID exists the call is a no-op.
//   - Uses an exclusive file lock to prevent concurrent writers from losing updates.
func UpdateHistoryRun(id string, fn func(*HelperRun)) error {
	path := HistoryPath()
	if path == "" {
		return fmt.Errorf("cannot determine history path")
	}
	return withHistoryLock(path, func() error {
		runs, err := LoadHistory()
		if err != nil {
			return err
		}
		updated := false
		for _, r := range runs {
			if r.ID == id {
				fn(r)
				updated = true
			}
		}
		if !updated {
			return nil
		}
		return rewriteHistory(path, runs)
	})
}

// DeleteHistoryEntry removes the entry with the given ID from the JSONL history file and deletes the associated state directory (events, job.log, etc.).
//   - It is a no-op if the ID is not found.
//   - Active (in-flight) entries are rejected so callers must stop/cancel the job before deleting its history record.
func DeleteHistoryEntry(id string) error {
	path := HistoryPath()
	if path == "" {
		return fmt.Errorf("cannot determine history path")
	}
	if err := withHistoryLock(path, func() error {
		runs, err := LoadHistory()
		if err != nil {
			return err
		}
		filtered := runs[:0]
		for _, r := range runs {
			if r.ID != id {
				filtered = append(filtered, r)
			}
		}
		if len(filtered) == len(runs) {
			return nil // ID not found — no-op
		}
		return rewriteHistory(path, filtered)
	}); err != nil {
		return err
	}
	// Remove the per-run state directory (events, job.log, …); best-effort.
	stateDir := config.GetHelperStateDir(id)
	if stateDir != "" {
		os.RemoveAll(stateDir) //nolint:errcheck
	}
	return nil
}

// DeleteFinishedHistory removes every finished (non-active) entry from the
// JSONL history file along with its state directory, and returns the number
// of entries removed. Active (pending/starting/running) entries are kept.
func DeleteFinishedHistory() (int, error) {
	return deleteHistoryMatching(func(r *HelperRun) bool { return !isActiveStatus(r.Status) })
}

// deleteHistoryMatching removes all history entries for which match returns
// true (single locked rewrite), then removes their state directories in
// parallel. Returns the number of entries removed.
func deleteHistoryMatching(match func(*HelperRun) bool) (int, error) {
	path := HistoryPath()
	if path == "" {
		return 0, fmt.Errorf("cannot determine history path")
	}
	var removed []string
	if err := withHistoryLock(path, func() error {
		runs, err := LoadHistory()
		if err != nil {
			return err
		}
		kept := runs[:0]
		for _, r := range runs {
			if match(r) {
				removed = append(removed, r.ID)
			} else {
				kept = append(kept, r)
			}
		}
		if len(removed) == 0 {
			return nil
		}
		return rewriteHistory(path, kept)
	}); err != nil {
		return 0, err
	}
	removeStateDirs(removed)
	return len(removed), nil
}

// removeStateDirs deletes the per-run state directories (events, job.log, …)
// for the given run IDs with a bounded pool of goroutines — unlinks on network
// filesystems are latency-bound, so parallelism cuts the wall time. Best-effort.
func removeStateDirs(ids []string) {
	const workers = 8
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, id := range ids {
		stateDir := config.GetHelperStateDir(id)
		if stateDir == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(dir string) {
			defer wg.Done()
			defer func() { <-sem }()
			os.RemoveAll(dir) //nolint:errcheck
		}(stateDir)
	}
	wg.Wait()
}

// rewriteHistory writes all runs back to the JSONL file atomically (tmp then rename).
//   - The temporary file is created 0600 under a fresh name, so the history is left 0600 whatever mode it had.
func rewriteHistory(path string, runs []*HelperRun) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".helper-history-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	for _, r := range runs {
		data, err := json.Marshal(r)
		if err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
		if _, err := f.Write(append(data, '\n')); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// isActiveStatus reports whether a status is in-flight (not yet finished).
func isActiveStatus(status string) bool {
	return status == "pending" || status == "starting" || status == "running"
}

// EndStatus is the status of a run that ended with exitCode: "done" for 0 and for a stop, else "failed".
//   - A stop is 130, which the wrapper records for one, or 143, an app ended by SIGTERM.
//   - Any other signal is a failure, such as 137 when the memory ran out. So is 255, a container that did not start.
func EndStatus(exitCode int) string {
	switch exitCode {
	case 0, 130, 143:
		return "done"
	}
	return "failed"
}

// exitKilled is the exit code of a process ended by SIGKILL.
const exitKilled = 137

// LostExitCode is the exit code of a run that ended at endedAt and recorded none.
//   - It is 0 for a run that never left the queue, and for one that ended when its time was up. end is that time, or zero when it is unknown.
//   - Any other was killed, such as by a memory limit or a node that crashed.
//   - A run found ended within lostSlack of its end counts as out of time, since the clocks of two nodes differ.
func LostExitCode(status string, end, endedAt time.Time) int {
	if status == "pending" || !end.IsZero() && endedAt.After(end.Add(-lostSlack)) {
		return 0
	}
	return exitKilled
}

const lostSlack = time.Minute

// RunningHelpers returns the runs with an active status that are still alive, and closes the record of one that ended.
//   - A run ended when it wrote a done event, when its walltime ran out, or when its headless lock is released.
//   - A job that a signal stopped, or whose walltime ran out, may be in the queue again, so JobOver decides.
//   - A queued run has no walltime yet. It ended only when the scheduler no longer has its job.
//   - A run that is recorded as ended and started again since is active again.
func RunningHelpers(name string) ([]*HelperRun, error) {
	runs, err := LoadHistory()
	if err != nil {
		return nil, err
	}
	var alive []*HelperRun
	for _, r := range runs {
		if name != "" && r.Name != name {
			continue
		}
		if !isActiveStatus(r.Status) && !Reopen(r) {
			continue
		}
		RecordStartReady(r)
		var done *DoneState
		if r.LastStart == nil { // else its events are those of the run before
			done, _ = ReadDoneEvent(r.ID)
		}
		if done != nil {
			if !done.Stopped || JobOver(context.Background(), r) {
				_ = UpdateHistoryStatus(r.ID, EndStatus(done.ExitCode), done.Ts)
				continue
			}
			alive = append(alive, r)
			continue
		}
		// Walltime elapsed: treat as done even without a done event (e.g. SIGKILL).
		if end := r.EstimatedEnd(); !end.IsZero() && time.Now().After(end) && JobOver(context.Background(), r) {
			_ = UpdateHistoryStatus(r.ID, "done", end)
			continue
		}
		if r.Status == "pending" && leftQueue(r) {
			_ = UpdateHistoryStatus(r.ID, "done", time.Now())
			continue
		}
		// Headless: a released lock with no done event means the wrapper was killed.
		if r.Headless() {
			if live, _ := HeadlessLiveness(r.ID); live == LivenessGone {
				now := time.Now()
				_ = UpdateHistoryStatus(r.ID, EndStatus(LostExitCode(r.Status, r.EstimatedEnd(), now)), now)
				continue
			}
		}
		alive = append(alive, r)
	}
	return alive, nil
}

// Reopen makes an ended run of a scheduler's job active again when the job has started since, and reports whether it did.
// The events are read only when something was written to them after the end.
func Reopen(r *HelperRun) bool {
	if r.Headless() || r.EndedAt == nil {
		return false
	}
	if info, err := os.Stat(EventsFilePath(r.ID)); err != nil || !info.ModTime().After(r.EndedAt.Add(reopenSlack)) {
		return false
	}
	st := PollOnce(r.ID, 0).Start
	if st == nil {
		return false
	}
	r.ApplyStart(st)
	if !isActiveStatus(r.Status) {
		return false
	}
	_ = UpdateHistoryRun(r.ID, func(run *HelperRun) { run.ApplyStart(st) })
	return true
}

// reopenSlack is longer than a run takes to write its done event after the time in it.
const reopenSlack = 5 * time.Second

// JobOver asks the scheduler whether the job of a run that seems to have ended will not run again.
//   - A run with no job, or whose scheduler this host does not have, is over.
//   - A job back in the queue makes the run pending again.
//   - A job still on a node is ending, and a scheduler that does not answer says nothing. The run stays as it is.
func JobOver(ctx context.Context, r *HelperRun) bool {
	sched := scheduler.JobScheduler(r.Runner)
	if r.Headless() || sched == nil || r.JobID == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	state, err := model.StateOf(ctx, sched, r.JobID)
	if err == nil && state.Waiting() {
		now := time.Now()
		r.ApplyRequeue(now)
		_ = UpdateHistoryRun(r.ID, func(run *HelperRun) { run.ApplyRequeue(now) })
	}
	return err == nil && state.Gone()
}

// leftQueue reports whether the scheduler no longer has the job of a queued run, such as one cancelled outside this program.
// The scheduler is asked only about a run submitted longer ago than its walltime.
func leftQueue(r *HelperRun) bool {
	sched := scheduler.JobScheduler(r.Runner)
	if sched == nil || r.JobID == "" || time.Since(r.StartedAt) < r.Walltime() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, err := model.StateOf(ctx, sched, r.JobID)
	return err == nil && state.Gone()
}
