// Package archive reads the archive or the program an app ships as, and works out how a build unpacks it.
package archive

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrNotApp reports a file that is neither an archive nor a program.
	ErrNotApp = errors.New("not an archive or a program")
	// ErrType reports an archive of a type that is not read.
	ErrType = errors.New("archive type is not supported")
	// ErrLayout reports an archive whose layout is not recognized.
	ErrLayout = errors.New("archive layout is not recognized")
	// ErrChoice reports a program that was chosen for bin and cannot be.
	ErrChoice = errors.New("program cannot be chosen")
	// ErrSystem reports a program for a system other than Linux.
	ErrSystem = errors.New("not a Linux program")
	// ErrCPU reports a program for a CPU no recipe is built for, or for another one than its file name says.
	ErrCPU = errors.New("program is for another CPU")
	// ErrMusl reports a program that needs the musl loader, which the container root does not have.
	ErrMusl = errors.New("program needs the musl C library")
)

// Found is what an archive or a program turned out to be.
type Found struct {
	Layout Layout
	// Arch is the CPU of the programs, else the one the file name says. It is empty when neither does, as for a script.
	Arch recipe.Arch
	// Programs are the names the app has in bin, sorted.
	Programs []string
	// Renamed is the name in the archive of a program that takes the app's name instead. It is empty when none does.
	Renamed string
}

// Inspect reads the file at file, whose name upstream is name, as the app called app.
// bin names the programs to have in bin, by name or by a pattern such as cursor*, and every other file stays out of it. With none, all of them are there.
// With ErrLayout, Found still holds the architecture the name says. Every other error leaves it empty.
func Inspect(ctx context.Context, file, name, app string, bin ...string) (Found, error) {
	said := ReadName(name)
	if err := said.check(name); err != nil {
		return Found{}, err
	}

	layout, programs, err := read(ctx, file, app, bin)
	if errors.Is(err, ErrLayout) {
		return Found{Arch: said.Arch}, fmt.Errorf("%s: %w", name, err)
	}
	if err != nil {
		return Found{}, fmt.Errorf("%s: %w", name, err)
	}
	found := Found{Layout: layout, Arch: said.Arch, Programs: slices.Sorted(maps.Keys(programs))}
	if layout.Rename {
		found.Renamed = path.Base(programs[app].name)
	}
	var arch recipe.Arch
	for _, base := range found.Programs {
		p := programs[base].program
		if err := p.check(base); err != nil {
			return Found{}, fmt.Errorf("%s: %w", name, err)
		}
		switch {
		case p.arch == "":
		case arch != "" && p.arch != arch:
			return Found{}, utils.Refuse(ErrCPU, "%s holds programs for %s and %s", name, arch, p.arch)
		case said.Arch != "" && p.arch != said.Arch:
			return Found{}, utils.Refuse(ErrCPU, "%s has %s in its name, but %s in it is for %s", name, said.Arch, base, p.arch)
		default:
			arch = p.arch
		}
	}
	if arch != "" {
		found.Arch = arch
	}
	return found, nil
}

// CheckHead refuses a file by its first bytes: one that is no archive or program, or an archive of another type. It unpacks nothing.
func CheckHead(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	head := make([]byte, len(xzMagic))
	n, err := io.ReadFull(f, head)
	f.Close() //nolint:errcheck
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	if head = head[:n]; bytes.HasPrefix(head, gzipMagic) || bytes.HasPrefix(head, xzMagic) {
		return nil
	}
	_, _, err = read(context.Background(), file, "app", nil)
	return err
}

// The first bytes of the compressed files that are read.
var (
	gzipMagic = []byte("\x1f\x8b")
	xzMagic   = []byte("\xfd7zXZ\x00")
)

// read tells an archive from a program by the first bytes of file, and finds its layout.
func read(ctx context.Context, file, app string, bin []string) (Layout, map[string]entry, error) {
	f, err := os.Open(file)
	if err != nil {
		return Layout{}, nil, err
	}
	defer f.Close() //nolint:errcheck
	r := bufio.NewReaderSize(f, headSize)
	head, err := r.Peek(headSize)
	if err != nil && !errors.Is(err, io.EOF) {
		return Layout{}, nil, err
	}

	var list listing
	switch {
	case bytes.HasPrefix(head, gzipMagic):
		z, err := gzip.NewReader(r)
		if err != nil {
			return Layout{}, nil, err
		}
		if list, err = readTar(ctx, z); err != nil {
			return Layout{}, nil, err
		}
	case bytes.HasPrefix(head, xzMagic):
		if list, err = readXZ(ctx, r); err != nil {
			return Layout{}, nil, err
		}
	default:
		if other := otherArchive(head); other != "" {
			return Layout{}, nil, utils.Refuse(ErrType, "it is a %s file; only .tar.gz and .tar.xz are supported", other)
		}
		p, err := readProgram(r)
		if err != nil {
			return Layout{}, nil, err
		}
		if p.kind == kindText || p.kind == kindData {
			if isWebPage(head) {
				return Layout{}, nil, utils.Refuse(ErrNotApp, "it is a web page, not an archive or a program")
			}
			return Layout{}, nil, ErrNotApp
		}
		if len(bin) > 0 {
			return Layout{}, nil, utils.Refuse(ErrChoice, "it is a single program, so --bin has nothing to choose from")
		}
		return Layout{Kind: Bare}, map[string]entry{app: {name: app, executable: true, program: p}}, nil
	}
	return list.layout(app, bin)
}

