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

func TestBoundMicromamba(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CNT_LIBEXEC", dir)
	if got, err := boundMicromamba(); err == nil {
		t.Errorf("boundMicromamba() = %q without micromamba, want an error", got)
	}

	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "micromamba"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	const want = "/.condatainer/libexec/bin/micromamba"
	if got, err := boundMicromamba(); err != nil || got != want {
		t.Errorf("boundMicromamba() = (%q, %v), want %q", got, err, want)
	}
}

func TestReorderChannelBlock(t *testing.T) {
	priority := []string{"conda-forge", "bioconda"}

	t.Run("reorders to priority order", func(t *testing.T) {
		in := "name: base\nchannels:\n  - bioconda\n  - conda-forge\ndependencies:\n  - fastp=1.3.6\n"
		want := "name: base\nchannels:\n  - conda-forge\n  - bioconda\ndependencies:\n  - fastp=1.3.6\n"
		if got := string(reorderChannelBlock([]byte(in), priority)); got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("channel not in condarc is prepended (matches conda insert(0))", func(t *testing.T) {
		in := "channels:\n  - bioconda\n  - pytorch\n  - conda-forge\ndependencies:\n"
		want := "channels:\n  - pytorch\n  - conda-forge\n  - bioconda\ndependencies:\n"
		if got := string(reorderChannelBlock([]byte(in), priority)); got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("no channels block is unchanged", func(t *testing.T) {
		in := "@EXPLICIT\nhttps://conda.anaconda.org/conda-forge/linux-64/x.conda\n"
		if got := string(reorderChannelBlock([]byte(in), priority)); got != in {
			t.Errorf("expected unchanged, got:\n%s", got)
		}
	})

	t.Run("single channel is unchanged", func(t *testing.T) {
		in := "channels:\n  - conda-forge\ndependencies:\n"
		if got := string(reorderChannelBlock([]byte(in), priority)); got != in {
			t.Errorf("expected unchanged, got:\n%s", got)
		}
	})
}
