package cmd

import (
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
)

// Text without quotes arrives as several arguments, and is refused rather than cut to its first word.
func TestServerMessageTakesOneText(t *testing.T) {
	for _, args := range [][]string{nil, {"Disk", "space", "low"}} {
		if err := serverMessageCmd.Args(serverMessageCmd, args); err == nil {
			t.Errorf("%q is accepted", args)
		}
	}
	if err := serverMessageCmd.Args(serverMessageCmd, []string{"Disk space low"}); err != nil {
		t.Error(err)
	}
}

// A level nobody knows still delivers the message.
func TestServerMessageShowsAnUnknownLevelAsInfo(t *testing.T) {
	t.Setenv("CNT_HELPER_ID", "t-1")
	t.Setenv("CNT_HELPER_STATE_DIR", t.TempDir())
	t.Cleanup(func() { serverMessageLevel = "info" })
	for level, want := range map[string]string{"warn": "warn", "warning": "info"} {
		serverMessageLevel = level
		if err := serverMessageCmd.RunE(serverMessageCmd, []string{level}); err != nil {
			t.Fatal(err)
		}
		events, _, err := helper.ReadEventsFrom("t-1", 0)
		if err != nil || len(events) == 0 {
			t.Fatalf("events = %v, err = %v", events, err)
		}
		if ev := events[len(events)-1]; ev.Text != level || ev.Level != want {
			t.Errorf("--level %s: event %+v, want level %s", level, ev, want)
		}
	}
}
