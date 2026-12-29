package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/projecttest"
	"github.com/condatainer/condatainer/internal/store"
)

func TestCondaOfKeepsPackagesAsAList(t *testing.T) {
	if condaOf(nil) != nil {
		t.Error("an image with no history has a conda block")
	}
	got := condaOf(&conda.CondaInfo{Channels: []string{"conda-forge"}})
	if got == nil || got.Packages == nil {
		t.Errorf("conda block = %+v, want packages as an empty list", got)
	}
}

// The tools print local time, so a reading is given the local zone and not UTC.
func TestIsoTimeReadsTheClockInTheLocalZone(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	time.Local = time.FixedZone("EDT", -4*3600)

	if got := isoTime("Wed Sep 23 12:11:25 2026"); got != "2026-09-23T12:11:25-04:00" {
		t.Errorf("isoTime = %q", got)
	}
	if got := isoTime("<not available>"); !strings.Contains(got, "not available") {
		t.Errorf("an unparsed time was changed: %q", got)
	}
}

// Only a payload entry that is not the Conda environment counts, and a .sqf's
// own metadata directory is not one.
func TestEntriesOutsideEnv(t *testing.T) {
	if got := entriesOutsideEnv([]string{".cnt", "cnt_env"}); len(got) != 0 {
		t.Errorf("a plain environment has %v outside it", got)
	}
	got := entriesOutsideEnv([]string{".cnt", "cnt_env", "opt", "usr"})
	if len(got) != 2 || got[0] != "opt" || got[1] != "usr" {
		t.Errorf("outside = %v", got)
	}
}

func TestInspectRefusesWhatIsNoOverlay(t *testing.T) {
	installSlotImages(t)
	for name, make := range map[string]func(string) error{
		"dir":     func(p string) error { return os.Mkdir(p, 0o755) },
		"dir.sqf": func(p string) error { return os.Mkdir(p, 0o755) },
		"a.txt":   func(p string) error { return os.WriteFile(p, nil, 0o644) },
	} {
		if err := make(name); err != nil {
			t.Fatal(err)
		}
	}
	for arg, want := range map[string]string{
		"dir":           "dir is a directory",
		"dir.sqf":       "dir.sqf is a directory",
		"a.txt":         "a.txt: not an overlay file",
		"ubuntu24/base": "overlay ubuntu24/base not found",
	} {
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		if err := runInspect(cmd, []string{arg}); err == nil || err.Error() != want {
			t.Errorf("inspect %s: err = %v, want %q", arg, err, want)
		}
	}
}

// One build is named as `store list` prints it, and a file with an @ in its name is still a file.
func TestInspectedFileTakesOneBuild(t *testing.T) {
	images, err := config.GetWritableImagesDir()
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(images, "env.sqf")
	t.Cleanup(func() { os.Remove(installed) }) //nolint:errcheck
	identity := projecttest.WriteEnv(t, installed, "one").Keys.Identity.SHA256
	t.Chdir(t.TempDir())
	file, err := filepath.Abs("env@0000.sqf")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]string{
		"env@" + identity[:12]: installed,
		"env@0000.sqf":         file,
	} {
		if got, err := inspectedFile(context.Background(), arg); err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", arg, got, err, want)
		}
	}
	other := "0"
	if identity[0] == '0' {
		other = "1"
	}
	if _, err := inspectedFile(context.Background(), "env@"+other); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("another identity: err = %v", err)
	}
	if _, err := inspectedFile(context.Background(), "env@"); err == nil || !strings.Contains(err.Error(), "no identity after the @") {
		t.Errorf("no identity: err = %v", err)
	}
}
