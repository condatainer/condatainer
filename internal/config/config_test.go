package config

import (
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

func TestGetTmpDirTakesTheFirstSetVariable(t *testing.T) {
	t.Setenv("USER", "u")
	t.Setenv("CNT_TMPDIR", "")
	t.Setenv("TMPDIR", "")
	for _, s := range jobenv.Schedulers {
		t.Setenv(s.TmpDir, "")
	}
	if got := GetTmpDir(); got != "/tmp/cnt-u" {
		t.Errorf("nothing set: GetTmpDir() = %q, want /tmp/cnt-u", got)
	}
	t.Setenv("TMPDIR", "/t")
	for _, s := range jobenv.Schedulers {
		t.Setenv(s.TmpDir, "/job")
		if got := GetTmpDir(); got != filepath.Join("/job", "cnt-u") {
			t.Errorf("%s before TMPDIR: GetTmpDir() = %q", s.TmpDir, got)
		}
		t.Setenv(s.TmpDir, "")
	}
	t.Setenv(jobenv.Slurm.TmpDir, "/job")
	t.Setenv("CNT_TMPDIR", "/cnt")
	if got := GetTmpDir(); got != filepath.Join("/cnt", "cnt-u") {
		t.Errorf("CNT_TMPDIR first: GetTmpDir() = %q", got)
	}
}
