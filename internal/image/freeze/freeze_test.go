package freeze

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/toolpath"
)

// hostTool returns where a tool the test runs lives, found as a freeze finds
// it: libexec first, then PATH. It skips the test when the tool is absent.
func hostTool(t *testing.T, name string) string {
	t.Helper()
	path, err := toolpath.Resolve(name)
	if err != nil {
		t.Skipf("%s not available: %v", name, err)
	}
	return path
}

// requireTools skips when the ext3 toolchain, fuse2fs or an apptainer to run the job is absent, which is the
// case on a machine that could not run a freeze either.
func requireTools(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"debugfs", "mke2fs", "dd", "fuse2fs"} {
		hostTool(t, bin)
	}
	requireJob(t)
}

// requireSquashfs skips when a pack could not run or its archive could not be read back.
func requireSquashfs(t *testing.T) {
	t.Helper()
	hostTool(t, "mksquashfs")
	hostTool(t, "unsquashfs")
}

// newImage builds an overlay image and runs script through debugfs to populate
// upper/. Building the payload with debugfs rather than through a container
// keeps the test hermetic: no apptainer, no base image, no privilege.
func newImage(t *testing.T, script string) string {
	t.Helper()
	requireTools(t)
	path := filepath.Join(t.TempDir(), "overlay.img")

	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(hostTool(t, name), args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
	run("dd", "if=/dev/zero", "of="+path, "bs=1M", "count=0", "seek=16", "status=none")
	run("mke2fs", "-q", "-t", "ext3", "-F", path)

	cmd := exec.Command(hostTool(t, "debugfs"), "-w", path)
	cmd.Stdin = strings.NewReader("mkdir upper\nmkdir work\n" + script + "\nquit\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v\n%s", err, out)
	}
	return path
}

// writeInto stages a file and links it into the image at dir.
func writeInto(t *testing.T, img, dir, name, content string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(hostTool(t, "debugfs"), "-w", img)
	cmd.Stdin = strings.NewReader(fmt.Sprintf("cd %s\nwrite %s %s\nquit\n", dir, src, name))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write %s: %v\n%s", name, err, out)
	}
}

func paths(entries []ext3.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// The walk descends the whole tree and reports paths relative to upper/, which
// is what they will be in the archive once the wrapper is stripped.
func TestWalkFindsTheWholeTree(t *testing.T) {
	t.Parallel()
	img := newImage(t, `cd upper
mkdir cnt_env
cd cnt_env
mkdir bin
cd /upper
mkdir opt`)
	writeInto(t, img, "/upper/cnt_env/bin", "tool", "payload\n")

	entries, err := ext3.Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"cnt_env", "cnt_env/bin", "cnt_env/bin/tool", "opt"} {
		if !contains(paths(entries), want) {
			t.Errorf("walk missed %q; found %v", want, paths(entries))
		}
	}
	for _, e := range entries {
		if e.Path == "cnt_env/bin/tool" {
			if e.IsDir() || e.IsCharDev() {
				t.Errorf("tool reported as dir=%v chardev=%v", e.IsDir(), e.IsCharDev())
			}
			if e.Size != int64(len("payload\n")) {
				t.Errorf("size = %d, want %d", e.Size, len("payload\n"))
			}
		}
	}
}

// The walk never touches the image: enumeration has to be safe against an
// overlay whose write bit has not been cleared.
func TestWalkDoesNotModifyTheImage(t *testing.T) {
	t.Parallel()
	img := newImage(t, "cd upper\nmkdir cnt_env")
	before, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ext3.Walk(context.Background(), img, ""); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("walking the image changed its bytes")
	}
}

func noBase(context.Context, []string) (map[string][]string, error) { return nil, nil }

// fuse-overlayfs records a deletion as a plain .wh.<name> file, which is inert in
// a read-only layer. It must become a char 0:0 node, and the marker must not be
// packed — it would otherwise surface in the merged view as an ordinary file.
func TestTranslateWhiteoutFile(t *testing.T) {
	t.Parallel()
	img := newImage(t, `cd upper
mkdir usr
cd usr
mkdir bin`)
	writeInto(t, img, "/upper/usr/bin", ".wh.micromamba", "")

	entries, err := ext3.Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(context.Background(), img, entries, noBase)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Convention != ConventionWhiteFile {
		t.Errorf("convention = %q, want %q", tr.Convention, ConventionWhiteFile)
	}
	if !contains(tr.Exclude, "usr/bin/.wh.micromamba") {
		t.Errorf("marker not excluded: %v", tr.Exclude)
	}
	if !contains(tr.Pseudo, "usr/bin/micromamba c 0 0 0 0 0") {
		t.Errorf("no whiteout emitted for the deleted file: %v", tr.Pseudo)
	}
}

// A char 0:0 node is already the form the artifact needs, so it passes through:
// not excluded, and not duplicated as a pseudo definition.
func TestTranslateCharDevPassesThrough(t *testing.T) {
	t.Parallel()
	img := newImage(t, `cd upper
mkdir usr
cd usr
mkdir bin
cd bin
mknod micromamba c 0 0`)

	entries, err := ext3.Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(context.Background(), img, entries, noBase)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Convention != ConventionCharDev {
		t.Errorf("convention = %q, want %q", tr.Convention, ConventionCharDev)
	}
	if len(tr.Exclude) != 0 || len(tr.Pseudo) != 0 {
		t.Errorf("a char device was rewritten: exclude=%v pseudo=%v", tr.Exclude, tr.Pseudo)
	}
}

