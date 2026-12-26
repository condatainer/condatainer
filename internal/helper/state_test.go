package helper

import (
	"fmt"
	"os"
	"testing"

	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func TestReadEventsFromOffsets(t *testing.T) {
	const id = "demo-1"
	t.Setenv("CNT_HELPER_ID", id)
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	for _, text := range []string{"A", "B"} {
		if err := AppendEvent(id, StateEvent{Type: "msg", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	events, end, err := ReadEventsFrom(id, 0)
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %d, err = %v; want 2", len(events), err)
	}
	if events[0].End >= events[1].End || events[1].End != end {
		t.Errorf("ends = %d, %d; want increasing and the last equal to the new offset %d", events[0].End, events[1].End, end)
	}

	// Reading from an event's end returns what follows it, with ends measured from the file start.
	rest, _, _ := ReadEventsFrom(id, events[0].End)
	if len(rest) != 1 || rest[0].Text != "B" || rest[0].End != events[1].End {
		t.Errorf("read from %d = %+v; want B ending at %d", events[0].End, rest, events[1].End)
	}
}

// A line still being written is left for the next read.
func TestReadEventsFromPartialLine(t *testing.T) {
	const id = "demo-1"
	t.Setenv("CNT_HELPER_ID", id)
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	if err := AppendEvent(id, StateEvent{Type: "msg", Text: "A"}); err != nil {
		t.Fatal(err)
	}
	_, whole, _ := ReadEventsFrom(id, 0)
	f, err := os.OpenFile(EventsFilePath(id), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"type":"msg","te`); err != nil {
		t.Fatal(err)
	}

	events, end, _ := ReadEventsFrom(id, 0)
	if len(events) != 1 || end != whole {
		t.Fatalf("events = %d, offset = %d; want 1 and %d", len(events), end, whole)
	}
	if _, err := f.WriteString(`xt":"B"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	rest, _, _ := ReadEventsFrom(id, end)
	if len(rest) != 1 || rest[0].Text != "B" {
		t.Errorf("after the line completes: %+v; want B", rest)
	}
}

func TestLinksFollowTheURLMode(t *testing.T) {
	const id = "code-server-20260101-000000"
	run := func(mode string) *HelperRun {
		return &HelperRun{ID: id, Port: 9000, URLPath: "?folder=/home", URLMode: mode}
	}
	for _, tc := range []struct{ mode, access, page string }{
		{"", "http://" + id + ".localhost:4321/?folder=/home", "http://" + id + ".localhost:4321/?folder=/home"},
		{URLModeSubdomain, "http://" + id + ".localhost:4321/?folder=/home", "http://" + id + ".localhost:4321/?folder=/home"},
		{URLModeStrip, "http://localhost:4321/h/" + id + "/?folder=/home", "h/" + id + "/?folder=/home"},
		{URLModeBase, "http://localhost:4321/h/" + id + "/?folder=/home", "h/" + id + "/?folder=/home"},
	} {
		if got := run(tc.mode).AccessURL(4321); got != tc.access {
			t.Errorf("mode %q: AccessURL = %q, want %q", tc.mode, got, tc.access)
		}
		if got := run(tc.mode).PageURL(4321); got != tc.page {
			t.Errorf("mode %q: PageURL = %q, want %q", tc.mode, got, tc.page)
		}
	}
}

func TestLinksOfARunWithNoServiceOrWithAnExternalURL(t *testing.T) {
	ext := &HelperRun{ID: "tunnel-1", URLMode: URLModeBase, ExternalURL: "https://vscode.dev/tunnel/x"}
	if ext.AccessURL(4321) != ext.ExternalURL || ext.PageURL(4321) != ext.ExternalURL {
		t.Errorf("an external URL is not shown as it is: %q, %q", ext.AccessURL(4321), ext.PageURL(4321))
	}
	for _, r := range []*HelperRun{{ID: "a", URLMode: URLModeStrip}, {ID: "a", Port: 9000, URLMode: URLModeStrip}} {
		if r.PageURL(0) != "" || (r.Port == 0 && r.PageURL(4321) != "") {
			t.Errorf("a run with no port or no server port has a link: %+v", r)
		}
	}
}

// A run added while another one is being updated stays in the history.
func TestAppendHistoryDuringRewrites(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := AppendHistory(&HelperRun{ID: "old", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				_ = UpdateHistoryRun("old", func(r *HelperRun) { r.Port++ })
			}
		}
	}()
	const added = 200
	for i := range added {
		if err := AppendHistory(&HelperRun{ID: fmt.Sprintf("new-%d", i), Status: "pending"}); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	<-stopped
	runs, err := LoadHistory()
	if err != nil || len(runs) != added+1 {
		t.Errorf("the history holds %d runs, %v; want %d", len(runs), err, added+1)
	}
}

// A stop is not a failure. A killed or crashed app and a container that did not start are.
func TestEndStatus(t *testing.T) {
	for code, want := range map[int]string{0: "done", 130: "done", 143: "done", 1: "failed", 134: "failed", 137: "failed", 139: "failed", 255: "failed"} {
		if got := EndStatus(code); got != want {
			t.Errorf("EndStatus(%d) = %s, want %s", code, got, want)
		}
	}
}

func TestLinksOfASiteDashboard(t *testing.T) {
	settingstest.Override(t, "server.site_url", "https://cnt.example.org")
	const id = "code-server-20260101-000000"
	for name, tc := range map[string]struct {
		run        HelperRun
		port       int
		link       string
		needServer bool
	}{
		"a path run has the link of the site":  {run: HelperRun{Runner: "SLURM", URLMode: URLModeBase}, link: "https://cnt.example.org/h/" + id + "/?x=1"},
		"a server on this node wins":           {run: HelperRun{Runner: "SLURM", URLMode: URLModeBase}, port: 4321, link: "http://localhost:4321/h/" + id + "/?x=1"},
		"a subdomain run needs its own server": {run: HelperRun{Runner: "SLURM", URLMode: URLModeSubdomain}, needServer: true},
		"a run with no job needs its own":      {run: HelperRun{Runner: "local", URLMode: URLModeBase}, needServer: true},
		"an external link needs none":          {run: HelperRun{Runner: "SLURM", ExternalURL: "https://vscode.dev/tunnel/x"}, link: "https://vscode.dev/tunnel/x"},
	} {
		tc.run.ID, tc.run.Port, tc.run.URLPath = id, 9000, "?x=1"
		if got := tc.run.AccessURL(tc.port); got != tc.link {
			t.Errorf("%s: link %q, want %q", name, got, tc.link)
		}
		if got := tc.run.NeedsServer(); got != tc.needServer {
			t.Errorf("%s: NeedsServer = %v", name, got)
		}
	}
}

func TestPlanNeedsServer(t *testing.T) {
	plan := &RunPlan{URLMode: URLModeBase} // no scheduler: it runs on this machine
	if !plan.NeedsServer() {
		t.Error("no site dashboard: the run needs a server")
	}
	settingstest.Override(t, "server.site_url", "https://cnt.example.org")
	if !plan.NeedsServer() {
		t.Error("the site cannot open a run with no job")
	}
}

func TestValidateSiteURL(t *testing.T) {
	for _, ok := range []string{"https://cnt.example.org", "https://cnt.example.org/", "http://web:8080"} {
		if err := validateSiteURL(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"cnt.example.org", "ftp://cnt.example.org", "https://", "https://cnt.example.org/cnt", "https://a@cnt.example.org", "https://cnt.example.org?x=1"} {
		if validateSiteURL(bad) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
