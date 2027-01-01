package container

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
	"github.com/condatainer/condatainer/internal/utils"
)

// An overlay that sets PATH keeps its other variables, and PATH is dropped with a warning that names where it is set.
func TestOverlayPathIsIgnoredWithAWarning(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(img+".env", []byte("REF=/data\nPATH=/x  ## extra tools\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, overlay, where string) {
		t.Helper()
		configs, notes, diagnostics := CollectOverlayEnv([]string{overlay})
		if _, ok := configs["PATH"]; ok || configs["REF"] != "/data" {
			t.Errorf("configs = %v, want REF and no PATH", configs)
		}
		if _, ok := notes["PATH"]; ok {
			t.Errorf("notes = %v, want none for PATH", notes)
		}
		want := where + ", which is ignored"
		if !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return d.Level == "warn" && strings.Contains(d.Message, want) }) {
			t.Errorf("diagnostics = %v, want a warning with %q", diagnostics, want)
		}
	}

	t.Run("env.img", func(t *testing.T) { check(t, img+":ro", img+".env sets PATH") })
	t.Run("recorded", func(t *testing.T) {
		sqf := mounttest.Image(t, t.TempDir(), "grch38/genome", []meta.EnvVar{{Key: "REF", Value: "/data"}, {Key: "PATH", Value: "/x", Note: "extra tools"}})
		check(t, sqf, sqf+" records PATH")
	})
}