// isWebPage reports whether head opens an HTML page, as a login page does.
func isWebPage(head []byte) bool {
	start := bytes.ToLower(head[:min(len(head), 1024)])
	return bytes.Contains(start, []byte("<!doctype html")) || bytes.Contains(start, []byte("<html"))
}

// otherArchive names the archive type head opens, among those that are not read.
func otherArchive(head []byte) string {
	for magic, name := range map[string]string{
		"\x28\xb5\x2f\xfd": "zstd", "BZh": "bzip2", "PK\x03\x04": "zip", "7z\xbc\xaf\x27\x1c": "7z",
		"!<arch>\n": ".deb", "\xed\xab\xee\xdb": ".rpm",
	} {
		if bytes.HasPrefix(head, []byte(magic)) {
			return name
		}
	}
	if len(head) > 262 && string(head[257:262]) == "ustar" {
		return "plain .tar"
	}
	return ""
}

// readXZ lists a .tar.xz through the xz program.
func readXZ(ctx context.Context, r io.Reader) (listing, error) {
	bin, err := exec.LookPath("xz")
	if err != nil {
		return listing{}, fmt.Errorf("reading a .tar.xz file needs xz: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-dc")
	cmd.Stdin = r
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return listing{}, err
	}
	if err := cmd.Start(); err != nil {
		return listing{}, err
	}
	list, err := readTar(ctx, out)
	if err != nil {
		cancel()
		_ = cmd.Wait()
		if text := strings.TrimSpace(stderr.String()); text != "" {
			return listing{}, fmt.Errorf("%w: %s", err, text)
		}
		return listing{}, err
	}
	if err := cmd.Wait(); err != nil {
		return listing{}, fmt.Errorf("xz: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return list, nil
}

// readTar lists the files of a tar stream, to its end so a damaged archive is refused.
func readTar(ctx context.Context, r io.Reader) (listing, error) {
	list := listing{entries: map[string]entry{}}
	var dotted, plain bool
	t := tar.NewReader(r)
	buf := bufio.NewReaderSize(nil, headSize)
	for first := true; ; first = false {
		if err := ctx.Err(); err != nil {
			return list, err
		}
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if first && (errors.Is(err, tar.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF)) {
			return list, utils.Refuse(ErrType, "it is a compressed file, but not a tar archive")
		}
		if err != nil {
			return list, fmt.Errorf("the archive is damaged: %w", err)
		}
		// git archive starts its files with a global header, which holds the commit.
		if h.Typeflag == tar.TypeDir || h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name := path.Clean(h.Name)
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return list, utils.Refuse(ErrLayout, "it holds %q, a path outside its own folder", h.Name)
		}
		if strings.HasPrefix(h.Name, "./") {
			dotted = true
		} else {
			plain = true
		}
		e := entry{name: name}
		switch h.Typeflag {
		case tar.TypeSymlink:
			e.link = path.Join(path.Dir(name), h.Linkname)
			if path.IsAbs(h.Linkname) {
				e.link = h.Linkname
			}
		case tar.TypeLink:
			e.link = path.Clean(h.Linkname)
		case tar.TypeReg:
			e.executable = h.Mode&0o111 != 0
			buf.Reset(t)
			if e.program, err = readProgram(buf); err != nil {
				return list, fmt.Errorf("the archive is damaged: %w", err)
			}
		default:
			return list, utils.Refuse(ErrLayout, "it holds %q, which is not a file, a folder or a link", h.Name)
		}
		list.entries[name] = e
	}
	if dotted && plain {
		return list, utils.Refuse(ErrLayout, "only some of its paths start with ./")
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return list, fmt.Errorf("the archive is damaged: %w", err)
	}
	list.dotted = dotted
	return list, nil
}
