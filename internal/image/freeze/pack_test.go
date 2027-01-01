package freeze

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/utils"
)

// artifactDir is a directory for pack output, cleaned up with a retry.
//
// Apptainer's FUSE helper can still hold the artifact open when Run returns, and
// on a shared filesystem unlinking a file somebody has open leaves a .nfs*
// placeholder behind, which makes a plain RemoveAll fail. Retry briefly and then
// give up quietly: a leftover temporary directory is not worth a failed test, and
// t.TempDir has no way to express "try again in a moment".
func artifactDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cnt-freeze-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for range 20 {
			if err := os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// packImage freezes img and returns the artifact path.
func packImage(t *testing.T, img string) string {
	t.Helper()
	ctx := context.Background()

	entries, err := ext3.Walk(ctx, img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(ctx, img, entries, noBase)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(artifactDir(t), "frozen.sqf")
	if _, err := Pack(ctx, PackOptions{
		Image: img, Target: target, CompressArgs: "-comp zstd",
	}, entries, tr); err != nil {
		t.Fatalf("pack: %v", err)
	}
	return target
}

// listArchive returns the archive's paths, with unsquashfs's display root removed.
func listArchive(t *testing.T, sqf string) []string {
	t.Helper()
	out, err := exec.Command(hostTool(t, "unsquashfs"), "-l", sqf).CombinedOutput()
	if err != nil {
		t.Fatalf("unsquashfs: %v\n%s", err, out)
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "squashfs-root/"); ok && p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// The archive holds the payload with the upper/ wrapper stripped, and holds no
// base content — the regression being a pack from the merged view rather than
// from the image's own upper layer.
func TestPackStripsUpperNotTheMergedView(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	img := newImage(t, `cd upper
mkdir cnt_env
cd cnt_env
mkdir bin
cd /upper
mkdir opt`)
	writeInto(t, img, "/upper/cnt_env/bin", "tool", "payload\n")

	paths := listArchive(t, packImage(t, img))
	for _, want := range []string{"cnt_env", "cnt_env/bin", "cnt_env/bin/tool", "opt"} {
		if !contains(paths, want) {
			t.Errorf("archive is missing %q; has %v", want, paths)
		}
	}
	for _, leaked := range []string{"bin", "lib", "etc", "usr", "var"} {
		if contains(paths, leaked) {
			t.Errorf("archive contains base directory %q: the pack read the merged view", leaked)
		}
	}
}

// A .wh. marker becomes a char 0:0 node in the archive and the marker itself is
// not packed — whiteout translation, end to end.
func TestPackTranslatesWhiteouts(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	img := newImage(t, `cd upper
mkdir usr
cd usr
mkdir bin
cd bin
write /dev/null .wh.micromamba
write /dev/null ".wh.my tool"`)
	sqf := packImage(t, img)

	nodes, err := readArchive(context.Background(), sqf)
	if err != nil {
		t.Fatal(err)
	}
	whiteouts := map[string]bool{}
	for _, n := range nodes {
		if strings.Contains(n.Path, whPrefix) {
			t.Errorf("the marker %s was packed; it would surface as an ordinary file at mount", n.Path)
		}
		whiteouts[n.Path] = n.IsWhiteout()
	}
	for _, p := range []string{"usr/bin/micromamba", "usr/bin/my tool"} {
		if !whiteouts[p] {
			t.Errorf("no whiteout for the deleted file %q: %v", p, nodes)
		}
	}
}

// A deletion inside the environment leaves no trace in the archive, whichever form marks it. One of a base file that is a hard link of it stays.
func TestPackLeavesOutWhiteoutsInsideTheEnvironment(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	img := newImage(t, `cd upper
mkdir usr
mkdir cnt_env
cd cnt_env
mknod gone c 0 0
mknod "odd [1]*" c 0 0
ln gone /upper/usr/gone
set_inode_field gone links_count 2
write /dev/null .wh.removed
write /dev/null kept`)
	nodes, err := readArchive(context.Background(), packImage(t, img))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range nodes {
		p := n.Path
		if n.IsWhiteout() {
			p += " deleted"
		}
		got = append(got, p)
	}
	slices.Sort(got)
	if want := []string{"cnt_env", "cnt_env/kept", "usr", "usr/gone deleted"}; !slices.Equal(got, want) {
		t.Errorf("archive holds %q, want %q", got, want)
	}
}

// A TMPDIR that is not in the job does not stop the pack.
func TestPackWithATmpdirTheJobDoesNotSee(t *testing.T) {
	requireSquashfs(t)
	t.Setenv("CNT_TMPDIR", t.TempDir())
	target := filepath.Join(artifactDir(t), "frozen.sqf")
	img := newImage(t, `cd upper
mkdir usr`)
	ctx := context.Background()
	entries, err := ext3.Walk(ctx, img, "")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := Translate(ctx, img, entries, noBase)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("TMPDIR", "/no-such-tmpdir")
	if _, err := Pack(ctx, PackOptions{Image: img, Target: target, CompressArgs: "-comp zstd"}, entries, tr); err != nil {
		t.Errorf("pack: %v", err)
	}
}

// A whiteout the image already holds as a char 0:0 node is packed as it stands,
// beside one translated from a marker, and no working copy is left in scratch.
func TestPackKeepsAnExistingWhiteoutNode(t *testing.T) {
	requireSquashfs(t)
	t.Setenv("CNT_TMPDIR", t.TempDir())
	img := newImage(t, `cd upper
mkdir usr
cd usr
mkdir bin
cd bin
mknod deleted c 0 0`)
	writeInto(t, img, "/upper/usr/bin", ".wh.gone", "")
	sqf := packImage(t, img)

	out, err := exec.Command(hostTool(t, "unsquashfs"), "-ll", sqf).CombinedOutput()
	if err != nil {
		t.Fatalf("unsquashfs -ll: %v\n%s", err, out)
	}
	devices := 0
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "c") {
			devices++
		}
	}
	if devices != 2 {
		t.Errorf("archive carries %d char devices, want 2 (one per deletion):\n%s", devices, out)
	}
	left, err := os.ReadDir(config.GetTmpDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		t.Errorf("left behind in scratch: %s", e.Name())
	}
}

// The source is byte-identical afterwards, and its permissions are restored.
func TestPackLeavesTheSourceUntouched(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	img := newImage(t, "cd upper\nmkdir cnt_env")
	writeInto(t, img, "/upper/cnt_env", "f", "x\n")

	before, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(img)
	if err != nil {
		t.Fatal(err)
	}
	packImage(t, img)

	after, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("the pack modified the source image")
	}
	now, err := os.Stat(img)
	if err != nil {
		t.Fatal(err)
	}
	if now.Mode().Perm() != info.Mode().Perm() {
		t.Errorf("permissions left as %v, were %v", now.Mode().Perm(), info.Mode().Perm())
	}
}

