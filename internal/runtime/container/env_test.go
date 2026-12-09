package container

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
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
	vars, problems, err := ReadEnvSidecar(img)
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
	for _, at := range []string{"env:2:", "env:3:", "env:5:"} {
		if !strings.Contains(diagnostics[0].Message, at) {
			t.Errorf("warning %q does not name line %s", diagnostics[0].Message, at)
		}
	}
}
