package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
)

// A prefix with or without the format's extension writes one file, and one with no file name is refused.
func TestExportPath(t *testing.T) {
	for _, tc := range []struct {
		prefix, ext, want string
	}{
		{"out/env", ".yml", "out/env.yml"},
		{"out/env.yml", ".yml", "out/env.yml"},
		{"out/env.txt", ".yml", "out/env.txt.yml"},
		{"out/env", ".txt", "out/env.txt"},
		{"out/.yml", ".yml", ""},
		{".yml", ".yml", ""},
		{"out/", ".yml", ""},
	} {
		got, err := exportPath(tc.prefix, tc.ext)
		if tc.want == "" {
			if err == nil {
				t.Errorf("exportPath(%q, %q) = %q, want an error", tc.prefix, tc.ext, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("exportPath(%q, %q) = (%q, %v), want %q", tc.prefix, tc.ext, got, err, tc.want)
		}
	}
}

func TestWriteExportReplacesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.yml")
	if err := os.WriteFile(path, []byte("a longer old export\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeExport(path, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new\n" {
		t.Errorf("the file holds %q (%v), want the new export", got, err)
	}
	if err := writeExport(filepath.Join(path, "x.yml"), nil); err == nil {
		t.Error("a file that cannot be made is not an error")
	}
}

// builtOverlay packs an overlay whose manifest says how it was built, with the two lists when it was built with Conda.
func builtOverlay(t *testing.T, buildType meta.BuildType) string {
	t.Helper()
	for _, bin := range []string{"mksquashfs", "unsquashfs"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not available")
		}
	}
	root := t.TempDir()
	dir := filepath.Join(root, meta.DirName)
	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion, Name: "tool/1.0", Type: artifact.TypeApp,
		BuildType: buildType, Platform: meta.NativePlatform(),
	}
	if buildType == meta.BuildTypeConda {
		manifest.Source.Files = []string{conda.ExplicitFileName, conda.EnvironmentFileName}
		if err := meta.StageBytes(dir, conda.ExplicitFileName, []byte("@CONDATAINER-EXPLICIT\nrecorded#abc\n")); err != nil {
			t.Fatal(err)
		}
		if err := meta.StageBytes(dir, conda.EnvironmentFileName, []byte("recorded: yml\n")); err != nil {
			t.Fatal(err)
		}
	} else {
		manifest.Source.Files = []string{meta.RecipeFileName}
	}
	if err := meta.StageManifest(dir, manifest); err != nil {
		t.Fatal(err)
	}
	// A recipe can make a Conda environment too.
	record := filepath.Join(root, "cnt/tool/1.0/conda-meta/python-3.12-0.json")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte(`{"name":"python","version":"3.12","channel":"conda-forge","subdir":"linux-64","url":"u"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sqf := filepath.Join(t.TempDir(), "tool--1.0.sqf")
	if out, err := exec.Command("mksquashfs", root, sqf, "-no-progress", "-noappend", "-quiet", "-no-xattrs").CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, out)
	}
	return sqf
}

func TestExportOfAModule(t *testing.T) {
	src, err := findExportSource(builtOverlay(t, meta.BuildTypeConda))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		format exportFormat
		want   string
	}{
		{exportFormat{}, "recorded: yml\n"},
		{exportFormat{explicit: true}, "@EXPLICIT\nrecorded#abc\n"},
		{exportFormat{explicit: true, noChecksums: true}, "@EXPLICIT\nrecorded\n"},
		{exportFormat{channelSubdir: true}, "channels:\n  - conda-forge\ndependencies:\n  - conda-forge/linux-64::python=3.12\n"},
	} {
		if got, err := src.write(t.Context(), tc.format); err != nil || string(got) != tc.want {
			t.Errorf("%+v: list = %q (%v), want %q", tc.format, got, err, tc.want)
		}
	}
}

func TestExportRefusesAnOverlayNotBuiltWithConda(t *testing.T) {
	_, err := findExportSource(builtOverlay(t, meta.BuildTypeScript))
	if err == nil || err.Error() != "tool/1.0 was not built with Conda, so it has no package list to export" {
		t.Errorf("error = %v", err)
	}
}
