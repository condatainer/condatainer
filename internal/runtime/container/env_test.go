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
