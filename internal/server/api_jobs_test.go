package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
