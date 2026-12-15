package cmd

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/runtime/proxy"
)

// The exported variables name the proxy with its login, and nothing is printed when no proxy runs.
func TestProxyExportCarriesTheLogin(t *testing.T) {
	t.Setenv("CNT_TMPDIR", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("SLURM_JOB_ID", "1")
	export := func() string {
		r, w, _ := os.Pipe()
		old := os.Stdout
		os.Stdout = w
		printProxyExports()
		w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		return string(out)
	}
	if out := export(); out != "" {
		t.Fatalf("export with no proxy = %q, want nothing", out)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ps := proxy.ProxyState{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, PID: os.Getpid(), Token: "tok"}
	if err := proxy.WritePidFileAt(proxy.LocalPidFilePath(), ps); err != nil {
		t.Fatal(err)
	}
	out := export()
	for _, want := range []string{"export https_proxy=http://condatainer:tok@127.0.0.1:", "export ALL_PROXY=socks5://condatainer:tok@127.0.0.1:"} {
		if !strings.Contains(out, want) {
			t.Errorf("export = %q, want %q in it", out, want)
		}
	}
}
