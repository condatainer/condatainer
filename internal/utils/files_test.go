package utils

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// withUmask sets the process umask for the duration of the test and restores
// the previous value afterward. Umask is process-global, so this test must not
// run in parallel with others that depend on it.
func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func TestShareWithParentGroup_GroupWritableParent(t *testing.T) {
	withUmask(t, 0022)

	parent := t.TempDir()
	if err := os.Chmod(parent, 0775); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}

	// New file created under umask 022 gets 0644 (0664 &^ 022), not group-writable yet.
	filePath := filepath.Join(parent, "file")
	if err := os.WriteFile(filePath, []byte("x"), PermFile); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if mode := statMode(t, filePath); mode != 0644 {
		t.Fatalf("precondition: expected file mode 0644 before sharing, got %o", mode)
	}

	ShareWithParentGroup(filePath)
	if mode := statMode(t, filePath); mode != 0664 {
		t.Errorf("file mode after ShareWithParentGroup = %o, want 0664", mode)
	}

	// New dir created under umask 022 gets 0755, not group-writable yet.
	dirPath := filepath.Join(parent, "dir")
	if err := os.Mkdir(dirPath, PermDir); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if mode := statMode(t, dirPath); mode != 0755 {
		t.Fatalf("precondition: expected dir mode 0755 before sharing, got %o", mode)
	}

	ShareWithParentGroup(dirPath)
	if mode := statMode(t, dirPath); mode != 0775 {
		t.Errorf("dir mode after ShareWithParentGroup = %o, want 0775", mode)
	}
}

func TestShareWithParentGroup_NonGroupWritableParent(t *testing.T) {
	withUmask(t, 0022)

	parent := t.TempDir()
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}

	filePath := filepath.Join(parent, "file")
	if err := os.WriteFile(filePath, []byte("x"), PermFile); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if mode := statMode(t, filePath); mode != 0644 {
		t.Fatalf("precondition: expected file mode 0644 before sharing, got %o", mode)
	}

	ShareWithParentGroup(filePath)
	if mode := statMode(t, filePath); mode != 0644 {
		t.Errorf("file mode after ShareWithParentGroup = %o, want unchanged 0644", mode)
	}
}

func TestShareWithParentGroup_ExecutableGainsGroupExecOnlyWhenShared(t *testing.T) {
	withUmask(t, 0022)

	// Group-writable parent: executable gains g+w and g+x.
	sharedParent := t.TempDir()
	if err := os.Chmod(sharedParent, 0775); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	execPath := filepath.Join(sharedParent, "exe")
	if err := os.WriteFile(execPath, []byte("x"), 0744); err != nil {
		t.Fatalf("write file: %v", err)
	}
	ShareWithParentGroup(execPath)
	if mode := statMode(t, execPath); mode != 0774 {
		t.Errorf("executable mode under shared parent = %o, want 0774", mode)
	}

	// Non-group-writable parent: executable is left untouched.
	privateParent := t.TempDir()
	if err := os.Chmod(privateParent, 0755); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	privExecPath := filepath.Join(privateParent, "exe")
	if err := os.WriteFile(privExecPath, []byte("x"), 0744); err != nil {
		t.Fatalf("write file: %v", err)
	}
	ShareWithParentGroup(privExecPath)
	if mode := statMode(t, privExecPath); mode != 0744 {
		t.Errorf("executable mode under private parent = %o, want unchanged 0744", mode)
	}
}

func TestMakeExecutable_PersonalParentRespectsUmask(t *testing.T) {
	withUmask(t, 0022)

	// Private (non-group-writable) parent: MakeExecutable must add x mirroring the
	// read bits only, never forcing group/other-write like os.Chmod(_, PermExec) would.
	parent := t.TempDir()
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}

	// File created under umask 022 is 0644; MakeExecutable -> 0755 (no group-write leak).
	filePath := filepath.Join(parent, "script")
	f, err := CreateFileWritable(filePath)
	if err != nil {
		t.Fatalf("create file: %v", err)
	}
	f.Close()
	if mode := statMode(t, filePath); mode != 0644 {
		t.Fatalf("precondition: expected 0644 before MakeExecutable, got %o", mode)
	}
	if err := MakeExecutable(filePath); err != nil {
		t.Fatalf("MakeExecutable: %v", err)
	}
	if mode := statMode(t, filePath); mode != 0755 {
		t.Errorf("file mode after MakeExecutable = %o, want 0755", mode)
	}
}

