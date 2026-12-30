package build

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/procgroup"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
)

// A build stopped while it packs leaves no mksquashfs running.
func TestStoppedPackingLeavesNoProgram(t *testing.T) {
	old := procgroup.HasTerminal
	procgroup.HasTerminal = func() bool { return false }
	t.Cleanup(func() { procgroup.HasTerminal = old })

	file := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		ended <- runHostScript(ctx, "trap 'exit 130' INT TERM\nbash -c 'echo $$ > "+file+"; exec sleep 300'\ntrue\n", execpkg.IO{})
	}()
	pid := 0
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(file)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if time.Now().After(deadline) {
			t.Fatal("the program did not start")
		}
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	if err := <-ended; !interrupted(err) {
		t.Errorf("err = %v, want one that counts as a cancel", err)
	}
	if syscall.Kill(pid, 0) == nil {
		t.Error("the program still runs")
	}
}
