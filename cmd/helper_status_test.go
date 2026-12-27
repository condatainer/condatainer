package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

// helperListEnv sets up a running server on port 4321 and two running helpers: one served by the
// dashboard, and one with an external link. It returns the token.
func helperListEnv(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "server.require_token", "true")
	tok, err := server.RotateToken()
	if err != nil {
		t.Fatal(err)
	}
	serverPID, _ := waitingServer(t)
	pid, _ := json.Marshal(config.ServerState{Host: "h", Port: 4321, PID: serverPID})
	pidFile := config.GetServerPidFilePath()
	if err := os.MkdirAll(config.GetUserStateDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, pid, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, r := range []*helper.HelperRun{
		{ID: "svc-20260101-000000", Name: "svc", CWD: "/data/proj", Runner: "SLURM", JobID: "1", Port: 9000, Status: "running", URLPath: "?token=jup", StartedAt: now, WalltimeSecs: 3600},
		{ID: "tunnel-20260101-000001", Name: "tunnel", Runner: "SLURM", JobID: "2", Status: "running", ExternalURL: "https://vscode.dev/tunnel/abc", StartedAt: now, WalltimeSecs: 3600},
	} {
		if err := helper.AppendHistory(r); err != nil {
			t.Fatal(err)
		}
	}
	return tok
}