// An image whose write bit is already clear is packed as it stands and stays
// protected: clearing that bit is how an artifact is protected, so freeze neither
// makes it writable nor writes to it.
func TestPackKeepsAProtectedImageProtected(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	img := newImage(t, "cd upper\nmkdir cnt_env")
	writeInto(t, img, "/upper/cnt_env", "f", "x\n")
	if err := os.Chmod(img, 0o444); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	packImage(t, img)

	info, err := os.Stat(img)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o222 != 0 {
		t.Errorf("the pack made a protected image writable: %v", info.Mode().Perm())
	}
	after, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("the pack wrote to a protected image")
	}
}

// An overlay nobody has written to has nothing to freeze, and says so rather
// than producing an empty artifact.
func TestPackRefusesAnEmptyOverlay(t *testing.T) {
	requireSquashfs(t)
	t.Parallel()
	img := newImage(t, "")
	ctx := context.Background()
	entries, err := ext3.Walk(ctx, img, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Pack(ctx, PackOptions{
		Image: img, Target: filepath.Join(artifactDir(t), "x.sqf"),
	}, entries, Translation{})
	if err == nil {
		t.Fatal("an empty overlay was packed")
	}
	if !strings.Contains(err.Error(), "nothing to freeze") {
		t.Errorf("unhelpful refusal: %v", err)
	}
}

// A pack always names its cpu budget: without -processors mksquashfs takes every
// core on the machine, so an unset one falls back to the build default.
func TestPackScriptAlwaysBudgetsCpus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		given int
		want  string
	}{
		{"unset falls back to the build default", 0, fmt.Sprintf("-processors %d", config.DefaultNcpu)},
		{"negative falls back too", -1, fmt.Sprintf("-processors %d", config.DefaultNcpu)},
		{"a budget is honoured", 8, "-processors 8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := packScript([]string{"/src"}, "/out.sqf", nil, PackOptions{Processors: tc.given}, "mksquashfs")
			if !strings.Contains(script, tc.want) {
				t.Errorf("packScript(Processors=%d) = %q, want it to contain %q", tc.given, script, tc.want)
			}
		})
	}
}

