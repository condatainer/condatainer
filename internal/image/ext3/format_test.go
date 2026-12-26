package ext3

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestShutDownCleanlyReadsTheSuperblockState(t *testing.T) {
	if _, err := exec.LookPath("mke2fs"); err != nil {
		t.Skip("mke2fs not available")
	}
	path := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(path, make([]byte, 8<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("mke2fs", "-q", "-t", "ext3", "-F", path).Run(); err != nil {
		t.Fatal(err)
	}
	if clean, err := ShutDownCleanly(path); err != nil || !clean {
		t.Fatalf("fresh image: clean=%v err=%v", clean, err)
	}

	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte{0, 0}, stateOffset); err != nil {
		t.Fatal(err)
	}
	if clean, err := ShutDownCleanly(path); err != nil || clean {
		t.Fatalf("image with the valid flag cleared: clean=%v err=%v", clean, err)
	}

	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(plain, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ShutDownCleanly(plain); err == nil {
		t.Fatal("a file that is not a filesystem was accepted")
	}
}

func TestFormatTellsTheExtFilesystemsApart(t *testing.T) {
	if _, err := exec.LookPath("mke2fs"); err != nil {
		t.Skip("mke2fs not available")
	}
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"ext2", "ext2", []string{"-t", "ext2"}},
		{"ext3", "ext3", []string{"-t", "ext3"}},
		{"ext4", "ext4", []string{"-t", "ext4"}},
		{"ext4 with no journal", "ext4", []string{"-t", "ext4", "-O", "^has_journal"}},
	} {
		path := filepath.Join(t.TempDir(), "data.img")
		if err := os.WriteFile(path, make([]byte, 8<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mke2fs", append(tc.args, "-q", "-F", path)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, out)
		}
		if got, err := Format(path); err != nil || got != tc.want {
			t.Errorf("%s: Format = (%q, %v), want %q", tc.name, got, err, tc.want)
		}
		err := RequireExt3(path)
		if (err == nil) != (tc.want == "ext3") {
			t.Errorf("%s: RequireExt3 = %v", tc.name, err)
		}
		if err != nil && err.Error() != "data.img is "+tc.want+", not ext3" {
			t.Errorf("%s: message = %q", tc.name, err)
		}
	}
}

func TestRequireExt3RefusesOtherFiles(t *testing.T) {
	for _, size := range []int{0, 100, 8192} {
		path := filepath.Join(t.TempDir(), "junk.img")
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := RequireExt3(path); !errors.Is(err, ErrNotExt3) {
			t.Errorf("%d bytes: err = %v, want ErrNotExt3", size, err)
		}
	}
}