// An opaque directory hides everything the base has at that path, which has no
// pseudo-file representation — so it becomes one whiteout per base entry, minus
// whatever the overlay provides itself.
func TestTranslateOpaqueMarkerFile(t *testing.T) {
	t.Parallel()
	img := newImage(t, `cd upper
mkdir etc`)
	writeInto(t, img, "/upper/etc", opqMarker, "")
	writeInto(t, img, "/upper/etc", "mine.conf", "kept\n")

	base := func(_ context.Context, dirs []string) (map[string][]string, error) {
		if len(dirs) != 1 || dirs[0] != "/etc" {
			t.Errorf("base listed %v, want [/etc]", dirs)
		}
		return map[string][]string{"/etc": {"hosts", "passwd", "mine.conf"}}, nil
	}

	entries, err := ext3.Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(context.Background(), img, entries, base)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(tr.Exclude, "etc/"+opqMarker) {
		t.Errorf("opaque marker not excluded: %v", tr.Exclude)
	}
	for _, want := range []string{"etc/hosts c 0 0 0 0 0", "etc/passwd c 0 0 0 0 0"} {
		if !contains(tr.Pseudo, want) {
			t.Errorf("missing %q; got %v", want, tr.Pseudo)
		}
	}
	if contains(tr.Pseudo, "etc/mine.conf c 0 0 0 0 0") {
		t.Error("whiteouted a file the overlay provides itself")
	}
	if !contains(tr.Opaque, "etc") {
		t.Errorf("opaque directory not reported: %v", tr.Opaque)
	}
}

// The kernel-overlayfs opaque convention has no marker file at all. A name-only
// scan finds nothing and the replaced directory silently reappears, so the xattr
// pass is what makes freeze correct on that driver.
func TestTranslateOpaqueXattrOnly(t *testing.T) {
	t.Parallel()
	img := newImage(t, `cd upper
mkdir etc
ea_set /upper/etc trusted.overlay.opaque y`)

	base := func(_ context.Context, dirs []string) (map[string][]string, error) {
		out := map[string][]string{}
		for _, d := range dirs {
			out[d] = []string{"hosts"}
		}
		return out, nil
	}
	entries, err := ext3.Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(context.Background(), img, entries, base)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(tr.Opaque, "etc") {
		t.Fatalf("xattr-marked opaque directory not found: %+v", tr)
	}
	if !contains(tr.Pseudo, "etc/hosts c 0 0 0 0 0") {
		t.Errorf("no whiteout for the hidden base entry: %v", tr.Pseudo)
	}
}

// An overlay with no deletions needs no translation and must not invent one.
func TestTranslateNoDeletions(t *testing.T) {
	t.Parallel()
	img := newImage(t, "cd upper\nmkdir cnt_env")
	entries, err := ext3.Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(context.Background(), img, entries, noBase)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Convention != ConventionNone || tr.Deletions() != 0 || len(tr.Exclude) != 0 {
		t.Errorf("invented a translation for a clean overlay: %+v", tr)
	}
}

// BaseDirLister reads a real .sqf with unsquashfs and answers with each
// requested directory's direct children, sorted. A directory the base does not
// have answers empty, the same as one that exists and is empty.
func TestBaseDirListerListsDirectChildren(t *testing.T) {
	requireSquashfs(t)
	src := filepath.Join(t.TempDir(), "src")
	for _, dir := range []string{"etc", "usr/bin", "empty"} {
		if err := os.MkdirAll(filepath.Join(src, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"etc/passwd", "etc/hosts", "usr/bin/tool"} {
		if err := os.WriteFile(filepath.Join(src, file), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mksquashfs, err := toolpath.Resolve("mksquashfs")
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(t.TempDir(), "base.sqf")
	if out, err := exec.Command(mksquashfs, src, base, "-no-progress", "-all-root").CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, out)
	}

	got, err := BaseDirLister(base)(context.Background(), []string{"/etc", "/empty", "/missing"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"hosts", "passwd"}; !reflect.DeepEqual(got["/etc"], want) {
		t.Errorf("/etc = %v, want %v", got["/etc"], want)
	}
	for _, dir := range []string{"/empty", "/missing"} {
		if len(got[dir]) != 0 {
			t.Errorf("%s = %v, want nothing", dir, got[dir])
		}
	}
}

// Enough requested directories that passing them on unsquashfs's command line
// would exceed the kernel's execve limit. BaseDirLister must still answer
// correctly, which it can only do by not putting them on argv at all.
func TestBaseDirListerHandlesManyDirectories(t *testing.T) {
	requireSquashfs(t)
	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "etc/passwd"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mksquashfs, err := toolpath.Resolve("mksquashfs")
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(t.TempDir(), "base.sqf")
	if out, err := exec.Command(mksquashfs, src, base, "-no-progress", "-all-root").CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, out)
	}

	dirs := []string{"/etc"}
	for i := 0; i < 10000; i++ {
		dirs = append(dirs, fmt.Sprintf("/missing/%05d", i))
	}

	got, err := BaseDirLister(base)(context.Background(), dirs)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"passwd"}; !reflect.DeepEqual(got["/etc"], want) {
		t.Errorf("/etc = %v, want %v", got["/etc"], want)
	}
	for i := 0; i < 10000; i++ {
		dir := fmt.Sprintf("/missing/%05d", i)
		if len(got[dir]) != 0 {
			t.Errorf("%s = %v, want nothing", dir, got[dir])
		}
	}
}
