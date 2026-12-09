package project

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperhistory"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
)

func TestClassifyOverlay(t *testing.T) {
	cases := []struct {
		name     string
		overlay  string
		location string
		wantKey  string
		wantOK   bool
	}{
		{"catalog name", "rstudio-server/4.4.3", ".", "rstudio-server/4.4.3", true},
		{"project-relative path at root", "overlays/combined.sqf", ".", lock.PathPrefix + "overlays/combined.sqf", true},
		{"project-relative path under a location", "combined.sqf", "steps1", lock.PathPrefix + "steps1/combined.sqf", true},
		{"writable img is never pinnable", "env.img", ".", "", false},
		{"absolute path is external", "/scratch/test.sqf", ".", "", false},
		{"escapes the root once joined", "../../scratch/test.sqf", ".", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			key, ok := classifyOverlay(c.overlay, c.location)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v", ok, c.wantOK)
			}
			if ok && key != c.wantKey {
				t.Fatalf("key = %q, want %q", key, c.wantKey)
			}
		})
	}
}

// UnpinnedHelperOverlays surfaces a recorded overlay with no matching pin,
// and drops it the moment a pin is added — never writing one itself.
func TestUnpinnedHelperOverlays(t *testing.T) {
	installOverlays(t, "rstudio-server/4.4.3")
	root := projectRoot(t)
	if err := helperhistory.RecordUsed(root, "rstudio-server", ".", nil, []string{"rstudio-server/4.4.3"}, nil); err != nil {
		t.Fatal(err)
	}

	l := lock.New()
	unpinned, err := UnpinnedHelperOverlays(root, l)
	if err != nil {
		t.Fatal(err)
	}
	if len(unpinned) != 1 || unpinned[0] != "rstudio-server/4.4.3" {
		t.Fatalf("unpinned = %v, want [rstudio-server/4.4.3]", unpinned)
	}

	l.Pins["rstudio-server/4.4.3"] = pinOf("provenance/ghost@000000000000")
	unpinned, err = UnpinnedHelperOverlays(root, l)
	if err != nil {
		t.Fatal(err)
	}
	if len(unpinned) != 0 {
		t.Fatalf("unpinned = %v, want none once pinned", unpinned)
	}
}

