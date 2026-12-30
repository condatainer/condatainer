package apptainer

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
)

// A stopped build leaves nothing running of what apptainer started, for a recipe and for a definition.
func TestAStoppedBuildLeavesNoProgram(t *testing.T) {
	old := procgroup.HasTerminal
	procgroup.HasTerminal = func() bool { return false }
	t.Cleanup(func() { procgroup.HasTerminal = old })

	dir := t.TempDir()
	pidFile, standIn := filepath.Join(dir, "pid"), filepath.Join(dir, "apptainer")
	script := "#!/bin/bash\ntrap 'exit 130' TERM\nbash -c 'echo $$ > " + pidFile + "; exec sleep 300'\ntrue\n"
	if err := os.WriteFile(standIn, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := Bin{Path: standIn}
	for name, build := range map[string]func(context.Context) error{
		"recipe": func(ctx context.Context) error {
			return Exec(ctx, "base", []string{"true"}, &ExecOptions{Bin: bin, StopAll: true})
		},
		"definition": func(ctx context.Context) error { return Build(ctx, "out", "in.def", &BuildOptions{Bin: bin}) },
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(pidFile)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- build(ctx) }()
			pid := 0
			for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
				data, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				if time.Now().After(deadline) {
					t.Fatal("the program did not start")
				}
			}
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			cancel()
			if err := <-ended; err == nil {
				t.Error("a stopped build reports success")
			}
			if syscall.Kill(pid, 0) == nil {
				t.Error("the program still runs")
			}
		})
	}
}