// A memory limit reaches mksquashfs, and none leaves its default.
func TestPackScriptCapsTheCache(t *testing.T) {
	if s := packScript([]string{"/src"}, "/out.sqf", nil, PackOptions{MemMB: 512}, "mksquashfs"); !strings.Contains(s, "-mem 512M") {
		t.Errorf("no cache limit in %q", s)
	}
	if s := packScript([]string{"/src"}, "/out.sqf", nil, PackOptions{}, "mksquashfs"); strings.Contains(s, "-mem") {
		t.Errorf("an unset limit was passed on: %q", s)
	}
}

func TestPackScriptHidesProgressInQuietMode(t *testing.T) {
	if strings.Contains(packScript([]string{"/src"}, "/out.sqf", nil, PackOptions{}, "mksquashfs"), "-no-progress") {
		t.Error("packScript hides progress outside quiet mode")
	}
	prev := utils.QuietMode
	utils.QuietMode = true
	t.Cleanup(func() { utils.QuietMode = prev })
	if !strings.Contains(packScript([]string{"/src"}, "/out.sqf", nil, PackOptions{}, "mksquashfs"), "-no-progress") {
		t.Error("packScript shows progress in quiet mode")
	}
}

// mksquashfs announces a collision and still exits 0, so the announcement is
// what AppendMeta has to fail on.
func TestCollidedReadsMksquashfsAnnouncement(t *testing.T) {
	const said = "Source directory entry .cnt already used! - trying .cnt_1"
	if !collided(said) {
		t.Errorf("collided(%q) = false, want true", said)
	}
	if collided("Number of directories 4\nNumber of hard-links 0") {
		t.Error("ordinary mksquashfs output read as a collision")
	}
}

// mksquashfs packs a file it cannot read as an empty one, or leaves it out, and exits 0. The pack must fail then, and pass its status on otherwise.
func TestPackScriptFailsWhenAFileCannotBeRead(t *testing.T) {
	run := func(stderr string, exit int) error {
		bin := filepath.Join(t.TempDir(), "mksquashfs")
		body := fmt.Sprintf("#!/bin/sh\necho '%s' >&2\nexit %d\n", stderr, exit)
		if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return exec.Command("/bin/bash", "-c", packScript([]string{"/src"}, "/out.sqf", nil, PackOptions{}, bin)).Run()
	}

	for _, said := range []string{"Failed to read file /a, creating empty file", "Cannot stat dir/file /a because Input/output error, ignoring", "Could not open /a, skipping..."} {
		if err := run(said, 0); err == nil {
			t.Errorf("%q did not fail the pack", said)
		}
	}
	if err := run("", 0); err != nil {
		t.Errorf("a clean pack failed: %v", err)
	}
	if err := run("", 3); err == nil {
		t.Error("a failing mksquashfs did not fail the pack")
	}
}

// The pack's tool, target and translation files reach mksquashfs whole.
func TestPackScriptKeepsPathsWhole(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my images (v2)")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "mksquashfs")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	target, pseudo := filepath.Join(dir, "a;b.sqf"), filepath.Join(dir, "pseudo file")
	out, err := exec.Command("/bin/bash", "-c",
		packScript([]string{"/src"}, target, []string{"-pf", pseudo}, PackOptions{CompressArgs: "-comp zstd"}, bin)).Output()
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(string(out), "\n")
	for _, want := range []string{target, pseudo, "-comp", "zstd"} {
		if !slices.Contains(args, want) {
			t.Errorf("mksquashfs did not get %q whole: %q", want, args)
		}
	}
}
