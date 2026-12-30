package restore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/store"
)

// A restore that waits takes a project path once the run that holds it gives it up.
func TestRunWaitsForAHeldPath(t *testing.T) {
	previous := producer.AwaitInterval
	producer.AwaitInterval = time.Millisecond
	t.Cleanup(func() { producer.AwaitInterval = previous })
	root, l, _, _, at := bothWays(t)
	source := filepath.Join(t.TempDir(), "tool.sqf")
	if err := os.WriteFile(source, []byte("the named build"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{Wait: true, lookupAt: missingAt, lookup: func(name string, keys meta.Keys, _ Match, _ []string) (store.Candidate, bool) {
		return store.Candidate{Name: name, Path: source, Identity: keys.Identity, Equiv: keys.Equiv}, true
	}}
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	guard, err := producer.AcquireLocal(at)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { guard.Release() }) //nolint:errcheck

	if _, err := Run(context.Background(), root, l, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(at); err != nil {
		t.Errorf("the path was not restored: %v", err)
	}
}
