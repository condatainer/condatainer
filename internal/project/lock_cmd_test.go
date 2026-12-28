package project

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperhistory"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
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

func recordUsed(t *testing.T, root, helper, location string, required, overlays []string, slots map[string]string) {
	t.Helper()
	if err := helperhistory.RecordUsed(root, helper, location, required, overlays, slots); err != nil {
		t.Fatal(err)
	}
}

func assertHelperOverlays(t *testing.T, root string, l *lock.Lock, want ...HelperOverlay) {
	t.Helper()
	got, err := HelperOverlays(root, l)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, want, func(a, b HelperOverlay) bool { return reflect.DeepEqual(a, b) }) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// Required, added and slot overlays are listed with every helper that used them, pinned or not.
func TestHelperOverlays(t *testing.T) {
	installOverlays(t, "igv/2.19.8", "grch38/genome/gencode/49")
	root := projectRoot(t)
	recordUsed(t, root, "igv", ".", []string{"igv/2.19.8"}, nil, map[string]string{"genome": "grch38/genome/gencode/49"})
	recordUsed(t, root, "xfce4", ".", nil, []string{"igv/2.19.8", "../../scratch/test.sqf"}, nil)
	l := lock.New()
	l.Pins["grch38/genome/gencode/49"] = manualPinOf("provenance/a@000000000000")
	l.Pins["unused/1.0"] = manualPinOf("provenance/b@000000000000")
	assertHelperOverlays(t, root, l,
		HelperOverlay{Overlay: "grch38/genome/gencode/49", Helpers: []string{"igv"}, Pinned: true},
		HelperOverlay{Overlay: "igv/2.19.8", Helpers: []string{"igv", "xfce4"}},
	)
}

// A name with no distro is the overlay of the project's distro, and a pin answers for one that is not installed.
func TestHelperOverlaysAddsTheDistro(t *testing.T) {
	installOverlays(t, "ubuntu24/r-build-essential", "ubuntu24/rstudio-server/2026.12.1")
	settingstest.Override(t, "default_distro", "ubuntu24")
	root := projectRoot(t)
	recordUsed(t, root, "rstudio-server", ".", []string{"r-build-essential", "r/4.4.3", "rstudio-server"}, nil, nil)
	l := lock.New()
	l.Pins["ubuntu24/r/4.4.3"] = manualPinOf("provenance/a@000000000000")
	assertHelperOverlays(t, root, l,
		HelperOverlay{Overlay: "ubuntu24/r-build-essential", Helpers: []string{"rstudio-server"}},
		HelperOverlay{Overlay: "ubuntu24/r/4.4.3", Helpers: []string{"rstudio-server"}, Pinned: true},
	)
}

// A short name says the version does not matter, so only an installed name, or a file, is listed.
func TestHelperOverlaysLeavesShortNamesOut(t *testing.T) {
	installOverlays(t, "samtools/1.24")
	root := projectRoot(t)
	recordUsed(t, root, "rstudio-server", ".", []string{"samtools", "samtools/1", "samtools/1.24", "ref.sqf:ro"}, nil, nil)
	helpers := []string{"rstudio-server"}
	assertHelperOverlays(t, root, lock.New(),
		HelperOverlay{Overlay: lock.PathPrefix + "ref.sqf", Helpers: helpers},
		HelperOverlay{Overlay: "samtools/1.24", Helpers: helpers},
	)
}

// The environment of a folder a helper ran in is listed, both the writable .img and the env.sqf under it.
func TestHelperOverlaysListsTheEnvironment(t *testing.T) {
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
	recordUsed(t, root, "jupyter", ".", nil, nil, nil)
	recordUsed(t, root, "jupyter", "steps", nil, []string{"extra.img"}, nil)
	helpers := []string{"jupyter"}
	assertHelperOverlays(t, root, lock.New(),
		HelperOverlay{Overlay: lock.PathPrefix + "env.img", Helpers: helpers, Writable: true},
		HelperOverlay{Overlay: lock.PathPrefix + "env.sqf", Helpers: helpers},
		HelperOverlay{Overlay: lock.PathPrefix + "steps/extra.img", Helpers: helpers, Writable: true},
	)
}
