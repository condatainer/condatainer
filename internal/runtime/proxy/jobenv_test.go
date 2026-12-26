package proxy

import (
	"net"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// inJobWithProxy makes this process a job whose node-local proxy answers on a port, with none of the proxy variables set. It returns the proxy's address with its login.
func inJobWithProxy(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	tmp := t.TempDir()
	t.Setenv("CNT_TMPDIR", tmp)
	t.Setenv("SLURM_JOB_ID", "1")
	port := ln.Addr().(*net.TCPAddr).Port
	ps := ProxyState{Host: "127.0.0.1", Port: port, PID: os.Getpid(), Token: testToken}
	if err := WritePidFileAt(LocalPidFilePath(), ps); err != nil {
		t.Fatal(err)
	}
	for _, name := range append([]string{"no_proxy", "NO_PROXY"}, proxyVariables...) {
		t.Setenv(name, "")
	}
	jobProxyOnce, jobProxyURL = sync.Once{}, ""
	t.Cleanup(func() { jobProxyOnce, jobProxyURL = sync.Once{}, "" })
	return ps.LoginURL()
}

// A job with a proxy and no proxy variable gets all of them, so every client of the process uses it.
func TestApplyJobEnvSetsTheJobsProxy(t *testing.T) {
	url := inJobWithProxy(t)
	ApplyJobEnv()
	for _, name := range []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY"} {
		if got := os.Getenv(name); got != url {
			t.Errorf("%s = %q, want %q", name, got, url)
		}
	}
	if got := os.Getenv("all_proxy"); got != "socks5"+url[4:] {
		t.Errorf("all_proxy = %q, want the socks5 form of %q", got, url)
	}
	if got := os.Getenv("no_proxy"); got != "localhost,127.0.0.1" {
		t.Errorf("no_proxy = %q", got)
	}
}

// A proxy the user chose is left alone, and so is everything beside it.
func TestApplyJobEnvKeepsTheUsersProxy(t *testing.T) {
	inJobWithProxy(t)
	t.Setenv("HTTPS_PROXY", "http://user.example.org:3128")
	t.Setenv("NO_PROXY", "internal.example.org")
	ApplyJobEnv()
	if got := os.Getenv("HTTPS_PROXY"); got != "http://user.example.org:3128" {
		t.Errorf("HTTPS_PROXY = %q, want the user's", got)
	}
	for _, name := range []string{"http_proxy", "https_proxy", "HTTP_PROXY", "all_proxy"} {
		if got := os.Getenv(name); got != "" {
			t.Errorf("%s = %q, want it left unset", name, got)
		}
	}
	if got := os.Getenv("NO_PROXY"); got != "internal.example.org" {
		t.Errorf("NO_PROXY = %q, want the user's", got)
	}
}

// A user's no_proxy stays when only the proxy itself is missing.
func TestApplyJobEnvKeepsNoProxy(t *testing.T) {
	url := inJobWithProxy(t)
	t.Setenv("NO_PROXY", "internal.example.org")
	ApplyJobEnv()
	if got := os.Getenv("NO_PROXY"); got != "internal.example.org" {
		t.Errorf("NO_PROXY = %q, want the user's", got)
	}
	if got := os.Getenv("https_proxy"); got != url {
		t.Errorf("https_proxy = %q, want %q", got, url)
	}
}

func TestApplyJobEnvIsNoneOutsideAJob(t *testing.T) {
	inJobWithProxy(t)
	for _, s := range jobenv.Schedulers {
		t.Setenv(s.Job, "")
		os.Unsetenv(s.Job)
	}
	ApplyJobEnv()
	if got := os.Getenv("https_proxy"); got != "" {
		t.Errorf("https_proxy = %q outside a job", got)
	}
}

func TestApplyJobEnvIsNoneWithNoProxy(t *testing.T) {
	inJobWithProxy(t)
	os.Remove(LocalPidFilePath())
	t.Setenv("XDG_DATA_HOME", t.TempDir()) // no shared proxy either
	ApplyJobEnv()
	if got := os.Getenv("https_proxy"); got != "" {
		t.Errorf("https_proxy = %q with no proxy", got)
	}
}

// Only the address of a per-job proxy is one to take over.
func TestJobLoginReadsOnlyAPerJobProxy(t *testing.T) {
	token := strings.Repeat("0a", 16)
	for address, want := range map[string]bool{
		"http://condatainer:" + token + "@127.0.0.1:4000": true,
		"http://condatainer:" + token + "@login1:4000":    false,
		"http://condatainer:" + token + "@127.0.0.1":      false,
		"http://condatainer:short@127.0.0.1:4000":         false,
		"http://me:" + token + "@127.0.0.1:4000":          false,
		"http://127.0.0.1:4000":                           false,
		"":                                                false,
	} {
		t.Setenv("http_proxy", address)
		port, got, ok := JobLogin()
		if ok != want || (ok && (port != 4000 || got != token)) {
			t.Errorf("JobLogin with %q = %d, %q, %v; want ok %v", address, port, got, ok, want)
		}
	}
}
