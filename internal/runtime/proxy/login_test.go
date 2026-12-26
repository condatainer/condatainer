package proxy

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTokensAreLongAndDiffer(t *testing.T) {
	a, errA := newToken()
	b, errB := newToken()
	if errA != nil || errB != nil || len(a) != 32 || a == b {
		t.Fatalf("tokens %q, %q (%v, %v); want two different 32-character tokens", a, b, errA, errB)
	}
}

// The login is part of the address a program reads, and no variable leaves it out.
func TestProxyEnvListCarriesTheLoginInEveryVariable(t *testing.T) {
	ps := ProxyState{Host: "login1", Port: 3128, Token: testToken}
	if got := ps.URL(); got != "http://login1:3128" {
		t.Errorf("URL = %q, want one with no login", got)
	}
	n := 0
	for _, kv := range ProxyEnvList(ps.LoginURL()) {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasSuffix(strings.ToLower(name), "_proxy") && !strings.HasPrefix(strings.ToLower(name), "no_") {
			n++
			if !strings.Contains(value, "://"+loginUser+":"+testToken+"@login1:3128") {
				t.Errorf("%s = %q, want the login in it", name, value)
			}
		}
	}
	if n != 6 {
		t.Errorf("%d variables name the proxy, want 6", n)
	}
}

// A start makes a token, keeps it in a private PID file, and writes it nowhere else.
func TestDaemonKeepsItsTokenInTheOwnerOnlyPIDFile(t *testing.T) {
	isolate(t)
	tunnel, _ := fakeTunnel()
	port, result := runDaemon(t, tunnel, false)
	defer func() {
		syscall.Kill(os.Getpid(), syscall.SIGTERM) //nolint:errcheck
		waitFor(t, result)
	}()
	ps, err := ReadPidFile()
	if err != nil || len(ps.Token) != 32 {
		t.Fatalf("PID file = %+v, %v; want a 32-character token", ps, err)
	}
	if info, err := os.Stat(PidFilePath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("PID file mode = %v, %v; want 0600", info.Mode(), err)
	}
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	conn.Write([]byte("CONNECT far.example:443 HTTP/1.1\r\nHost: far.example:443\r\n\r\n")) //nolint:errcheck
	buf := make([]byte, 64)
	n, _ := conn.Read(buf)
	if !strings.Contains(string(buf[:n]), "407") {
		t.Errorf("a caller with no login got %q, want a 407", buf[:n])
	}
	if data, _ := os.ReadFile(LogPath()); strings.Contains(string(data), ps.Token) {
		t.Errorf("the log holds the token: %q", data)
	}
}

func TestPrivateDir(t *testing.T) {
	root := t.TempDir()
	t.Run("made with mode 0700", func(t *testing.T) {
		dir := filepath.Join(root, "new", "sock")
		if err := privateDir(dir); err != nil {
			t.Fatal(err)
		}
		if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
			t.Errorf("mode = %v, want 0700", info.Mode().Perm())
		}
		if err := privateDir(dir); err != nil {
			t.Errorf("a directory made by an earlier start is refused: %v", err)
		}
	})
	t.Run("refuses a directory open to the group", func(t *testing.T) {
		dir := filepath.Join(root, "open")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		os.Chmod(dir, 0o750) //nolint:errcheck
		if err := privateDir(dir); !errors.Is(err, ErrSocketDirNotPrivate) {
			t.Errorf("err = %v, want ErrSocketDirNotPrivate", err)
		}
	})
	t.Run("refuses a link", func(t *testing.T) {
		target := filepath.Join(root, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := privateDir(link); !errors.Is(err, ErrSocketDirNotPrivate) {
			t.Errorf("err = %v, want ErrSocketDirNotPrivate", err)
		}
	})
}

// With the Go client and the socket both failing, a start fails with both reasons, and ssh is never given a port.
func TestEstablishTunnelHasNoLoopbackPortMethod(t *testing.T) {
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\necho \"$@\" >> " + record + "\necho 'Permission denied (publickey)' >&2\nexit 255\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "proxy-sock", "proxy.sock")

	_, err = EstablishTunnel("127.0.0.1:"+strconv.Itoa(port), sock, "")
	if err == nil || !strings.Contains(err.Error(), "go-ssh:") || !strings.Contains(err.Error(), "ssh/unix-sock: ssh exited: Permission denied") {
		t.Fatalf("err = %v, want both reasons", err)
	}
	data, _ := os.ReadFile(record)
	if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "-D "+sock+" ") {
		t.Errorf("ssh was run as %q, want once with -D on the socket", lines)
	}
}

// ssh gets the app's socket as a forward only when its path means the same to ssh as to the system.
func TestSSHForwardsTheAppsSocket(t *testing.T) {
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\necho \"$@\" > " + record + "\nexit 255\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	dir := t.TempDir()
	sock := filepath.Join(dir, "s.sock")
	for app, want := range map[string]string{
		"/tmp/cnt-me/run-1/app.sock": "-L " + filepath.Join(dir, "app.sock") + ":/tmp/cnt-me/run-1/app.sock -D " + sock + " node",
		"/tmp/a:b.sock":              "-D " + sock + " node",
		"/tmp/%h.sock":               "-D " + sock + " node",
		"":                           "-D " + sock + " node",
	} {
		startSocksSSH(sock, app, []string{"node"}) //nolint:errcheck
		if data, _ := os.ReadFile(record); strings.TrimSpace(string(data)) != want {
			t.Errorf("app socket %q: ssh was run as %q, want %q", app, data, want)
		}
	}
}

func TestEstablishTunnelRefusesASocketDirectoryOthersCanEnter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sock")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.Chmod(dir, 0o755) //nolint:errcheck
	port, _ := FreePort()
	_, err := EstablishTunnel("127.0.0.1:"+strconv.Itoa(port), filepath.Join(dir, "proxy.sock"), "")
	if err == nil || !strings.Contains(err.Error(), ErrSocketDirNotPrivate.Error()) {
		t.Fatalf("err = %v, want the private-directory refusal", err)
	}
}

// A daemon given a token keeps it, so a program with the old address can log in.
func TestDaemonKeepsTheTokenItIsGiven(t *testing.T) {
	isolate(t)
	tunnel, _ := fakeTunnel()
	old := establishTunnel
	establishTunnel = func(string, string, string) (*Tunnel, error) { return tunnel, nil }
	t.Cleanup(func() { establishTunnel = old })
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- RunDaemon("login1", port, true, 0, testToken) }()
	eventually(t, "the PID file is there", func() bool { _, err := ReadLocalPidFile(); return err == nil })
	if ps, err := ReadLocalPidFile(); err != nil || ps.Token != testToken {
		t.Errorf("PID file = %+v, %v; want the given token", ps, err)
	}
	syscall.Kill(os.Getpid(), syscall.SIGTERM) //nolint:errcheck
	waitFor(t, result)
}
