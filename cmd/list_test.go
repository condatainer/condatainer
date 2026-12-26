package cmd

import (
	"errors"
	"os"
	"path/filepath"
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
