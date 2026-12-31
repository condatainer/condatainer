package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

func TestGetTmpDirTakesTheFirstUsableDirectory(t *testing.T) {
	t.Setenv("USER", "u")
	for _, s := range jobenv.Schedulers {
		t.Setenv(s.TmpDir, "")
	}
	job, tmp, gone, readOnly := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "gone"), t.TempDir()
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, cnt, job, tmp, want string }{
		{"nothing set", "", "", "", "/tmp"},
		{"the scheduler's before TMPDIR", "", job, tmp, job},
		{"the scheduler's is gone", "", gone, tmp, tmp},
		{"all are gone", "", gone, gone, "/tmp"},
		{"CNT_TMPDIR first", tmp, job, job, tmp},
		{"CNT_TMPDIR is never passed over", gone, job, tmp, gone},
	}
	if os.Getuid() != 0 { // root can write to it
		cases = append(cases, struct{ name, cnt, job, tmp, want string }{"the scheduler's is read-only", "", readOnly, tmp, tmp})
	}
	for _, s := range jobenv.Schedulers {
		for _, tc := range cases {
			t.Run(s.TmpDir+"/"+tc.name, func(t *testing.T) {
				t.Setenv("CNT_TMPDIR", tc.cnt)
				t.Setenv(s.TmpDir, tc.job)
				t.Setenv("TMPDIR", tc.tmp)
				if got, want := GetTmpDir(), filepath.Join(tc.want, "cnt-u"); got != want {
					t.Errorf("GetTmpDir() = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestEnsureTmpDirMakesCNTTmpDirOrNamesIt(t *testing.T) {
	t.Setenv("CNT_TMPDIR", filepath.Join(t.TempDir(), "new"))
	dir, err := EnsureTmpDir()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("%s was not made: %v", dir, err)
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CNT_TMPDIR", file)
	if _, err := EnsureTmpDir(); !errors.Is(err, ErrTmpDir) {
		t.Errorf("EnsureTmpDir() = %v, want ErrTmpDir", err)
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
		{"the scheduler's before TMPDIR", "", own, "/tmp", own},
		{"CNT_TMPDIR first", own, "/tmp", "/tmp", own},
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
