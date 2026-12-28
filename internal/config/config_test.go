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

// A directory that is not on this machine, as an inherited variable can name, is passed over.
func TestGetRunTmpDirTakesTheFirstThatExists(t *testing.T) {
	for _, s := range jobenv.Schedulers {
		t.Setenv(s.TmpDir, "")
	}
	own, gone := t.TempDir(), filepath.Join(t.TempDir(), "gone")
	for _, tc := range []struct{ name, cnt, slurm, tmp, want string }{
		{"nothing set", "", "", "", "/tmp"},
		{"the scheduler's before TMPDIR", "", own, "/", own},
		{"CNT_TMPDIR first", own, "/", "/", own},
		{"the scheduler's is gone", "", gone, own, own},
		{"all are gone", gone, gone, gone, "/tmp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CNT_TMPDIR", tc.cnt)
			t.Setenv(jobenv.Slurm.TmpDir, tc.slurm)
			t.Setenv("TMPDIR", tc.tmp)
			if got := GetRunTmpDir(); got != tc.want {
				t.Errorf("GetRunTmpDir() = %q, want %q", got, tc.want)
			}
		})
	}
}
