package server

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
)

func TestDaemonReportsAPortInUse(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := RunDaemon(ln.Addr().(*net.TCPAddr).Port, w, 0); !errors.Is(err, ErrPortInUse) {
		t.Errorf("err = %v, want ErrPortInUse", err)
	}
	if said, _ := io.ReadAll(r); !strings.HasPrefix(string(said), ErrPortInUse.Error()) {
		t.Errorf("reported %q, want the port in use", said)
	}
}