// A value is read as the .env writes it: quoted when it holds ##, blanks inside kept, spaces around = dropped.
func TestSidecarReadsQuotedValues(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	text := "A = has space  ## a note\nB=\"say ## hi\"\nC=' x '\nD={prefix}/d\n"
	if err := os.WriteFile(img+".env", []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	sidecar, problems, err := ReadEnvSidecar(img)
	vars := sidecar.Vars
	want := []meta.EnvVar{{Key: "A", Value: "has space", Note: "a note"}, {Key: "B", Value: "say ## hi"}, {Key: "C", Value: " x "}, {Key: "D", Value: "{prefix}/d"}}
	if err != nil || len(problems) > 0 || !slices.Equal(vars, want) {
		t.Errorf("vars = %+v, problems = %v, err = %v, want %+v", vars, problems, err, want)
	}
}

// A line that cannot be read is left out and warned of with its number, and the other variables stay.
func TestSidecarWarnsOfALineItCannotRead(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(img+".env", []byte("A=1\nMY VAR=2\nB=\"never closes\nC=3\nno equals\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	configs, _, diagnostics := CollectOverlayEnv([]string{img})
	if len(configs) != 2 || configs["A"] != "1" || configs["C"] != "3" {
		t.Errorf("configs = %v, want A and C", configs)
	}
	if len(diagnostics) != 1 || diagnostics[0].Level != "warn" {
		t.Fatalf("diagnostics = %v, want one warning", diagnostics)
	}
	for _, at := range []string{"Warnings in " + img + ".env:\n", img + ".env:2: ", img + ".env:3: ", img + ".env:5: "} {
		if !strings.Contains(diagnostics[0].Message, at) {
			t.Errorf("warning %q does not contain %q", diagnostics[0].Message, at)
		}
	}
}

// One #DESC: line describes the overlay, wherever it stands. Other comments are skipped, and a second one is a problem.
func TestSidecarReadsItsDescription(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	for _, c := range []struct {
		text, want string
		problems   int
	}{
		{"#DESC: R packages ## a note\n# TODO\n#NOTE: free text\nA=1\n", "R packages", 0},
		{"A=1\n#DESC: below\n", "below", 0},
		{"A=1\n", "", 0},
		{"#DESC: one\nA=1\n#DESC: two\n", "one", 1},
	} {
		writeSidecar(t, img, c.text)
		sidecar, problems, err := ReadEnvSidecar(img)
		if err != nil || sidecar.Description != c.want || len(problems) != c.problems || len(sidecar.Vars) != 1 {
			t.Errorf("%q: %+v, problems %v, err %v; want %q and %d problems", c.text, sidecar, problems, err, c.want, c.problems)
		}
		if description, _, _, _ := ResolveOverlayEnv(img); description != c.want {
			t.Errorf("%q: ResolveOverlayEnv describes %q, want %q", c.text, description, c.want)
		}
	}
}

func writeSidecar(t *testing.T, img, text string) {
	t.Helper()
	if err := os.WriteFile(img+".env", []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An unset line names one variable, with an optional note. Anything else on it is a problem, as is a name the file also sets.
func TestSidecarReadsUnsetLines(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	writeSidecar(t, img, "unset A\n  unset   B  ## why\nunset A\nunset=x\nunset\nunset A B\nunset A=1\nunset PATH\nunset 1X\nC=1\nunset C\nD=1\n")
	sidecar, problems, err := ReadEnvSidecar(img)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A", "B"}; !slices.Equal(sidecar.Unset, want) {
		t.Errorf("unset = %v, want %v", sidecar.Unset, want)
	}
	if want := []meta.EnvVar{{Key: "unset", Value: "x"}, {Key: "C", Value: "1"}, {Key: "D", Value: "1"}}; !slices.Equal(sidecar.Vars, want) {
		t.Errorf("vars = %+v, want %+v", sidecar.Vars, want)
	}
	var lines []int
	for _, err := range problems {
		var at *notation.Error
		if errors.As(err, &at) {
			lines = append(lines, at.Line)
		}
	}
	if want := []int{5, 6, 7, 8, 9, 11}; !slices.Equal(lines, want) {
		t.Errorf("problem lines = %v (%v), want %v", lines, problems, want)
	}
}

// An unset removes the snapshot's variable and its note. Another overlay's variable of that name stays, and a name the snapshot does not set warns.
func TestUnsetRemovesTheSnapshotsVariable(t *testing.T) {
	dir := t.TempDir()
	requireSquashfsTools(t)
	snapshot := filepath.Join(dir, "env.sqf")
	rt := envRuntime()
	rt.Env = []meta.EnvVar{{Key: "GOPATH", Value: "/snap/go", Note: "packages"}, {Key: "KEEP", Value: "1"}}
	packRuntimeSqf(t, snapshot, rt)
	app := mounttest.Image(t, dir, "grch38/genome", []meta.EnvVar{{Key: "GOPATH", Value: "/app/go"}})
	img := filepath.Join(dir, "env.img")
	writeSidecar(t, img, "unset GOPATH\nunset MISSING\n")

	configs, notes, diagnostics := CollectOverlayEnv([]string{app, snapshot, img})
	if configs["GOPATH"] != "/app/go" || configs["KEEP"] != "1" {
		t.Errorf("configs = %v, want the app's GOPATH and the snapshot's KEEP", configs)
	}
	if _, ok := notes["GOPATH"]; ok {
		t.Errorf("notes = %v, want the snapshot's note for GOPATH removed", notes)
	}
	for _, want := range []string{"GOPATH of " + filepath.Base(snapshot) + " is removed", "unsets MISSING, which the snapshot does not set"} {
		if !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return strings.Contains(d.Message, want) }) {
			t.Errorf("diagnostics = %v, want one with %q", diagnostics, want)
		}
	}

	configs, _, diagnostics = CollectOverlayEnv([]string{img})
	if len(configs) != 0 || !slices.ContainsFunc(diagnostics, func(d Diagnostic) bool { return strings.Contains(d.Message, "no snapshot is paired") }) {
		t.Errorf("configs = %v, diagnostics = %v, want a warning that no snapshot is paired", configs, diagnostics)
	}
}

// A variable is added to the .env once, and one the user or the paired snapshot sets or unsets stays as it is.
func TestAddEnvVarsKeepsWhatIsDecided(t *testing.T) {
	requireSquashfsTools(t)
	dir := t.TempDir()
	rt := envRuntime()
	rt.Env = []meta.EnvVar{{Key: "FROZEN", Value: "1"}}
	packRuntimeSqf(t, filepath.Join(dir, "env.sqf"), rt)
	img := filepath.Join(dir, "env.img")
	before := "# mine\nMINE=1\nunset GONE" // no line end, as an editor may leave it
	writeSidecar(t, img, before)

	vars := []meta.EnvVar{{Key: "FROZEN", Value: "2"}, {Key: "MINE", Value: "2"}, {Key: "GONE", Value: "2"}, {Key: "R_LIBS_USER", Value: "/cnt_pkg/R/%v", Note: "R packages"}}
	for _, want := range [][]meta.EnvVar{vars[3:], nil} {
		if added, err := AddEnvVars(img, vars); err != nil || !slices.Equal(added, want) {
			t.Errorf("added = %v, %v; want %v", added, err, want)
		}
	}
	if text, _ := os.ReadFile(img + ".env"); string(text) != before+"\nR_LIBS_USER=/cnt_pkg/R/%v  ## R packages\n" {
		t.Errorf(".env = %q", text)
	}

	fresh := filepath.Join(dir, "new.img")
	if added, err := AddEnvVars(fresh, vars[:1]); err != nil || len(added) != 1 || !utils.FileExists(fresh+".env") {
		t.Errorf("with no .env: added = %v, %v", added, err)
	}
}
