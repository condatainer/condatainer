package tool

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain doubles as the helper: with CNT_BOUND_HELPER set the test binary
// runs a bound "sleep" and reports its pid, so the parent can kill it.
func TestMain(m *testing.M) {
	if os.Getenv("CNT_BOUND_HELPER") != "" {
		RunCommandBound(context.Background(), "test", "", "sleep", "60")
		return
	}
	os.Exit(m.Run())
}

func TestRunCommandBoundDiesWithParent(t *testing.T) {
	helper := exec.Command(os.Args[0])
	helper.Env = append(os.Environ(), "CNT_BOUND_HELPER=1")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	kill := sync.OnceFunc(func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})
	t.Cleanup(kill)

	pid := 0
	for i := 0; i < 50 && pid == 0; i++ {
		time.Sleep(50 * time.Millisecond)
		pid = childOf(helper.Process.Pid)
	}
	if pid == 0 {
		t.Skip("cannot see the helper's child")
	}

	kill()
	for i := 0; i < 50; i++ {
		if ended(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("child %d outlived its parent", pid)
}

// childOf returns a child of the process pid, or 0. The kernel lists a child under the thread that started it.
func childOf(pid int) int {
	lists, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", pid))
	for _, list := range lists {
		data, _ := os.ReadFile(list)
		if children := strings.Fields(string(data)); len(children) > 0 {
			child, _ := strconv.Atoi(children[0])
			return child
		}
	}
	return 0
}

// ended reports whether the process pid has ended. It stays a zombie until its new parent collects it, which may be never.
func ended(pid int) bool {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	return err != nil || strings.Contains(string(status), "\nState:\tZ")
}

// A tool run to its end is neither killed by an ended context nor by a signal of its own.
func TestRunCommandToEndOutlivesAStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := filepath.Join(t.TempDir(), "done")
	err := RunCommandToEnd(ctx, "test", "", "sh", "-c", `kill -TERM $$; kill -INT $$; : > "$0"`, done)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(done); err != nil {
		t.Errorf("the tool did not finish: %v", err)
	}
}
