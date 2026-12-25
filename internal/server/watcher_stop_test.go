package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
)

// A stop request runs beside the watcher loop. The race detector reports a map they share unguarded.
func TestStopRunsBesideTheWatcher(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &srv{ctx: context.Background(), brokers: newBrokerRegistry(), proxies: newProxyRegistry(nil)}
	s.watcher = newWatcher(s)
	var ids []string
	for i := range 20 {
		id := fmt.Sprintf("igv-%d", i)
		ids = append(ids, id)
		if err := os.MkdirAll(config.GetHelperStateDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := helper.AppendHistory(&helper.HelperRun{ID: id, Name: "igv", Runner: "local", Status: "running", StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	s.watcher.prePopulateDone()

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for _, id := range ids {
			s.handleHelperStop(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), id)
		}
	}()
	for running := true; running; {
		s.watcher.tick()
		select {
		case <-stopped:
			running = false
		default:
		}
	}
	for _, id := range ids {
		if got := helper.HistoryEntryForID(id).Status; got != "done" {
			t.Errorf("%s: status = %q, want done", id, got)
		}
	}
}
