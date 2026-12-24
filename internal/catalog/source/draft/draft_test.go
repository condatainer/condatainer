package draft

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/catalog/source"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
)

// program is a small ELF file for machine, which asks for loader when one is given.
func program(t *testing.T, machine elf.Machine, loader string) string {
	t.Helper()
	h := elf.Header64{Type: uint16(elf.ET_DYN), Machine: uint16(machine), Version: 1, Phoff: 64, Ehsize: 64, Phentsize: 56, Phnum: 1}
	copy(h.Ident[:], elf.ELFMAG+"\x02\x01\x01")
	p := elf.Prog64{Type: uint32(elf.PT_LOAD)}
	if loader != "" {
		p = elf.Prog64{Type: uint32(elf.PT_INTERP), Off: 120, Filesz: uint64(len(loader))}
	}
	var b bytes.Buffer
	if err := errors.Join(binary.Write(&b, binary.LittleEndian, h), binary.Write(&b, binary.LittleEndian, p)); err != nil {
		t.Fatal(err)
	}
	return b.String() + loader
}

// tarGz is an archive that holds body under each of names.
func tarGz(t *testing.T, body string, names ...string) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, name := range names {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// draftOf drafts app from a release tagged tag that holds files, by name.
func draftOf(t *testing.T, tag string, files map[string]string, bin ...string) (Draft, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/app/releases/latest" {
			http.NotFound(w, r)
			return
		}
		var assets []map[string]string
		for name := range files {
			assets = append(assets, map[string]string{"name": name, "browser_download_url": "https://github.com/o/app/releases/download/" + tag + "/" + name})
		}
		json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "assets": assets}) //nolint:errcheck
	}))
	defer srv.Close()
	c := upstream.New()
	c.GitHub, c.Waits = srv.URL, nil
	return GitHub(t.Context(), c, Project{Repo: "o/app"}, Options{
		Name: "app", Bin: bin, Dir: t.TempDir(),
		Download: func(_ context.Context, a upstream.Asset, path string) error {
			return os.WriteFile(path, []byte(files[a.Name]), 0o644)
		},
	})
}

// check runs a source's own checks on the recipe.
func check(t *testing.T, text string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recipes", "app-template")
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
		t.Fatal(err)
	}
	linted, err := source.Lint([]string{path}, source.KindBuild, source.LevelDeprecated)
	if err != nil || len(linted.Findings) > 0 {
		t.Errorf("lint: %v, %v\n%s", err, linted.Findings, text)
	}
	formatted, err := source.Format([]string{path}, source.KindBuild, true)
	if err != nil || len(formatted.Changed) > 0 || len(formatted.Findings) > 0 {
		t.Errorf("format: %v, %+v\n%s", err, formatted, text)
	}
	updates, err := source.CheckUpdates([]string{path}, source.KindBuild)
	if err != nil || updates.Errors() > 0 || updates.Lines != 1 {
		t.Errorf("update --check: %v, %+v\n%s", err, updates, text)
	}
}

