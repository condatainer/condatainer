package cmd

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

// captureFile returns what fn writes to *f, which is os.Stdout or os.Stderr.
func captureFile(t *testing.T, f **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := *f
	*f = w
	defer func() { *f = old }()
	fn()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestServerStatusLinkCarriesTheTokenAlone(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "server.require_token", "true")
	tok, err := server.RotateToken()
	if err != nil {
		t.Fatal(err)
	}
	got := captureFile(t, &os.Stderr, func() { printServerLink(4321) })
	if want := "http://localhost:4321/?cnt_token=" + tok + "\n"; got != want {
		t.Errorf("link line = %q, want %q (the link alone on its line)", got, want)
	}

	settingstest.Override(t, "server.require_token", "false")
	got = captureFile(t, &os.Stderr, func() { printServerLink(4321) })
	if got != "http://localhost:4321/\n" {
		t.Errorf("with the token off: %q, want the plain link", got)
	}
	if strings.Contains(got, "cnt_token") {
		t.Error("the plain link carries a token")
	}
}

// Each server is asked, on its own node, before the status says it runs.
func TestServerStatusAsksEveryNode(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "server.require_token", "false")
	putSSH(t, "case \"$*\" in\n*login1*) exit 0;;\n*login2*) exit 3;;\nesac\necho 'Connection timed out' >&2\nexit 255\n")
	up, gone, unknown := putServer(t, "login1.invalid", 1), putServer(t, "login2.invalid", 1), putServer(t, "login3.invalid", 1)
	out := captureFile(t, &os.Stderr, func() { printServerStatus(t.Context()) })
	for _, want := range []string{"] Running: login1.invalid", "No longer running: login2.invalid", "Unknown: login3.invalid", "Connection timed out"} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want %q in it", out, want)
		}
	}
	if strings.Count(out, "http://") != 1 {
		t.Errorf("output = %q, want one link", out)
	}
	for path, want := range map[string]bool{up: true, gone: false, unknown: true} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: kept = %v, want %v", path, err == nil, want)
		}
	}
}
