package cmd

import (
	"os"
	"path/filepath"
	"testing"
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
