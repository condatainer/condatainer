package producer

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAwaitReturnsWhenNothingHolds(t *testing.T) {
	target := filepath.Join(t.TempDir(), "demo.sqf")
	for _, state := range []string{"missing", "abandoned"} {
		if state == "abandoned" {
			if err := Acquire(Path(target), Info{}); err != nil {
				t.Fatal(err)
			}
		}
		if waited, err := Await(t.Context(), Path(target), target); waited || err != nil {
			t.Errorf("%s lock: waited %v, err %v", state, waited, err)
		}
	}
}

func TestAwaitWaitsForARunningHolder(t *testing.T) {
	previous := AwaitInterval
	AwaitInterval = time.Millisecond
	t.Cleanup(func() { AwaitInterval = previous })
	target := filepath.Join(t.TempDir(), "demo.sqf")
	guard, err := AcquireLocal(target)
	if err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := Await(cancelled, Path(target), target); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held lock: err = %v, want a deadline", err)
	}

	time.AfterFunc(20*time.Millisecond, func() { guard.Release() }) //nolint:errcheck
	if waited, err := Await(t.Context(), Path(target), target); !waited || err != nil {
		t.Fatalf("released lock: waited %v, err %v", waited, err)
	}
}
