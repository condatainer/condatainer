package ext3

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Apply gives what a mount over the tree shows, with each form that a deletion has.
func TestApply(t *testing.T) {
	img := newTree(t)
	text := filepath.Join(t.TempDir(), "text")
	if err := os.WriteFile(text, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := strings.Join([]string{
		"cd /upper",
		"mkdir env",
		"write " + text + " env/changed",
		"write " + text + " env/unwanted",
		"write /dev/null env/.wh.deleted",
		"cd env", "mknod gone c 0 0", "cd ..",
		"mkdir env/marked", "write /dev/null env/marked/.wh..wh..opq",
		"write " + text + " \"env/marked/a b\"",
		"mkdir env/attribute", "ea_set env/attribute trusted.overlay.opaque y",
		"mkdir env/not-entered", "write /dev/null env/not-entered/.wh.kept",
		"quit",
	}, "\n") + "\n"
	cmd := exec.Command("debugfs", "-w", img)
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v\n%s", err, out)
	}

	dest := t.TempDir()
	for _, name := range []string{"kept", "changed", "deleted", "gone", "marked/old", "attribute/old", "not-entered/kept"} {
		path := filepath.Join(dest, "env", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := Apply(t.Context(), img, dest, func(p string, dir bool) bool {
		if dir {
			return p == "env" || p == "env/marked" || p == "env/attribute"
		}
		return strings.HasPrefix(p, "env/") && p != "env/unwanted"
	})
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	err = filepath.WalkDir(dest, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dest, path)
		got = append(got, rel+"="+string(data))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"env/changed=new", "env/kept=old", "env/marked/a b=new", "env/not-entered/kept=old"}
	if !slices.Equal(got, want) {
		t.Errorf("tree = %q, want %q", got, want)
	}
}
