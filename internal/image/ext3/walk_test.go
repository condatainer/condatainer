package ext3

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func entryPaths(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

// The echoed command is never read for its path, since readline redraws a long one split by a carriage return and cursor sequences.
func TestSplitBlocksIgnoresTheEchoedCommand(t *testing.T) {
	out := "debugfs:  ls -p <15>\n" +
		"/16/100700/10295/10295/.wh..wh..opq/0/\n" +
		"debugfs:  ls -p <3\r\x1bM\x1b[C\x1b[C\x1b[K0>\n" +
		"/20/100644/10295/10295/tool/512/\n" +
		"debugfs:  quit\n"

	got, err := splitBlocks(out, 2)
	if err != nil {
		t.Fatalf("splitBlocks: %v", err)
	}
	want := [][]string{{"/16/100700/10295/10295/.wh..wh..opq/0/"}, {"/20/100644/10295/10295/tool/512/"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("blocks = %q, want %q", got, want)
	}
}

// Output that cannot be attributed to every command is an error, since what follows the gap would be filed under the wrong one.
func TestSplitBlocksRefusesUnattributableOutput(t *testing.T) {
	if _, err := splitBlocks("debugfs:  ls -p <1>\n/15/040755/0/0/f/1/\n", 2); err == nil {
		t.Fatal("a short answer was accepted")
	}
}

func TestParseEntryKeepsSpacesInNames(t *testing.T) {
	e, ok := parseEntry("/14/100666/0/0/c  d/0/", "a b")
	if !ok || e.Path != "a b/c  d" {
		t.Errorf("entry = %+v, ok = %v", e, ok)
	}
}

// newTree makes an ext3 image whose upper holds a nested tree with spaces in names.
func newTree(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"mke2fs", "debugfs"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(name + " not available")
		}
	}
	img := filepath.Join(t.TempDir(), "env.img")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(8 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if out, err := exec.Command("mke2fs", "-q", "-t", "ext3", "-b", "1024", "-F", img).CombinedOutput(); err != nil {
		t.Fatalf("mke2fs: %v\n%s", err, out)
	}
	script := "mkdir /upper\nmkdir \"/upper/a b\"\nmkdir \"/upper/a b/c\"\n" +
		"write /dev/null \"/upper/a b/c/d e\"\nwrite /dev/null /upper/top\nquit\n"
	cmd := exec.Command("debugfs", "-w", img)
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v\n%s", err, out)
	}
	return img
}

func TestWalkListsEveryLevelAndNamesWithSpaces(t *testing.T) {
	img := newTree(t)
	entries, err := Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range entryPaths(entries) {
		got[p] = true
	}
	for _, want := range []string{"a b", "a b/c", "a b/c/d e", "top"} {
		if !got[want] {
			t.Errorf("%q missing from %v", want, entryPaths(entries))
		}
	}
}

// A directory whose block is overwritten is an error, never an empty directory.
func TestWalkFailsOnADamagedDirectory(t *testing.T) {
	img := newTree(t)
	out, err := exec.Command("debugfs", "-R", `blocks "/upper/a b/c"`, img).Output()
	if err != nil {
		t.Fatal(err)
	}
	block, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(img, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, 1024), block*1024); err != nil {
		t.Fatal(err)
	}
	if entries, err := Walk(context.Background(), img, ""); !errors.Is(err, ErrDamaged) {
		t.Errorf("entries = %v, err = %v, want ErrDamaged", entryPaths(entries), err)
	}
}

// An attribute is credited to the entry that has it, whatever its path holds.
func TestWithXattrFindsTheEntry(t *testing.T) {
	img := newTree(t)
	cmd := exec.Command("debugfs", "-w", "-R", `ea_set "/upper/a b/c" trusted.overlay.opaque y`, img)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v\n%s", err, out)
	}
	entries, err := Walk(context.Background(), img, "")
	if err != nil {
		t.Fatal(err)
	}
	marked, err := WithXattr(context.Background(), img, entries, "overlay.opaque")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := entryPaths(marked), []string{"a b/c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("marked = %v, want %v", got, want)
	}
}

func TestWalkStartsInTheDirectoryGiven(t *testing.T) {
	img := newTree(t)
	entries, err := Walk(context.Background(), img, "/a b")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := entryPaths(entries), []string{"c", "c/d e"}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
}

func TestWalkOfAMissingDirectoryIsEmpty(t *testing.T) {
	img := newTree(t)
	entries, err := Walk(context.Background(), img, "nothing")
	if err != nil || len(entries) != 0 {
		t.Errorf("entries = %v, err = %v", entries, err)
	}
}

// debugfs exits with 0 when a command fails, so the failure is read from what it prints.
func TestEditReportsAFailedCommand(t *testing.T) {
	img := newTree(t)
	if err := Edit(context.Background(), img, "change", "mkdir /upper/new\n"); err != nil {
		t.Fatal(err)
	}
	if err := Edit(context.Background(), img, "change", "rmdir \"/upper/a b\"\n"); err == nil {
		t.Error("removing a folder that is not empty was reported as done")
	}
}

func TestChownRecursivelyReachesDeepNamesWithSpaces(t *testing.T) {
	img := newTree(t)
	n, err := ChownRecursively(context.Background(), img, 4242, 4343, "/")
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := Walk(context.Background(), img, ""); n != len(entries)+1 {
		t.Errorf("changed %d, want the %d entries and the overlay's root", n, len(entries))
	}
	out, err := exec.Command("debugfs", "-R", `stat "/upper/a b/c/d e"`, img).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "User:  4242   Group:  4343") {
		t.Errorf("owner not changed:\n%s", out)
	}
}

// Nothing is changed when one of the paths is not there.
func TestChownRecursivelyRefusesAMissingPath(t *testing.T) {
	img := newTree(t)
	before, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ChownRecursively(context.Background(), img, 4242, 4343, "/a b", "/nothing"); err == nil || !strings.Contains(err.Error(), "/nothing") {
		t.Errorf("err = %v, want it to name /nothing", err)
	}
	if after, _ := os.ReadFile(img); !bytes.Equal(before, after) {
		t.Error("the overlay was changed")
	}
}

// debugfs exits with 0 for a file it cannot open, which must not read as an empty overlay.
func TestAnUnreadableImageIsNotEmpty(t *testing.T) {
	newTree(t) // skips without the tools
	img := filepath.Join(t.TempDir(), "junk.img")
	if err := os.WriteFile(img, make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Walk(context.Background(), img, ""); !errors.Is(err, ErrUnreadable) {
		t.Errorf("Walk: err = %v, want ErrUnreadable", err)
	}
	if _, err := ChownRecursively(context.Background(), img, 1, 1, "/"); !errors.Is(err, ErrUnreadable) {
		t.Errorf("ChownRecursively: err = %v, want ErrUnreadable", err)
	}
}

func TestWalkStopsWhenCancelled(t *testing.T) {
	img := newTree(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Walk(ctx, img, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
