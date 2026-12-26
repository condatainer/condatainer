package proxy

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestADaemonLeavesThePIDFileOfANewerOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.pid")
	for _, tc := range []struct {
		ps   ProxyState
		gone bool
	}{
		{ProxyState{Host: "login1", PID: os.Getpid() + 1}, false},
		{ProxyState{Host: "login2", PID: os.Getpid()}, false},
		{ProxyState{Host: "login1", PID: os.Getpid()}, true},
	} {
		if err := WritePidFileAt(path, tc.ps); err != nil {
			t.Fatal(err)
		}
		removeOwnPidFile(path, "login1")
		if _, err := os.Stat(path); os.IsNotExist(err) != tc.gone {
			t.Errorf("%+v: removed = %v, want %v", tc.ps, os.IsNotExist(err), tc.gone)
		}
	}
}

// A start whose port is taken says so to its parent, and leaves no PID file.
func TestDaemonReportsAPortInUse(t *testing.T) {
	isolate(t)
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := RunDaemon("login1", ln.Addr().(*net.TCPAddr).Port, false, 0, ""); !errors.Is(err, ErrPortTaken) {
		t.Errorf("err = %v, want ErrPortTaken", err)
	}
	if _, err := ReadPidFile(); !os.IsNotExist(err) {
		t.Errorf("a PID file was written: %v", err)
	}
	if line, _ := LastLogEvent(); !strings.Contains(line, "start failed: the port is in use") {
		t.Errorf("log = %q, want the failed start", line)
	}
}