func TestMakeExecutable_SharedParentGainsGroupWriteExec(t *testing.T) {
	withUmask(t, 0022)

	// Group-writable (2775-style) parent: children must become group-writable+exec.
	parent := t.TempDir()
	if err := os.Chmod(parent, 0775); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}

	filePath := filepath.Join(parent, "script")
	f, err := CreateFileWritable(filePath) // ShareWithParentGroup already made it 0664
	if err != nil {
		t.Fatalf("create file: %v", err)
	}
	f.Close()
	if err := MakeExecutable(filePath); err != nil {
		t.Fatalf("MakeExecutable: %v", err)
	}
	if mode := statMode(t, filePath); mode != 0775 {
		t.Errorf("file mode after MakeExecutable under shared parent = %o, want 0775", mode)
	}
}

func TestMakeExecutable_TightUmaskNoWorldExec(t *testing.T) {
	withUmask(t, 0027)

	// umask 027 strips other-read; MakeExecutable must not grant other-exec.
	parent := t.TempDir()
	if err := os.Chmod(parent, 0750); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	filePath := filepath.Join(parent, "script")
	f, err := CreateFileWritable(filePath)
	if err != nil {
		t.Fatalf("create file: %v", err)
	}
	f.Close()
	if mode := statMode(t, filePath); mode != 0640 {
		t.Fatalf("precondition: expected 0640 before MakeExecutable, got %o", mode)
	}
	if err := MakeExecutable(filePath); err != nil {
		t.Fatalf("MakeExecutable: %v", err)
	}
	if mode := statMode(t, filePath); mode != 0750 {
		t.Errorf("file mode after MakeExecutable = %o, want 0750 (no world-exec)", mode)
	}
}

func TestMkdirAllShared_InheritsGroupWriteFromParent(t *testing.T) {
	withUmask(t, 0022)

	// Shared (2775-style) parent: created dir must be group-writable (0775).
	shared := t.TempDir()
	if err := os.Chmod(shared, 0775); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	sharedChild := filepath.Join(shared, "a", "b") // also exercises parent creation
	if err := MkdirAllShared(sharedChild); err != nil {
		t.Fatalf("MkdirAllShared: %v", err)
	}
	if mode := statMode(t, sharedChild); mode != 0775 {
		t.Errorf("dir under shared parent = %o, want 0775", mode)
	}

	// Personal (non-group-writable) parent: created dir keeps umask default (0755).
	personal := t.TempDir()
	if err := os.Chmod(personal, 0755); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	personalChild := filepath.Join(personal, "c")
	if err := MkdirAllShared(personalChild); err != nil {
		t.Fatalf("MkdirAllShared: %v", err)
	}
	if mode := statMode(t, personalChild); mode != 0755 {
		t.Errorf("dir under personal parent = %o, want unchanged 0755", mode)
	}
}

func statMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func TestIsImg(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"env.img", true},
		{"env.ext3", true},
		{"ENV.EXT3", true}, // case-insensitive
		{"env.sqf", false},
		{"env", false},
	} {
		if got := IsImg(tc.path); got != tc.want {
			t.Errorf("IsImg(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestRemoveAllWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	root := filepath.Join(t.TempDir(), "tree")
	locked := filepath.Join(root, "a", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err == nil {
		t.Fatal("plain RemoveAll should fail on a no-write directory")
	}
	if err := RemoveAllWritable(root); err != nil {
		t.Fatalf("RemoveAllWritable: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("tree still exists: %v", err)
	}
}

func TestIsTextFileTellsAScriptFromAnImage(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	image := filepath.Join(dir, "env.img")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n#DEP: samtools/1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image, append([]byte("hsqs"), make([]byte, 64)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := IsTextFile(script); err != nil || !ok {
		t.Errorf("script: text=%v err=%v, want text", ok, err)
	}
	if ok, err := IsTextFile(image); err != nil || ok {
		t.Errorf("image: text=%v err=%v, want not text", ok, err)
	}
}

func TestIsWritableLayer(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, "stage")
	for _, sub := range []string{"upper", "work"} {
		if err := os.MkdirAll(filepath.Join(stage, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !IsWritableLayer(stage) || !IsWritableLayer("env.img") {
		t.Error("a staging directory and an .img should be writable layers")
	}
	if IsWritableLayer(dir) || IsWritableLayer(filepath.Join(dir, "tool.sqf")) {
		t.Error("a plain directory and an .sqf should not be")
	}
}

func TestRealHome(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv(EnvRealHome, "")
	if got, _ := RealHome(); got != "/home/u" {
		t.Errorf("RealHome = %q, want /home/u", got)
	}
	ReplaceHome("/scratch/u/home")
	ReplaceHome("/scratch/u/home")
	if got := os.Getenv("HOME"); got != "/scratch/u/home" {
		t.Errorf("HOME = %q, want the replacement", got)
	}
	if got, _ := RealHome(); got != "/home/u" {
		t.Errorf("RealHome after replacing = %q, want /home/u", got)
	}
}

func TestWithHomeHint(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv(EnvRealHome, "")
	err := &os.PathError{Op: "mkdir", Path: "/home/u/.cache", Err: syscall.EROFS}
	if got := withHomeHint(err, "/home/u/.cache/x"); !errors.Is(got, syscall.EROFS) || !strings.Contains(got.Error(), "home_override") {
		t.Errorf("hint missing or error not wrapped: %v", got)
	}
	if got := withHomeHint(err, "/data/x"); got != err {
		t.Errorf("a path outside HOME got a hint: %v", got)
	}
	t.Setenv(EnvRealHome, "/home/real")
	if got := withHomeHint(err, "/home/u/.cache/x"); got != err {
		t.Errorf("a replaced HOME got a hint: %v", got)
	}
}

// The environment overlay in a directory is the first of env-$USER.img,
// env-$USER.ext3, env.img and env.ext3 that exists.
func TestFindEnvOverlayOrder(t *testing.T) {
	t.Setenv("USER", "alice")
	order := []string{"env-alice.img", "env-alice.ext3", "env.img", "env.ext3"}
	for i, first := range order {
		dir := t.TempDir()
		for _, name := range order[i:] {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, envImg := range []string{"", "env.img"} {
			if got := FindEnvOverlay(envImg, dir); got != filepath.Join(dir, first) {
				t.Errorf("with %v present, FindEnvOverlay(%q) = %s, want %s", order[i:], envImg, got, first)
			}
		}
	}

	dir := t.TempDir()
	if got := FindEnvOverlay("", dir); got != "" {
		t.Errorf("an empty directory found %s", got)
	}
	if got := FindEnvOverlay("my.ext3", dir); got != "my.ext3" {
		t.Errorf("an explicit path was changed to %s", got)
	}
}

// A path that cannot be checked is not known to exist, and each check says which
// way it fails.
func TestPathChecks(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "run.sh")
	closed := filepath.Join(dir, "closed")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		file:                          "",
		dir:                           "is a directory",
		filepath.Join(dir, "missing"): "not found",
		filepath.Join(file, "below"):  "not found",
	}
	if os.Geteuid() != 0 { // root enters any directory
		cases[filepath.Join(closed, "below")] = "cannot be read: permission denied"
	}
	for path, want := range cases {
		if got := FileExists(path); got != (want == "") {
			t.Errorf("FileExists(%s) = %v", path, got)
		}
		got := ""
		if err := CheckFile(path); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("CheckFile(%s) = %q, want %q", path, got, want)
		}
		switch path {
		case dir:
			want = ""
		case file:
			want = "is not a directory"
		}
		if got = ""; CheckDir(path) != nil {
			got = CheckDir(path).Error()
		}
		if got != want {
			t.Errorf("CheckDir(%s) = %q, want %q", path, got, want)
		}
		if err := CheckPath(path); (err == nil) != (path == dir || path == file) {
			t.Errorf("CheckPath(%s) = %v", path, err)
		}
	}
}

func TestWorkingPathKeepsAFileInTheWorkingDirectoryAPath(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(wd, "x.sqf"):               "./x.sqf",
		filepath.Join(wd, "out", "x.sqf"):        "out/x.sqf",
		filepath.Join(filepath.Dir(wd), "y.sqf"): filepath.Join(filepath.Dir(wd), "y.sqf"),
	} {
		if got := WorkingPath(path); got != want {
			t.Errorf("WorkingPath(%s) = %q, want %q", path, got, want)
		}
	}
}
