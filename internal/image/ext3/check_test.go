package ext3

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRepairMendsWhatTheCheckLeaves(t *testing.T) {
	if _, err := exec.LookPath("e2fsck"); err != nil {
		t.Skip("e2fsck not available")
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, damage string // damage is a debugfs command
		want         RepairResult
	}{
		{"a folder in upper is gone", `clri "/upper/a b"`, RepairResult{Repaired: true, Lost: 1}},
		{"upper is gone", "clri /upper", RepairResult{Repaired: true, Lost: 1, Unusable: true}},
	} {
		img := newTree(t)
		if out, err := exec.Command("debugfs", "-w", "-R", tc.damage, img).CombinedOutput(); err != nil {
			t.Fatalf("debugfs: %v\n%s", err, out)
		}
		if _, err := CheckIntegrity(ctx, img, true); !errors.Is(err, ErrNeedsRepair) {
			t.Errorf("%s: CheckIntegrity = %v, want ErrNeedsRepair", tc.name, err)
		}
		if got, err := Repair(ctx, img); err != nil || got != tc.want {
			t.Errorf("%s: Repair = (%+v, %v), want %+v", tc.name, got, err, tc.want)
		}
		if _, err := CheckIntegrity(ctx, img, true); err != nil {
			t.Errorf("%s: after the repair: %v", tc.name, err)
		}
	}

	clean := newTree(t)
	if got, err := Repair(ctx, clean); err != nil || got != (RepairResult{}) {
		t.Errorf("a clean image: Repair = (%+v, %v)", got, err)
	}
	junk := filepath.Join(t.TempDir(), "junk.img")
	if err := os.WriteFile(junk, make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Repair(ctx, junk); !errors.Is(err, ErrCannotRepair) {
		t.Errorf("a file that is no image: err = %v, want ErrCannotRepair", err)
	}
}
