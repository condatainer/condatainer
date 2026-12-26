package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/runtime/proxy"
)

// writeProxyState writes a PID file naming a process that is no proxy, in fresh folders.
func writeProxyState(t *testing.T, path func() string, host string) string {
	t.Helper()
	if err := proxy.WritePidFileAt(path(), proxy.ProxyState{Host: host, Port: 1, PID: os.Getpid(), Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	return path()
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A stop takes the proxy of the job first, and leaves the shared one to other jobs.
func TestProxyStopTakesThePerJobProxyFirst(t *testing.T) {
	t.Setenv("CNT_TMPDIR", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	here, _ := os.Hostname()
	local := writeProxyState(t, proxy.LocalPidFilePath, "127.0.0.1")
	shared := writeProxyState(t, proxy.PidFilePath, here)

	for _, want := range []struct {
		out           string
		local, shared bool
	}{
		{"Per-job proxy on 127.0.0.1:1 had already ended", false, true},
		{"Shared proxy on " + here + ":1 had already ended", false, false},
		{"Proxy not running", false, false},
	} {
		out := captureFile(t, &os.Stderr, func() {
			if err := stopProxy(t.Context()); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, want.out) || exists(local) != want.local || exists(shared) != want.shared {
			t.Errorf("printed %q, local file %v, shared file %v, want %+v", out, exists(local), exists(shared), want)
		}
	}
}

// A proxy on a node that ssh cannot reach may still run, so neither stop nor start drops its PID file.
func TestProxyKeepsThePIDFileOfAnUnreachableNode(t *testing.T) {
	t.Setenv("CNT_TMPDIR", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho timed out >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	shared := writeProxyState(t, proxy.PidFilePath, "other-node.invalid")

	for name, err := range map[string]error{"stop": stopProxy(t.Context()), "start": startSharedProxy(t.Context())} {
		if err == nil || !strings.Contains(err.Error(), "may still run: cannot reach the node over SSH: timed out") || !strings.Contains(err.Error(), shared) {
			t.Errorf("%s: err = %v, want the reason and the PID file", name, err)
		}
	}
	if !exists(shared) {
		t.Error("the PID file is gone")
	}
}