// An overlay a `-o` path recorded but that escapes the project root is
// never suggested — nothing could pin it either direction.
func TestUnpinnedHelperOverlaysExcludesExternalPaths(t *testing.T) {
	root := projectRoot(t)
	if err := helperhistory.RecordUsed(root, "rstudio-server", ".", nil, []string{"../../scratch/test.sqf"}, nil); err != nil {
		t.Fatal(err)
	}
	unpinned, err := UnpinnedHelperOverlays(root, lock.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(unpinned) != 0 {
		t.Fatalf("unpinned = %v, want none for an external path", unpinned)
	}
}

// ManualPinUsage names every helper recorded using a manual pin, whether it
// was a required or an added overlay, and reports
// a fact ("no recorded helper usage") rather than nothing for one with none
// — an absent list is not the same as "not manual".
func TestManualPinUsage(t *testing.T) {
	root := projectRoot(t)
	if err := helperhistory.RecordUsed(root, "rstudio-server", ".", []string{"build-essential"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := helperhistory.RecordUsed(root, "jupyterlab", ".", nil, []string{"build-essential"}, nil); err != nil {
		t.Fatal(err)
	}

	l := lock.New()
	l.Pins["build-essential"] = manualPinOf("provenance/a@000000000000")
	l.Pins["unrelated/1.0"] = manualPinOf("provenance/b@000000000000")
	// A #DEP:-derived (non-manual) pin never appears here at all.
	l.Pins["scripted/1.0"] = pinOf("provenance/c@000000000000")

	usage, err := ManualPinUsage(root, l)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := usage["scripted/1.0"]; ok {
		t.Fatalf("a non-manual pin must not appear in ManualPinUsage: %v", usage)
	}
	names := usage["build-essential"]
	if len(names) != 2 || names[0] != "jupyterlab" || names[1] != "rstudio-server" {
		t.Fatalf("build-essential usage = %v, want [jupyterlab rstudio-server]", names)
	}
	if got, ok := usage["unrelated/1.0"]; !ok || len(got) != 0 {
		t.Fatalf("unrelated/1.0 usage = %v, ok=%v, want present and empty (a fact, not an omission)", got, ok)
	}
}

// StatusAt never walks up to an ancestor project — the CLI's --project
// convention, unlike Status's ambient StandingAt walk-up.
func TestStatusAtDoesNotWalkUpToAnAncestor(t *testing.T) {
	root := projectRoot(t)
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o775); err != nil {
		t.Fatal(err)
	}

	if _, err := StatusAt(sub); err == nil {
		t.Fatal("StatusAt(sub) found the parent project; it must refuse instead")
	}
}

// StatusAt on the project's own root succeeds and reports it.
func TestStatusAtOnTheRootItself(t *testing.T) {
	root := projectRoot(t)
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	status, err := StatusAt(root)
	if err != nil {
		t.Fatal(err)
	}
	if !status.HasProject || status.Root != root {
		t.Fatalf("StatusAt(root) = %+v, want HasProject at %s", status, root)
	}
}

// An overlay a helper mounted through a slot is suggested for pinning, as any recorded overlay is.
func TestUnpinnedHelperOverlaysIncludesSlotOverlays(t *testing.T) {
	installOverlays(t, "grch38/genome/gencode/49")
	root := projectRoot(t)
	slots := map[string]string{"genome": "grch38/genome/gencode/49"}
	if err := helperhistory.RecordUsed(root, "igv", ".", nil, nil, slots); err != nil {
		t.Fatal(err)
	}
	unpinned, err := UnpinnedHelperOverlays(root, lock.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(unpinned) != 1 || unpinned[0] != "grch38/genome/gencode/49" {
		t.Fatalf("unpinned = %v, want the slot overlay", unpinned)
	}
}

// installOverlays makes names the installed set.
func installOverlays(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	prev := config.GlobalDataPaths.ImagesDirs
	config.GlobalDataPaths.ImagesDirs = []string{dir}
	t.Cleanup(func() { config.GlobalDataPaths.ImagesDirs = prev })
	for _, name := range names {
		mounttest.Image(t, dir, name, nil)
	}
}

// A short name says the version does not matter, so only an installed name, or a file, is suggested.
func TestUnpinnedHelperOverlaysLeavesShortNamesOut(t *testing.T) {
	installOverlays(t, "samtools/1.24")
	root := projectRoot(t)
	used := []string{"samtools", "samtools/1", "samtools/1.24", "rstudio-server", "ref.sqf:ro"}
	if err := helperhistory.RecordUsed(root, "rstudio-server", ".", used, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err := UnpinnedHelperOverlays(root, lock.New())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{lock.PathPrefix + "ref.sqf", "samtools/1.24"}; !slices.Equal(got, want) {
		t.Errorf("suggested = %v, want %v", got, want)
	}
}

// A writable environment is reported where a helper ran, and the frozen env.sqf under it is still suggested.
func TestWritableOverlaysAHelperUses(t *testing.T) {
	requireSquashfsTools(t)
	installOverlays(t)
	root := projectRoot(t)
	for _, name := range []string{"env.img", "env.sqf", "steps/extra.img"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
			t.Fatal(err)
		}
		if name == "env.sqf" {
			packEnvSqf(t, path)
		} else if err := os.WriteFile(path, nil, 0o664); err != nil {
			t.Fatal(err)
		}
	}
	if err := helperhistory.RecordUsed(root, "jupyter", ".", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := helperhistory.RecordUsed(root, "jupyter", "steps", nil, []string{"extra.img"}, nil); err != nil {
		t.Fatal(err)
	}

	writable, err := WritableOverlays(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"env.img", "steps/extra.img"}; !slices.Equal(writable, want) {
		t.Errorf("writable = %v, want %v", writable, want)
	}
	suggested, err := UnpinnedHelperOverlays(root, lock.New())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{lock.PathPrefix + "env.sqf"}; !slices.Equal(suggested, want) {
		t.Errorf("suggested = %v, want %v", suggested, want)
	}
}
