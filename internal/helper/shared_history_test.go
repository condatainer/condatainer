package helper

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper/helperhistory"
	"github.com/condatainer/condatainer/internal/project/lock"
)

// A run with only slots is reusable, and a slot the helper no longer declares or takes is dropped.
func TestListReusableOffersSlotsTheHelperStillTakes(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, lock.DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	slots := map[string]string{"genome": "grch38/genome/gencode/49", "gone": "x/y/1"}
	if err := RecordUsed(root, "igv", ".", nil, nil, slots); err != nil {
		t.Fatal(err)
	}
	decls := slotDecls(t, "#SLOT: genome choices=grch38/genome/gencode/49 desc=genome\n")
	got, err := ListReusable(root, "igv", ".", decls, "")
	if err != nil || len(got) != 1 || len(got[0].Slots) != 1 || got[0].Slots["genome"] != "grch38/genome/gencode/49" {
		t.Fatalf("ListReusable = %+v, %v", got, err)
	}
	closed := slotDecls(t, "#SLOT: genome choices=grcm39/genome/gencode desc=genome\n")
	if got, _ := ListReusable(root, "igv", ".", closed, ""); len(got) != 0 {
		t.Errorf("an overlay outside a closed list was offered: %+v", got)
	}
}

// Two records that differ only in the required overlays apply the same thing, so they are offered once, as last used.
func TestListReusableOffersEqualCombinationsOnce(t *testing.T) {
	root := t.TempDir()
	for _, required := range [][]string{{"base"}, {"base", "r-build-essential"}} {
		if err := RecordUsed(root, "igv", ".", required, []string{"a/b/1"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	files, err := filepath.Glob(filepath.Join(helperhistory.Dir(root), "*.json"))
	if err != nil || len(files) != 2 {
		t.Fatalf("records = %v, %v", files, err)
	}
	newest := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i, file := range files {
		at := newest.Add(-time.Duration(i) * time.Hour)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListReusable(root, "igv", ".", nil, "")
	if err != nil || len(got) != 1 || !got[0].LastUsed.Equal(newest) {
		t.Fatalf("ListReusable = %+v, %v; want one, last used %v", got, err, newest)
	}
}

// A launch that ignored the project is not a combination the project solved, so the shared history does not take it.
func TestRecordSharedUsageSkipsALaunchThatIgnoredTheProject(t *testing.T) {
	root := t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	launch := func(noProject bool) {
		plan := &RunPlan{Options: RunOptions{ScriptName: "igv", NoProject: noProject}}
		recordSharedUsage(root, plan, []string{"a/b/1"})
	}
	launch(true)
	if got, _ := ListReusable(root, "igv", ".", nil, ""); len(got) != 0 {
		t.Fatalf("a no-project launch was recorded: %+v", got)
	}
	launch(false)
	if got, _ := ListReusable(root, "igv", ".", nil, ""); len(got) != 1 {
		t.Fatalf("a launch in the project was not recorded: %+v", got)
	}
}