// statusOutput is what `helper status` writes for name, at width columns.
func statusOutput(t *testing.T, name string, recent, width int) string {
	t.Helper()
	var out strings.Builder
	if err := writeHelperStatus(&out, name, recent, width); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestHelperStatusPrintsLinksWithTheToken(t *testing.T) {
	tok := helperListEnv(t)
	out := statusOutput(t, "", 0, 0)
	// stdout here is a pipe, not a terminal: the token is printed all the same.
	if want := "http://svc-20260101-000000.localhost:4321/?token=jup&cnt_token=" + tok; !strings.Contains(out, "  └─ "+want+"\n") {
		t.Errorf("no line with %q (on a line of its own):\n%s", want, out)
	}
	if !strings.Contains(out, "  └─ https://vscode.dev/tunnel/abc\n") {
		t.Errorf("the external link was changed:\n%s", out)
	}
}

// A server that was killed leaves its PID file, and its port gives no link.
func TestHelperStatusPrintsNoLinkOfADeadServer(t *testing.T) {
	helperListEnv(t)
	dead, _ := json.Marshal(config.ServerState{Host: "h", Port: 4321, PID: os.Getpid()})
	if err := os.WriteFile(config.GetServerPidFilePath(), dead, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := statusOutput(t, "", 0, 0); strings.Contains(out, "4321") {
		t.Errorf("a link of a server that does not run:\n%s", out)
	}
}

// A name that is not an installed helper and has never run is refused, and an installed one with no run is not.
func TestHelperStatusRefusesAHelperThatIsNotInstalled(t *testing.T) {
	helperListEnv(t)
	if err := checkStatusName("code"); err == nil || err.Error() != "helper code not found" {
		t.Errorf("err = %v, want helper code not found", err)
	}
	dir := config.GetHelperScriptSearchPaths()[0]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "code"), []byte("#!/bin/bash\n#TIME: 1h\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkStatusName("code"); err != nil {
		t.Errorf("an installed helper was refused: %v", err)
	}
	if got := statusOutput(t, "code", 5, 0); !strings.Contains(got, "No code helper running") {
		t.Errorf("an installed helper with no run should say none runs:\n%s", got)
	}
}

// A running helper is one line, then its directory, then its link, as a tree.
func TestHelperStatusPutsTheDirectoryAndLinkUnderTheRunningHelper(t *testing.T) {
	tok := helperListEnv(t)
	out := statusOutput(t, "", 0, 20)
	lines := strings.Split(out, "\n")
	if len(lines) < 4 || !strings.HasPrefix(lines[0], "svc-20260101-000000 ") || !strings.HasSuffix(lines[0], "[RUNNING] <1m ago") || strings.Contains(lines[0], "SLURM") || strings.Contains(lines[0], "/data/proj") ||
		lines[1] != "  ├─ /data/proj" ||
		lines[2] != "  └─ http://svc-20260101-000000.localhost:4321/?token=jup&cnt_token="+tok {
		t.Errorf("want the helper, its directory and its link, in that order:\n%s", out)
	}
}

func TestHelperStatusPrintsPlainLinksWithTheTokenOff(t *testing.T) {
	helperListEnv(t)
	settingstest.Override(t, "server.require_token", "false")
	out := statusOutput(t, "", 0, 0)
	if strings.Contains(out, "cnt_token") {
		t.Errorf("a link carries a token with the token off:\n%s", out)
	}
	if !strings.Contains(out, "http://svc-20260101-000000.localhost:4321/?token=jup\n") {
		t.Errorf("no plain link:\n%s", out)
	}
}

// addFinished records a run of svc that ended n hours ago.
func addFinished(t *testing.T, id, cwd, status string, hoursAgo int) {
	t.Helper()
	ended := time.Now().Add(-time.Duration(hoursAgo) * time.Hour)
	run := &helper.HelperRun{ID: id, Name: "svc", CWD: cwd, CPU: 4, Mem: "16G", WalltimeSecs: 3600, Status: status, StartedAt: ended.Add(-time.Hour), EndedAt: &ended}
	if err := helper.AppendHistory(run); err != nil {
		t.Fatal(err)
	}
}

// Recent runs are numbered newest first, two in one directory are two numbers, and -n sets how many show.
func TestHelperStatusNumbersRecentRuns(t *testing.T) {
	helperListEnv(t)
	addFinished(t, "svc-a", "/data/a", "done", 30)
	addFinished(t, "svc-b", "/data/a", "done", 20)
	addFinished(t, "svc-c", "/data/c", "failed", 10)

	out := statusOutput(t, "svc", 5, 0)
	i1, i2, i3 := strings.Index(out, "1  4c/16G"), strings.Index(out, "2  4c/16G"), strings.Index(out, "3  4c/16G")
	if i1 < 0 || i2 < i1 || i3 < i2 || strings.Count(out, "/data/a") != 2 {
		t.Errorf("want three numbered runs, newest first, two in /data/a:\n%s", out)
	}
	if !strings.Contains(out, "Running:\n  svc-20260101-000000 ") || !strings.Contains(out, "\n    ├─ ") || !strings.Contains(out, "Recent:\n") {
		t.Errorf("a named status has a Running and a Recent part:\n%s", out)
	}

	if got := statusOutput(t, "svc", 2, 0); strings.Contains(got, "3  4c") || !strings.Contains(got, "2  4c") {
		t.Errorf("-n 2 should show two runs:\n%s", got)
	}
	if got := statusOutput(t, "svc", 0, 0); strings.Contains(got, "Recent:") {
		t.Errorf("-n 0 should show only what runs:\n%s", got)
	}
	if got := statusOutput(t, "", 5, 0); strings.Contains(got, "Recent:") {
		t.Errorf("with no name there are no recent runs:\n%s", got)
	}
}

// The newest run, when it failed, has its log path under it.
func TestHelperStatusShowsTheLogOfAFailedNewestRun(t *testing.T) {
	helperListEnv(t)
	addFinished(t, "svc-a", "/data/a", "failed", 30)
	addFinished(t, "svc-b", "/data/b", "failed", 20)
	if err := os.MkdirAll(filepath.Dir(helper.JobLogFilePath("svc-b")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper.JobLogFilePath("svc-b"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := statusOutput(t, "svc", 5, 0)
	if strings.Count(out, "Log: ") != 1 || !strings.Contains(out, "Log: "+helper.JobLogFilePath("svc-b")) {
		t.Errorf("want one log line, for the newest run:\n%s", out)
	}
}

// A long directory is cut from the left on a terminal, and whole when no width is given.
func TestHelperStatusCutsALongDirectoryOnATerminal(t *testing.T) {
	helperListEnv(t)
	long := "/data/" + strings.Repeat("deep/", 12) + "project"
	addFinished(t, "svc-a", long, "done", 5)

	whole := statusOutput(t, "svc", 5, 0)
	if !strings.Contains(whole, long) {
		t.Errorf("width 0 should cut nothing:\n%s", whole)
	}
	cut := statusOutput(t, "svc", 5, 60)
	if strings.Contains(cut, long) || !strings.Contains(cut, "…/deep/") || !strings.Contains(cut, "/project") {
		t.Errorf("width 60 should cut the directory from the left:\n%s", cut)
	}
	for _, line := range strings.Split(cut, "\n") {
		if strings.HasPrefix(line, "  1 ") && len([]rune(line)) > 60 {
			t.Errorf("line is %d columns, want at most 60: %q", len([]rune(line)), line)
		}
	}
}

// A ready event that no watcher recorded shows its link.
func TestHelperStatusShowsTheLinkOfAReadyEventNoWatcherRecorded(t *testing.T) {
	helperListEnv(t)
	const id = "late-20260101-000002"
	run := &helper.HelperRun{ID: id, Name: "late", Runner: "SLURM", JobID: "3", Status: "starting", StartedAt: time.Now(), WalltimeSecs: 3600}
	if err := helper.AppendHistory(run); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(helper.StateDir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "ready", Node: "n1", Port: 9100, URLPath: "?token=x", WalltimeSec: 3600}); err != nil {
		t.Fatal(err)
	}
	out := statusOutput(t, "late", 0, 0)
	if !strings.Contains(out, "http://late-20260101-000002.localhost:4321/?token=x") || !strings.Contains(out, "[RUNNING]") {
		t.Errorf("the ready link was not shown:\n%s", out)
	}
	if got := helper.HistoryEntryForID(id); got == nil || got.Port != 9100 {
		t.Errorf("the ready event was not recorded: %+v", got)
	}
}

// In a project, the newest overlays used at this directory are written as the command that uses them.
func TestHelperStatusShowsTheProjectsNewestCombination(t *testing.T) {
	helperListEnv(t)
	dir := config.GetHelperScriptSearchPaths()[0]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/bash\n#TIME: 1h\n#SLOT: r default=r/4.4 choices=r/4.4,r/4.5 desc=R\n"
	if err := os.WriteFile(filepath.Join(dir, "svc"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	if err := helper.RecordUsed(root, "svc", ".", nil, []string{"igv/2.19.7"}, map[string]string{"r": "r/4.5"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	want := "Project (here):\n  condatainer helper run svc --slot r=r/4.5 -o igv/2.19.7\n"
	if out := statusOutput(t, "svc", 0, 0); !strings.Contains(out, want) {
		t.Errorf("want %q in:\n%s", want, out)
	}
	if out := statusOutput(t, "", 0, 0); strings.Contains(out, "Project") {
		t.Errorf("with no name there is no project line:\n%s", out)
	}
}

func TestCutLeft(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"/a/b/c", 10, "/a/b/c"},
		{"/a/b/c", 4, "…b/c"},
		{"/a/b/c", 1, "…"},
		{"/a/b/c", 0, "/a/b/c"},
	} {
		if got := cutLeft(c.in, c.n); got != c.want {
			t.Errorf("cutLeft(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

// With a site dashboard, only a running helper that it cannot open starts the user's own server.
func TestStatusNeedsServer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if !statusNeedsServer("") {
		t.Error("no site dashboard: the status needs a server")
	}
	settingstest.Override(t, "server.site_url", "https://cnt.example.org")
	add := func(id, mode string) {
		if err := helper.AppendHistory(&helper.HelperRun{ID: id, Name: "svc", Runner: "SLURM", JobID: "1", Port: 9000, Status: "running", URLMode: mode, StartedAt: time.Now(), WalltimeSecs: 3600}); err != nil {
			t.Fatal(err)
		}
	}
	add("svc-20260101-000000", helper.URLModeBase)
	if statusNeedsServer("") {
		t.Error("the site opens the only running helper")
	}
	if out := statusOutput(t, "", 0, 0); !strings.Contains(out, "https://cnt.example.org/h/svc-20260101-000000/\n") {
		t.Errorf("no link of the site:\n%s", out)
	}
	add("svc-20260101-000001", helper.URLModeSubdomain)
	if !statusNeedsServer("") {
		t.Error("the site cannot open the second helper")
	}
}
