package image

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A protected image must be refused as protected, never as in use: the two send
// a reader to entirely different places.
func TestWriteLockTellsProtectedFromInUse(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the write bit")
	}
	path := filepath.Join(t.TempDir(), "pinned.sqf")
	if err := os.WriteFile(path, []byte("payload"), 0o444); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireLock(path, true)
	if err == nil {
		t.Fatal("locking a read-only image for writing should fail")
	}
	if !errors.Is(err, ErrProtected) {
		t.Errorf("want ErrProtected, got %v", err)
	}
	if errors.Is(err, ErrInUse) {
		t.Errorf("a protected image is not in use: %v", err)
	}

	// The same image still reads, which is the point of pinning it.
	lock, err := AcquireLock(path, false)
	if err != nil {
		t.Fatalf("a protected image must stay readable: %v", err)
	}
	lock.Close()
}

// An image writable by its owner but not the caller is protected too, and the
// message names the owner instead of a chmod the caller cannot run.
func TestWriteLockNamesTheOwnerOfSomeoneElsesImage(t *testing.T) {
	path := ""
	for _, candidate := range []string{"/etc/passwd", "/etc/hosts", "/etc/group"} {
		info, err := os.Stat(candidate)
		if err != nil || info.Mode().Perm()&0o200 == 0 {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
			path = candidate
			break
		}
	}
	if path == "" || os.Geteuid() == 0 {
		t.Skip("needs a file another user owns and can write")
	}

	_, err := AcquireLock(path, true)
	if !errors.Is(err, ErrProtected) {
		t.Fatalf("want ErrProtected, got %v", err)
	}
	if !strings.Contains(err.Error(), "not writable by you (owner: ") || strings.Contains(err.Error(), "chmod") {
		t.Errorf("got %q, want the owner named and no chmod hint", err)
	}
}

// Restoring the write bit releases the pin, so protection stays a reversible
// marker rather than a state a user cannot get out of.
func TestClearingProtectionAllowsTheWriteLock(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the write bit")
	}
	path := filepath.Join(t.TempDir(), "pinned.sqf")
	if err := os.WriteFile(path, []byte("payload"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireLock(path, true)
	if err != nil {
		t.Fatalf("chmod +w should allow the write lock: %v", err)
	}
	lock.Close()
}

// A held exclusive lock is the one cause that is "in use".
func TestConflictingLockReportsInUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.sqf")
	if err := os.WriteFile(path, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := AcquireLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	if err := CheckAvailable(path, false); !errors.Is(err, ErrInUse) {
		t.Errorf("want ErrInUse while an exclusive lock is held, got %v", err)
	}
}

// A missing image is neither protected nor in use.
func TestMissingImageIsNeitherProtectedNorInUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.sqf")
	err := CheckAvailable(path, true)
	if !errors.Is(err, fs.ErrNotExist) && err == nil {
		t.Fatal("a missing image must fail")
	}
	if errors.Is(err, ErrProtected) || errors.Is(err, ErrInUse) {
		t.Errorf("missing image misreported: %v", err)
	}
}

// A freeze holds a shared lock while it packs: it reads, so it needs no write
// bit, and shared already conflicts with the exclusive lock a writer takes.
func TestSharedLockHeldWhileReadingExcludesAWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(path, []byte("payload"), 0o444); err != nil {
		t.Fatal(err)
	}

	held, err := AcquireLock(path, false)
	if err != nil {
		t.Fatalf("a protected overlay must stay readable: %v", err)
	}
	defer held.Close()

	// Another reader is fine; a writer is not.
	if err := CheckAvailable(path, false); err != nil {
		t.Errorf("a second reader was refused: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckAvailable(path, true); !errors.Is(err, ErrInUse) {
		t.Errorf("a writer was allowed in during a read: %v", err)
	}
}

// The messages are written once: a sentinel matched with errors.Is does not
// print its own text after them.
func TestLockMessagesDoNotRepeatTheSentinel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.sqf")
	if err := os.WriteFile(path, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := AcquireLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	for _, write := range []bool{true, false} {
		err := CheckAvailable(path, write)
		if !errors.Is(err, ErrInUse) {
			t.Fatalf("write=%v: want ErrInUse, got %v", write, err)
		}
		if strings.Contains(err.Error(), ErrInUse.Error()) {
			t.Errorf("write=%v: %q repeats the sentinel text", write, err)
		}
	}

	if os.Geteuid() != 0 {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		err := CheckAvailable(path, true)
		if !errors.Is(err, ErrProtected) || strings.Contains(err.Error(), ErrProtected.Error()) {
			t.Errorf("protected: got %q, want a message that matches ErrProtected without repeating it", err)
		}
	}
}

func TestReplaceRefusesAnImageInUse(t *testing.T) {
	dir := t.TempDir()
	target, prepared := filepath.Join(dir, "a.sqf"), filepath.Join(dir, "a.part")
	for path, data := range map[string]string{target: "old", prepared: "new"} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := AcquireLock(target, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := Replace(prepared, target); !errors.Is(err, ErrInUse) {
		t.Errorf("err = %v, want ErrInUse", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "old" {
		t.Errorf("an image in use now holds %q", data)
	}
	reader.Close() //nolint:errcheck

	if err := Replace(prepared, target); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "new" {
		t.Errorf("target holds %q, want the prepared content", data)
	}
}
