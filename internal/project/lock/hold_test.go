package lock

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Commands that change the lock at the same time each keep what the others wrote.
func TestWritersAtOnceLoseNothing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(Dir(root), 0o775); err != nil {
		t.Fatal(err)
	}
	const writers = 8
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			l, held, err := LoadForWrite(t.Context(), root)
			if err != nil {
				t.Error(err)
				return
			}
			defer held.Close()
			if l.Source == "" {
				l.Source = "https://example.org/"
			}
			l.Source += "x"
			time.Sleep(5 * time.Millisecond)
			if err := Publish(root, l); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	l, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.org/" + strings.Repeat("x", writers); l.Source != want {
		t.Errorf("source = %q, want %q", l.Source, want)
	}
}

func TestAWaitingWriterCanBeInterrupted(t *testing.T) {
	root := t.TempDir()
	_, held, err := LoadForWrite(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	defer cancel()
	if _, _, err := LoadForWrite(ctx, root); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the context's", err)
	}
}