func TestDraft(t *testing.T) {
	const loader = "/lib/ld-musl-x86_64.so.1"
	amd, arm := program(t, elf.EM_X86_64, ""), program(t, elf.EM_AARCH64, "")
	for _, c := range []struct {
		name  string
		files map[string]string
		bin   []string
		// has are lines of the recipe, not is text it does not hold, and warns is a part of its one warning.
		has   []string
		not   string
		warns string
	}{
		{"both CPUs", map[string]string{
			"app-1.2.3-linux-x64.tar.gz": tarGz(t, amd, "app-1.2.3/bin/app"), "app-1.2.3-linux-arm64.tar.gz": tarGz(t, arm, "app-1.2.3/bin/app"),
		}, nil, []string{
			"#TARGET: app/{{version}}",
			"#INPUT: pkg arch=amd64 url=https://github.com/o/app/releases/download/v{{version}}/app-{{version}}-linux-x64.tar.gz",
			"#INPUT: pkg arch=arm64 url=https://github.com/o/app/releases/download/v{{version}}/app-{{version}}-linux-arm64.tar.gz",
			"#AUTOUPDATE: ph.version source=github query=o/app regex=@semver min=1.2.3",
		}, "", ""},
		{"a musl build that needs its loader", map[string]string{
			"app-linux-musl-x64.tar.gz": tarGz(t, program(t, elf.EM_X86_64, loader), "app"), "app-linux-x64.tar.gz": tarGz(t, amd, "app"),
			"app-linux-arm64.tar.gz": tarGz(t, arm, "app"),
		}, nil, []string{"arch=amd64 url=https://github.com/o/app/releases/download/v{{version}}/app-linux-x64.tar.gz", "app-linux-arm64.tar.gz"}, "musl", ""},
		{"another layout for arm64", map[string]string{
			"app-linux-x64.tar.gz": tarGz(t, amd, "app"), "app-linux-arm64.tar.gz": tarGz(t, arm, "bin/app"),
		}, nil, nil, "arm64", "laid out in another way"},
		{"an arm64 file that is not one", map[string]string{
			"app-linux-x64.tar.gz": tarGz(t, amd, "app"), "app-linux-arm64.tar.gz": tarGz(t, amd, "app"),
		}, nil, nil, "arm64", "has arm64 in its name"},
		{"a script", map[string]string{"app": "#!/bin/sh\n"}, nil, []string{"arch=amd64"}, "arm64", "does not say its CPU"},
		{"a layout that is not recognized", map[string]string{
			"app-linux-x64.tar.gz": tarGz(t, amd, "a/b/c", "a/d/e"), "app-linux-arm64.tar.gz": tarGz(t, arm, "a/b/c", "a/d/e"),
		}, nil, []string{"# TODO:", "arch=arm64", "--strip-components=1"}, "", "not recognized"},
		{"chosen programs", map[string]string{
			"app-linux-x64.tar.gz": tarGz(t, amd, "app", "tool"), "app-linux-arm64.tar.gz": tarGz(t, arm, "app", "tool"),
		}, []string{"t*"}, []string{"ln -s ../lib/app/tool ", "arch=arm64"}, "", ""},
		{"a program named for its CPU", map[string]string{
			"app-linux-x64.tar.gz": tarGz(t, amd, "app-1.2.3-x86_64"), "app-linux-arm64.tar.gz": tarGz(t, arm, "app-1.2.3-arm64"),
		}, nil, []string{"arch=arm64", "renamed to app", "'app-{{version}}-*'"}, "", ""},
		{"a version inside the archive", map[string]string{
			"app-linux-x64.tar.gz": tarGz(t, amd, "app-1.2.3"), "app-linux-arm64.tar.gz": tarGz(t, arm, "app-1.2.3"),
		}, nil, []string{"--no-same-owner app-{{version}}"}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, err := draftOf(t, "v1.2.3", c.files, c.bin...)
			if err != nil {
				t.Fatal(err)
			}
			check(t, d.Text)
			for _, want := range c.has {
				if !strings.Contains(d.Text, want) {
					t.Errorf("no %q in\n%s", want, d.Text)
				}
			}
			if c.not != "" && strings.Contains(d.Text, c.not) {
				t.Errorf("%q in\n%s", c.not, d.Text)
			}
			said := strings.Join(d.Warnings, "\n")
			if (said == "") != (c.warns == "") || !strings.Contains(said, c.warns) {
				t.Errorf("warnings = %q, want %q", said, c.warns)
			}
		})
	}
}

func TestDraftRefuses(t *testing.T) {
	amd := program(t, elf.EM_X86_64, "")
	if _, err := draftOf(t, "nightly", map[string]string{"app-linux-x64": amd}); !errors.Is(err, ErrVersion) {
		t.Errorf("a tag with no version: %v", err)
	}
	if _, err := draftOf(t, "v1.2.3", map[string]string{"app-linux-x64": program(t, elf.EM_X86_64, "/lib/ld-musl-x86_64.so.1")}); !errors.Is(err, archive.ErrMusl) {
		t.Errorf("only a musl build: %v", err)
	}
	if _, err := draftOf(t, "v1.2.3", map[string]string{"app-linux-x64.tar.gz": tarGz(t, amd, "a", "b")}, "c"); !errors.Is(err, archive.ErrChoice) {
		t.Errorf("a program that is not there: %v", err)
	}
}

func TestTarget(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"source/recipes", "helpers-only/helpers", "plain"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{
		"source": "source/recipes/app-template", "source/recipes": "source/recipes/app-template",
		"helpers-only": "helpers-only/recipes/app-template", "plain": "plain/app-template",
	} {
		if got, err := Target(filepath.Join(root, dir), "app"); err != nil || got != filepath.Join(root, want) {
			t.Errorf("Target(%s) = %s, %v; want %s", dir, got, err, want)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "plain", "app-template"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Target(filepath.Join(root, "plain"), "app"); !errors.Is(err, ErrExists) {
		t.Errorf("a recipe that is there: %v", err)
	}
	if _, err := Target(filepath.Join(root, "none"), "app"); err == nil {
		t.Error("a folder that is not there is accepted")
	}
}
