package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build/recipe"
)

const (
	glibc  = "/lib64/ld-linux-x86-64.so.2"
	musl   = "/lib/ld-musl-x86_64.so.1"
	script = "#!/bin/sh\necho hi\n"
)

// elfFile is the smallest ELF file that names machine and, when loader is given, a loader at offset at.
func elfFile(t *testing.T, machine elf.Machine, loader string, at int) string {
	t.Helper()
	h := elf.Header64{Type: uint16(elf.ET_DYN), Machine: uint16(machine), Version: 1, Phoff: 64, Ehsize: 64, Phentsize: 56, Phnum: 1}
	copy(h.Ident[:], elf.ELFMAG+"\x02\x01\x01")
	p := elf.Prog64{Type: uint32(elf.PT_LOAD)}
	if loader != "" {
		p = elf.Prog64{Type: uint32(elf.PT_INTERP), Off: uint64(at), Filesz: uint64(len(loader) + 1)}
	}
	var b bytes.Buffer
	for _, v := range []any{h, p} {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	b.Write(make([]byte, max(0, at-b.Len())))
	b.WriteString(loader)
	b.WriteByte(0)
	return b.String()
}

// file is one member of a test archive. A name that ends in / is a folder.
type file struct {
	name string
	mode int64
	body string
	link string
}

func tarOf(t *testing.T, files []file) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}
		switch {
		case strings.HasSuffix(f.name, "/"):
			h.Typeflag = tar.TypeDir
		case f.link != "":
			h.Typeflag, h.Linkname = tar.TypeSymlink, f.link
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func write(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "download")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Each layout is recognized, and its script puts the programs in bin.
func TestLayouts(t *testing.T) {
	prog := elfFile(t, elf.EM_X86_64, glibc, 120)
	so := prog
	for _, c := range []struct {
		name     string
		files    []file
		want     Layout
		programs []string
		has      []string
	}{
		{"bin under a top folder", []file{
			{name: "app-1.0/", mode: 0o755}, {name: "app-1.0/bin/app", mode: 0o755, body: script},
			{name: "app-1.0/lib/node", mode: 0o755, body: prog},
		}, Layout{Kind: Prefix, Strip: 1}, []string{"app"}, []string{"lib/node"}},
		{"bin with no top folder", []file{
			{name: "bin/app", mode: 0o755, body: prog}, {name: "bin/tool", mode: 0o755, body: prog},
		}, Layout{Kind: Prefix}, []string{"app", "tool"}, nil},
		{"bin that links to the program", []file{
			{name: "app/bin/run", link: "../lib/run"}, {name: "app/lib/run", mode: 0o755, body: prog},
		}, Layout{Kind: Prefix, Strip: 1}, []string{"run"}, []string{"lib/run"}},
		{"paths that start with ./", []file{
			{name: "./", mode: 0o755}, {name: "./app-1.0/bin/app", mode: 0o755, body: prog}, {name: "./app-1.0/x", mode: 0o644, body: "\x00"},
		}, Layout{Kind: Prefix, Strip: 2}, []string{"app"}, []string{"x"}},
		{"one program with another name", []file{
			{name: "app-1.0-x86_64/rg", mode: 0o755, body: prog}, {name: "app-1.0-x86_64/doc/rg.1", mode: 0o644, body: "text"},
			{name: "app-1.0-x86_64/complete/rg", mode: 0o644, body: "text"},
		}, Layout{Kind: Single, Strip: 1, Member: "*/rg"}, []string{"rg"}, nil},
		{"one program and no folder", []file{
			{name: "app", mode: 0o755, body: prog}, {name: "LICENSE", mode: 0o644, body: "text"},
		}, Layout{Kind: Single, Member: "app"}, []string{"app"}, nil},
		{"one program named for its CPU", []file{
			{name: "top/codex-x86_64-linux", mode: 0o755, body: prog}, {name: "top/codex.md", mode: 0o644, body: "text"},
		}, Layout{Kind: Single, Member: "*/codex-*-linux", Rename: true}, []string{"app"}, nil},
		{"one program named for its CPU under ./", []file{
			{name: "./codex-x64", mode: 0o755, body: prog},
		}, Layout{Kind: Single, Member: "./codex-*", Rename: true}, []string{"app"}, nil},
		{"one program named for its CPU beside a file named like it", []file{
			{name: "codex-x64", mode: 0o755, body: prog}, {name: "codex-license", mode: 0o644, body: "text"},
		}, Layout{Kind: Single, Member: "codex-x64"}, []string{"codex-x64"}, nil},
		{"one program under ./", []file{
			{name: "./top/dist/my app", mode: 0o755, body: prog},
		}, Layout{Kind: Single, Strip: 3, Member: "./*/dist/my app"}, []string{"my app"}, nil},
		{"a flat folder", []file{
			{name: "top/app", mode: 0o755, body: script}, {name: "top/node", mode: 0o755, body: prog}, {name: "top/data", mode: 0o644, body: "\x00"},
		}, Layout{Kind: Folder, Strip: 1}, []string{"app", "node"}, []string{"bin/data"}},
		{"a program beside a shared library", []file{
			{name: "app", mode: 0o755, body: prog}, {name: "libx.so.1", mode: 0o755, body: so},
		}, Layout{Kind: Folder}, []string{"app"}, []string{"bin/libx.so.1"}},
		{"several programs, none with the app's name", []file{
			{name: "top/my index", mode: 0o755, body: prog}, {name: "top/map", mode: 0o755, body: prog},
			{name: "top/run.sh", mode: 0o755, body: script}, {name: "top/util/deep", mode: 0o755, body: prog},
			{name: "top/x.dll", mode: 0o755, body: "MZ\x00"}, {name: "top/pty.node", mode: 0o755, body: prog},
			{name: "top/LICENSE", mode: 0o644, body: "text"},
		}, Layout{Kind: Folder, Strip: 1}, []string{"map", "my index", "run.sh"}, []string{"bin/util/deep"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := write(t, gzipped(t, tarOf(t, c.files)))
			got, err := Inspect(context.Background(), path, "app-1.0-linux-x64.tar.gz", "app")
			if err != nil {
				t.Fatal(err)
			}
			if !got.Layout.Equal(c.want) || got.Arch != recipe.ArchAMD64 || !slices.Equal(got.Programs, c.programs) {
				t.Fatalf("got %+v, want %+v with %v", got, c.want, c.programs)
			}
			prefix := unpack(t, got.Layout, path)
			for _, name := range c.programs {
				if info, err := os.Stat(filepath.Join(prefix, "bin", name)); err != nil || info.Mode()&0o111 == 0 {
					t.Errorf("bin/%s is not a program: %v", name, err)
				}
			}
			for _, name := range c.has {
				if _, err := os.Stat(filepath.Join(prefix, name)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// unpack runs the script of l and returns the prefix it filled.
func unpack(t *testing.T, l Layout, path string) string {
	t.Helper()
	if out, err := exec.Command("tar", "--version").Output(); err != nil || !bytes.Contains(out, []byte("GNU tar")) {
		t.Skip("needs GNU tar")
	}
	prefix := t.TempDir()
	cmd := exec.Command("bash", "-euo", "pipefail", "-c", l.Script("app"))
	cmd.Env = append(os.Environ(), "CNT_BUILD_PREFIX="+prefix, "CNT_BUILD_INPUT_"+Input+"="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s\n%s", err, out, l.Script("app"))
	}
	return prefix
}

// Chosen programs are the only ones in bin, and the rest is kept beside them.
func TestChosenPrograms(t *testing.T) {
	prog := elfFile(t, elf.EM_X86_64, glibc, 120)
	top := func(names ...string) string {
		var files []file
		for _, name := range names {
			body := prog
			if strings.HasSuffix(name, ".sh") {
				body = script
			}
			files = append(files, file{name: "top/" + name, mode: 0o755, body: body})
		}
		return write(t, gzipped(t, tarOf(t, files)))
	}
	for _, c := range []struct {
		name, path string
		bin        []string
		want       Layout
		err        error
	}{
		{"two of many", top("app", "my tool", "node", "rg"), []string{"my tool", "app"}, Layout{Kind: Linked, Strip: 1, Links: []string{"app", "my tool"}}, nil},
		{"three", top("a", "b", "c", "d"), []string{"a", "b", "c"}, Layout{Kind: Linked, Strip: 1, Links: []string{"a", "b", "c"}}, nil},
		{"a script among scripts", top("run.sh", "other.sh"), []string{"run.sh"}, Layout{Kind: Linked, Strip: 1, Links: []string{"run.sh"}}, nil},
		{"the only one", top("rg"), []string{"rg"}, Layout{Kind: Single, Strip: 1, Member: "*/rg"}, nil},
		{"a pattern and a name", top("cur-a", "cur-b", "cur.so", "rg", "node"), []string{"cur*", "rg", "cur-a"},
			Layout{Kind: Linked, Strip: 1, Links: []string{"cur-a", "cur-b", "rg"}}, nil},
		{"a pattern among scripts", top("run.sh", "other.sh"), []string{"r*"}, Layout{Kind: Linked, Strip: 1, Links: []string{"run.sh"}}, nil},
		{"a pattern that fits nothing", top("a", "b", "c.so"), []string{"c*"}, Layout{}, ErrChoice},
		{"a pattern that is not one", top("a", "b"), []string{"[a"}, Layout{}, ErrChoice},
		{"one that is not there", top("a", "b"), []string{"c"}, Layout{}, ErrChoice},
		{"another than the only one", top("rg"), []string{"app"}, Layout{}, ErrChoice},
		{"an archive with bin", top("bin/app"), []string{"app"}, Layout{}, ErrChoice},
		{"a bare program", write(t, []byte(prog)), []string{"app"}, Layout{}, ErrChoice},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Inspect(context.Background(), c.path, "app", "app", c.bin...)
			if !errors.Is(err, c.err) || !got.Layout.Equal(c.want) {
				t.Fatalf("got %+v, %v; want %+v, %v", got, err, c.want, c.err)
			}
			if err != nil {
				return
			}
			files, err := filepath.Glob(filepath.Join(unpack(t, got.Layout, c.path), "bin", "*"))
			if err != nil || len(files) != max(1, len(c.want.Links)) {
				t.Fatalf("bin holds %q, %v", files, err)
			}
			for _, f := range files {
				if info, err := os.Stat(f); err != nil || info.Mode()&0o111 == 0 || !slices.Contains(got.Programs, filepath.Base(f)) {
					t.Errorf("%s: %v", f, err)
				}
			}
		})
	}
}

func TestBareProgram(t *testing.T) {
	for name, body := range map[string]string{
		"app-linux-amd64": elfFile(t, elf.EM_X86_64, "", 120),
		"app":             script,
	} {
		path := write(t, []byte(body))
		got, err := Inspect(context.Background(), path, name, "app")
		if err != nil || !got.Layout.Equal(Layout{Kind: Bare}) || got.Arch != ReadName(name).Arch {
			t.Fatalf("%s: got %+v, %v", name, got, err)
		}
		if _, err := os.Stat(filepath.Join(unpack(t, got.Layout, path), "bin", "app")); err != nil {
			t.Error(err)
		}
	}
}

func TestTarXZ(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("needs xz")
	}
	cmd := exec.Command("xz", "-c")
	cmd.Stdin = bytes.NewReader(tarOf(t, []file{{name: "x/bin/app", mode: 0o755, body: script}}))
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Inspect(context.Background(), write(t, data), "app.tar.xz", "app")
	if err != nil || got.Layout.Kind != Prefix || got.Arch != "" {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := Inspect(context.Background(), write(t, data[:len(data)-20]), "app.tar.xz", "app"); err == nil {
		t.Error("a cut .tar.xz is accepted")
	}
}

// git archive writes the commit in a global header, which is no file of the archive.
func TestAGitArchiveIsRead(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	body := elfFile(t, elf.EM_X86_64, glibc, 120)
	for _, h := range []*tar.Header{
		{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "0123"}},
		{Typeflag: tar.TypeReg, Name: "p/bin/app", Mode: 0o755, Size: int64(len(body))},
	} {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Inspect(context.Background(), write(t, gzipped(t, b.Bytes())), "app.tar.gz", "app")
	if err != nil || !slices.Equal(got.Programs, []string{"app"}) {
		t.Errorf("got %+v, %v; want app", got, err)
	}
}

func TestRefused(t *testing.T) {
	amd64 := elfFile(t, elf.EM_X86_64, glibc, 120)
	pack := func(files ...file) string { return string(gzipped(t, tarOf(t, files))) }
	in := func(body string) string { return pack(file{name: "bin/app", mode: 0o755, body: body}) }
	freebsd := []byte(amd64)
	freebsd[elf.EI_OSABI] = byte(elf.ELFOSABI_FREEBSD)
	appImage := []byte(amd64)
	copy(appImage[8:], "AI\x02")

	for _, c := range []struct {
		name, file, body string
		want             error
	}{
		{"web page", "app.tar.gz", "<!DOCTYPE html>", ErrNotApp},
		{"empty file", "app", "", ErrNotApp},
		{"cut program", "app", amd64[:70], ErrNotApp},
		{"zip", "app.zip", "PK\x03\x04", ErrType},
		{"gzip with no tar", "app.gz", string(gzipped(t, []byte("text"))), ErrType},
		{"AppImage", "app", string(appImage), ErrType},
		{"macOS by name", "app-darwin-arm64.tar.gz", in(script), ErrSystem},
		{"macOS by content", "app.tar.gz", in("\xcf\xfa\xed\xfe"), ErrSystem},
		{"FreeBSD by content", "app.tar.gz", in(string(freebsd)), ErrSystem},
		{"other CPU by name", "app-linux-armv7.tar.gz", in(script), ErrCPU},
		{"other CPU by content", "app.tar.gz", in(elfFile(t, elf.EM_RISCV, "", 120)), ErrCPU},
		{"name and program differ", "app-linux-arm64.tar.gz", in(amd64), ErrCPU},
		{"two CPUs", "app.tar.gz", pack(file{name: "bin/a", mode: 0o755, body: amd64},
			file{name: "bin/b", mode: 0o755, body: elfFile(t, elf.EM_AARCH64, "", 120)}), ErrCPU},
		{"musl loader", "app.tar.gz", in(elfFile(t, elf.EM_X86_64, musl, 120)), ErrMusl},
		{"musl loader far in the file", "app.tar.gz", in(elfFile(t, elf.EM_X86_64, musl, 100_000)), ErrMusl},
		{"program deep in folders", "app.tar.gz", pack(file{name: "p/vendor/x64/app/app", mode: 0o755, body: amd64},
			file{name: "p/vendor/x64/rg", mode: 0o755, body: amd64}), ErrLayout},
		{"source archive", "app.tar.gz", pack(file{name: "p/configure", mode: 0o755, body: script},
			file{name: "p/main.c", mode: 0o644, body: "text"}), ErrLayout},
		{"source archive with several scripts", "app.tar.gz", pack(file{name: "p/configure", mode: 0o755, body: script},
			file{name: "p/install-sh", mode: 0o755, body: script}), ErrLayout},
		{"macOS programs in a folder", "app.tar.gz", pack(file{name: "p/a", mode: 0o755, body: "\xcf\xfa\xed\xfe"},
			file{name: "p/b", mode: 0o755, body: "\xcf\xfa\xed\xfe"}), ErrSystem},
		{"the app cannot run and another can", "app.tar.gz", pack(file{name: "p/app", mode: 0o755, body: elfFile(t, elf.EM_X86_64, musl, 120)},
			file{name: "p/b", mode: 0o755, body: amd64}), ErrMusl},
		{"path outside", "app.tar.gz", pack(file{name: "../bin/app", mode: 0o755, body: amd64}), ErrLayout},
		{"empty archive", "app.tar.gz", pack(), ErrLayout},
	} {
		if got, err := Inspect(context.Background(), write(t, []byte(c.body)), c.file, "app"); !errors.Is(err, c.want) {
			t.Errorf("%s: got %+v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

// A layout that is not recognized still gives the CPU the name says.
func TestUnknownLayoutKeepsArch(t *testing.T) {
	path := write(t, gzipped(t, tarOf(t, []file{{name: "a/README", mode: 0o644, body: "text"}})))
	got, err := Inspect(context.Background(), path, "app-linux-arm64.tar.gz", "app")
	if !errors.Is(err, ErrLayout) || got.Arch != recipe.ArchARM64 {
		t.Errorf("got %+v, %v", got, err)
	}
}
