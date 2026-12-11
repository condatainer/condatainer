package scheduler

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pathScheduler interface {
	CreateScriptWithSpec(*JobSpec, string) (string, error)
	ReadScriptSpecs(string) (*ScriptSpecs, error)
}

// A path that a directive line would split or cut is quoted, and reads back as it was.
func TestJobScriptPathsReadBack(t *testing.T) {
	for _, sched := range []pathScheduler{newTestSlurmScheduler(), newTestPbsScheduler(), newTestLsfScheduler()} {
		work := filepath.Join(t.TempDir(), `a b#c"d'e\\f`)
		log := filepath.Join(work, "t.log")
		path, err := sched.CreateScriptWithSpec(&JobSpec{
			Name: "t", Command: "true",
			Specs: &ScriptSpecs{Control: RuntimeConfig{WorkDir: work, Stdout: log}},
		}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		got, err := sched.ReadScriptSpecs(path)
		if err != nil {
			t.Fatal(err)
		}
		if got.Control.Stdout != log {
			t.Errorf("%T: Stdout = %q, want %q", sched, got.Control.Stdout, log)
		}
		if _, pbs := sched.(*PbsScheduler); !pbs && got.Control.WorkDir != work {
			t.Errorf("%T: WorkDir = %q, want %q", sched, got.Control.WorkDir, work)
		}
	}
}

func TestDirectivePathLeavesAPlainPath(t *testing.T) {
	for _, path := range []string{"/a/b-c_d.log", "/logs/%j.log"} {
		if got := directivePath(path); got != path {
			t.Errorf("directivePath(%q) = %q", path, got)
		}
	}
}

func TestJobScriptRefusesAControlCharacter(t *testing.T) {
	for _, sched := range []pathScheduler{newTestSlurmScheduler(), newTestPbsScheduler(), newTestLsfScheduler(), newTestHTCondorScheduler()} {
		out := t.TempDir()
		_, err := sched.CreateScriptWithSpec(&JobSpec{
			Name: "t", Command: "true",
			Specs: &ScriptSpecs{Control: RuntimeConfig{WorkDir: "/a\ntouch PWNED"}},
		}, out)
		if !errors.Is(err, ErrControlChar) {
			t.Errorf("%T: err = %v, want ErrControlChar", sched, err)
		}
		if entries, _ := os.ReadDir(out); len(entries) > 0 || strings.Contains(out, "PWNED") {
			t.Errorf("%T: wrote %v", sched, entries)
		}
	}
}
