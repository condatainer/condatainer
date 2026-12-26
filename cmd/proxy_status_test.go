package cmd

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/runtime/proxy"
)

// statusEvent returns what printLastProxyEvent writes for a log holding lines.
func statusEvent(t *testing.T, lines string) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if lines != "" {
		if err := os.MkdirAll(filepath.Dir(proxy.LogPath()), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(proxy.LogPath(), []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	printLastProxyEvent()
	w.Close()
	os.Stderr = old
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestStatusShowsHowTheProxyLastEnded(t *testing.T) {
	out := statusEvent(t, "2026-12-14 14:00:00 started on port 1 via login1\n2026-12-14 14:03:07 stopped: signal terminated\n")
	if !strings.Contains(out, "Last event: 2026-12-14 14:03:07 stopped: signal terminated") || strings.Contains(out, "No stop was recorded") {
		t.Errorf("output = %q, want the last stop only", out)
	}
}

func TestStatusSaysWhenNoStopWasRecorded(t *testing.T) {
	out := statusEvent(t, "2026-12-14 14:00:00 started on port 1 via login1\n")
	if !strings.Contains(out, "No stop was recorded") {
		t.Errorf("output = %q, want a note that no stop was recorded", out)
	}
}

func TestStatusSaysNothingWithNoLog(t *testing.T) {
	if out := statusEvent(t, ""); out != "" {
		t.Errorf("output = %q, want nothing", out)
	}
}

// A proxy that does not answer is dead only when it runs on this node. From another node the port may be blocked.
func TestStatusRemovesThePIDFileOnlyOfAProxyOnThisNode(t *testing.T) {
	here, _ := os.Hostname()
	for name, tc := range map[string]struct {
		host        string
		wantRemoved bool
		wantOutput  string
	}{
		"on this node":    {here, true, "is no longer running"},
		"on another node": {"other-node.invalid", false, "not reachable from this node"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			port, err := proxy.FreePort()
			if err != nil {
				t.Fatal(err)
			}
			ps := proxy.ProxyState{Host: tc.host, Port: port, PID: os.Getpid(), Token: "tok"}
			if err := proxy.WritePidFileAt(proxy.PidFilePath(), ps); err != nil {
				t.Fatal(err)
			}
			r, w, _ := os.Pipe()
			old := os.Stderr
			os.Stderr = w
			printSharedProxy(&ps)
			w.Close()
			os.Stderr = old
			out, _ := io.ReadAll(r)
			_, statErr := os.Stat(proxy.PidFilePath())
			if removed := os.IsNotExist(statErr); removed != tc.wantRemoved {
				t.Errorf("PID file removed = %v, want %v", removed, tc.wantRemoved)
			}
			if !strings.Contains(string(out), tc.wantOutput) {
				t.Errorf("output = %q, want %q in it", out, tc.wantOutput)
			}
		})
	}
}

// A proxy that is reconnecting still answers on its port, so the status says what does not work.
func TestStatusSaysSinceWhenTheConnectionIsLost(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ps := proxy.ProxyState{Host: "127.0.0.1", Via: "login1", Port: ln.Addr().(*net.TCPAddr).Port, LostSince: "2026-12-14 14:03:07"}
	out := captureFile(t, &os.Stderr, func() { printSharedProxy(&ps) })
	if !strings.Contains(out, "No connection to login1 since 2026-12-14 14:03:07; reconnecting") {
		t.Errorf("output = %q, want the lost connection", out)
	}
}
