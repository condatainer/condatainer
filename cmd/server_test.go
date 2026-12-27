package cmd

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func TestRotateServerTokenReplacesTheTokenFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "server.require_token", "true")
	path := config.GetServerTokenPath()

	if err := rotateServerToken(); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no token file after rotating: %v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	if err := rotateServerToken(); err != nil {
		t.Fatal(err)
	}
	if second, _ := os.ReadFile(path); string(second) == string(first) {
		t.Error("a second rotation kept the same token")
	}
}

func TestRotateServerTokenWritesNothingWithTheTokenOff(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	settingstest.Override(t, "server.require_token", "false")
	if err := rotateServerToken(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config.GetServerTokenPath()); err == nil {
		t.Error("a token file was written with server.require_token off")
	}
}

func TestStartServerOnPort(t *testing.T) {
	const inUse, saved, asked = 1001, 1002, 1003
	for name, tc := range map[string]struct {
		asked, last, saved int
		runs, keeps        int // 0 is a picked port
		refused            bool
	}{
		"the first start saves the port it picks": {},
		"a later start uses the saved port":       {saved: saved, runs: saved, keeps: saved},
		"a port asked for is saved":               {asked: asked, saved: saved, runs: asked, keeps: asked},
		"a restart keeps the port":                {last: asked, saved: saved, runs: asked, keeps: saved},
		"a saved port that is in use fails":       {saved: inUse, keeps: inUse, refused: true},
		"a port asked for that is in use fails":   {asked: inUse, saved: saved, keeps: saved, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			if tc.saved != 0 {
				if err := config.SaveServerPort(tc.saved); err != nil {
					t.Fatal(err)
				}
			}
			ran := 0
			startDaemon = func(port int, _ bool) error {
				if port == inUse {
					return server.ErrPortInUse
				}
				ran = port
				return nil
			}
			t.Cleanup(func() { startDaemon = startServerDaemon })

			err := startServerOn(tc.asked, tc.last, false)
			if (err != nil) != tc.refused {
				t.Fatalf("err = %v, want refused %v", err, tc.refused)
			}
			if tc.refused {
				ran = 0
			} else if ran == 0 || (tc.runs != 0 && ran != tc.runs) {
				t.Errorf("the server runs on %d, want %d", ran, tc.runs)
			}
			want := tc.keeps
			if want == 0 {
				want = ran
			}
			if got := config.ReadSavedServerPort(); got != want {
				t.Errorf("saved port = %d, want %d", got, want)
			}
		})
	}
}

// A restart on a port another program has is refused while the server still runs. The server's own port is not in its way.
func TestRestartChecksTheNewPortFirst(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	pid, _ := waitingServer(t)

	if err := checkRestartPort(&config.ServerState{Port: 1, PID: pid}, busy); !errors.Is(err, server.ErrPortInUse) || !strings.Contains(err.Error(), "--port") {
		t.Errorf("a busy port: %v, want ErrPortInUse and --port", err)
	}
	if err := checkRestartPort(&config.ServerState{Port: busy, PID: pid}, busy); err != nil {
		t.Errorf("the server's own port: %v", err)
	}
	if err := checkRestartPort(nil, 0); err != nil {
		t.Errorf("no port asked for: %v", err)
	}
}
