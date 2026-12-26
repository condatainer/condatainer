package ext3

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
func TestParseListingIgnoresTheEchoedPath(t *testing.T) {
	dirs := []listing{{inode: "15", path: "cnt_env"}, {inode: "30", path: "cnt_env/deep/nested/path"}}
	out := "debugfs:  ls -p <15>\n" +
		"/15/040755/10295/10295/.//\n" +
		"/12/040755/10295/10295/..//\n" +
		"/16/100700/10295/10295/.wh..wh..opq/0/\n" +
		"debugfs:  ls -p <3\r\x1bM\x1b[C\x1b[C\x1b[K0>\n" +
		"/20/100644/10295/10295/tool/512/\n" +
		"debugfs:  quit\n"

	entries, err := parseListing(out, dirs)
	if err != nil {
		t.Fatalf("parseListing: %v", err)
	}
	want := []string{"cnt_env/.wh..wh..opq", "cnt_env/deep/nested/path/tool"}
	if got := entryPaths(entries); !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
	if entries[1].Inode != "20" {
		t.Errorf("inode = %q, want 20", entries[1].Inode)
	}
}

// Output that cannot be attributed to every directory asked for is an error, since entries after the gap would be filed under the wrong parent.
func TestParseListingRefusesUnattributableOutput(t *testing.T) {
	_, err := parseListing("debugfs:  ls -p <1>\n/15/040755/0/0/f/1/\n",
		[]listing{{inode: "1"}, {inode: "2"}})
	if err == nil {
		t.Fatal("a short listing was accepted")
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
	if out, err := exec.Command("mke2fs", "-q", "-t", "ext3", "-F", img).CombinedOutput(); err != nil {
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
