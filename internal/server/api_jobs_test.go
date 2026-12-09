package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
)

// A message the replay already read is not sent again when the watcher
// publishes it, and a message written after the replay is sent once.
func TestHelperLogsSkipsReplayedMessages(t *testing.T) {
	const id = "demo-1"
	t.Setenv("CNT_HELPER_ID", id)
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	for _, text := range []string{"A", "B"} {
		if err := helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: "info", Text: text}); err != nil {
			t.Fatal(err)
		}
	}

	s := &srv{brokers: newBrokerRegistry()}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handleHelperLogs(w, r, id)
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	next := func() string {
		t.Helper()
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var m helper.MessageLine
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					t.Fatal(err)
				}
				return m.Text
			}
		}
		t.Fatalf("stream ended: %v", sc.Err())
		return ""
	}

	if got := next() + next(); got != "AB" {
		t.Fatalf("replay = %q; want AB", got)
	}

	// The watcher has not polled yet: it publishes what the replay read, then a new line.
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "msg", Level: "info", Text: "C"}); err != nil {
		t.Fatal(err)
	}
	msgs, _, _ := helper.ReadMessages(id, 0)
	for _, m := range msgs {
		s.brokers.publish(id, m)
	}
	if got := next(); got != "C" {
		t.Fatalf("first live message = %q; want C", got)
	}
}

// syncWriter is a response writer that holds its first write until released,
// like a client that is not reading, and can be read while the handler runs.
type syncWriter struct {
	mu    sync.Mutex
	hdr   http.Header
	buf   strings.Builder
	gate  chan struct{}
	first chan struct{}
}

func (w *syncWriter) Header() http.Header { return w.hdr }
func (w *syncWriter) WriteHeader(int)     {}
func (w *syncWriter) Flush()              {}
func (w *syncWriter) Write(p []byte) (int, error) {
	select {
	case <-w.first:
	default:
		close(w.first)
		<-w.gate
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}
func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// A client that falls behind and loses live messages to a full channel still
// receives each message once.
func TestHelperLogsRecoversLostMessages(t *testing.T) {
	const id = "demo-1"
	t.Setenv("CNT_HELPER_ID", id)
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	if err := helper.AppendEvent(id, helper.StateEvent{Type: "msg", Text: "A"}); err != nil {
		t.Fatal(err)
	}

	s := &srv{brokers: newBrokerRegistry()}
	w := &syncWriter{hdr: http.Header{}, gate: make(chan struct{}), first: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		s.handleHelperLogs(w, httptest.NewRequest(http.MethodGet, "/logs", nil).WithContext(ctx), id)
		close(ended)
	}()

	<-w.first // the replay is read and the handler is blocked writing it
	// The watcher's backlog fills the channel, and the lines after it are dropped.
	for i := 0; i < 100; i++ {
		if err := helper.AppendEvent(id, helper.StateEvent{Type: "msg", Text: fmt.Sprintf("m%03d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	msgs, _, _ := helper.ReadMessages(id, 0)
	for _, m := range msgs[1:] {
		s.brokers.publish(id, m)
	}
	close(w.gate)

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(w.String(), "m099") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-ended
	got := w.String()
	for _, m := range msgs {
		if n := strings.Count(got, `"text":"`+m.Text+`"`); n != 1 {
			t.Errorf("%s was sent %d times; want 1", m.Text, n)
		}
	}
}
