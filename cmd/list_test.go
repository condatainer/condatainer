package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
	"github.com/condatainer/condatainer/internal/utils"
)

// list -r removes the files its search matched. A file that records another
// overlay's name never takes that overlay with it.
func TestListRemoveTakesTheMatchedFile(t *testing.T) {
	dir := installSlotImages(t)
	defer func(yes, remove bool) { utils.YesMode, listRemove = yes, remove }(utils.YesMode, listRemove)
	utils.YesMode, listRemove = true, true

	other := mounttest.Image(t, dir, "tool/1.0", []meta.EnvVar{})
	data, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	matched := filepath.Join(dir, "wrong--2.0.sqf")
	if err := os.WriteFile(matched, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runList(&cobra.Command{}, []string{"wrong"}); err != nil {
		t.Fatal(err)
	}
	if utils.FileExists(matched) || !utils.FileExists(other) {
		t.Errorf("matched file there = %v, other overlay there = %v, want only the matched file removed",
			utils.FileExists(matched), utils.FileExists(other))
	}
}

func TestListRemoveNeedsATerm(t *testing.T) {
	defer func(remove bool) { listRemove = remove }(listRemove)
	listRemove = true
	if err := runList(&cobra.Command{}, nil); !errors.Is(err, errRemoveNeedsTerm) {
		t.Errorf("err = %v, want %v", err, errRemoveNeedsTerm)
	}
}

// An image is listed under the name it is loaded by, whatever name it records.
func TestListNamesAnImageByItsFile(t *testing.T) {
	dir := installSlotImages(t)
	data, err := os.ReadFile(mounttest.Image(t, dir, "tool/1.0", []meta.EnvVar{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other--2.0.sqf"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	d := scanOverlaysByDir([]string{dir}, NewSearchQuery(nil, nil))[0]
	if !slices.Equal(d.DataList, []string{"other/2.0", "tool/1.0"}) {
		t.Errorf("listed %v, want both by file name", d.DataList)
	}
	if len(d.Misnamed) != 1 || d.Misnamed[0].Runtime.Name != "tool/1.0" {
		t.Errorf("misnamed = %+v, want only the copy", d.Misnamed)
	}
}

func TestListReportsAnUnreadableDirectory(t *testing.T) {
	closed := t.TempDir()
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(closed, 0o755) }) //nolint:errcheck
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("this user can read every directory")
	}
	if got := scanOverlaysByDir([]string{closed}, NewSearchQuery(nil, nil)); len(got) != 1 || got[0].Err == nil {
		t.Errorf("scan = %+v, want the directory with its error", got)
	}
}
