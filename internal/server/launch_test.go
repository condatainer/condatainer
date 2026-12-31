package server

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// TestLaunchHelperWorker is the worker process that the launch tests start. It does nothing in a normal run.
func TestLaunchHelperWorker(t *testing.T) {
	path := os.Getenv("CNT_TEST_LAUNCH_SOCKET")
	if path == "" {
		t.Skip("not a helper process")
	}
	if pidFile := os.Getenv("CNT_TEST_LAUNCH_PIDS"); pidFile != "" {
		f, err := os.OpenFile(pidFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			f.WriteString(strconv.Itoa(os.Getpid()) + "\n") //nolint:errcheck
			f.Close()
		}
	}
	if err := RunWorker(path); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

// launchSetup makes the launcher's directory with the current user's socket directory, and starts the test binary as the worker.
func launchSetup(t *testing.T) (dir, pids string) {
	t.Helper()
	dir = socketDir(t)
	name := utils.CurrentUsername()
	if name == "" {
		t.Skip("no user name")
	}
	if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
		t.Fatal(err)
	}
	pids = filepath.Join(dir, "pids")
	workerCommand = func(path string) (*exec.Cmd, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLaunchHelperWorker$")
		cmd.Env = append(os.Environ(), "CNT_TEST_LAUNCH_SOCKET="+path, "CNT_TEST_LAUNCH_PIDS="+pids)
		return cmd, nil
	}
	t.Cleanup(func() {
		workerCommand = func(string) (*exec.Cmd, error) { return nil, errors.New("not set") }
		data, _ := os.ReadFile(pids)
		for _, field := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(field); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					p.Kill() //nolint:errcheck
				}
			}
		}
	})
	return dir, pids
}

func TestLaunchStartsOneWorker(t *testing.T) {
	dir, pids := launchSetup(t)
	sock := filepath.Join(dir, utils.CurrentUsername(), socketName)

	if err := Launch(dir); err != nil {
		t.Fatal(err)
	}
	if !answers(sock) {
		t.Fatal("no worker answers after Launch")
	}
	if err := Launch(dir); err != nil {
		t.Fatalf("second Launch: %v", err)
	}
	data, _ := os.ReadFile(pids)
	if got := len(strings.Fields(string(data))); got != 1 {
		t.Errorf("%d workers were started, want 1", got)
	}
}

func TestLaunchTogetherLeavesOneWorker(t *testing.T) {
	dir, _ := launchSetup(t)
	sock := filepath.Join(dir, utils.CurrentUsername(), socketName)

	errs := make(chan error, 4)
	for i := 0; i < cap(errs); i++ {
		go func() { errs <- Launch(dir) }()
	}
	for i := 0; i < cap(errs); i++ {
		if err := <-errs; err != nil {
			t.Errorf("Launch: %v", err)
		}
	}
	if !answers(sock) {
		t.Fatal("no worker answers")
	}
}

func TestLaunchReportsWhatIsWrong(t *testing.T) {
	dir, _ := launchSetup(t)
	if err := Launch("run/condatainer"); !errors.Is(err, ErrSocketPath) {
		t.Errorf("relative directory: err = %v, want ErrSocketPath", err)
	}
	if err := os.Chmod(filepath.Join(dir, utils.CurrentUsername()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Launch(dir); !errors.Is(err, ErrSocketDir) {
		t.Errorf("directory others can enter: err = %v, want ErrSocketDir", err)
	}
}

func TestLaunchReportsAWorkerThatExits(t *testing.T) {
	dir, _ := launchSetup(t)
	launchGrace = 200 * time.Millisecond
	t.Cleanup(func() { launchGrace = 2 * time.Second })
	workerCommand = func(string) (*exec.Cmd, error) { return exec.Command("false"), nil }
	if err := Launch(dir); !errors.Is(err, ErrLaunch) {
		t.Errorf("err = %v, want ErrLaunch", err)
	}
}
