package cmd

import (
	"context"
	"errors"
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
)

func TestRunByIDFindsOnlyAnExactID(t *testing.T) {
	runs := []*helper.HelperRun{{ID: "code-server-20261220-004344", Name: "code-server"}, {ID: "code-server-20261220-010000", Name: "code-server"}}
	if r := runByID(runs, "code-server-20261220-010000"); r != runs[1] {
		t.Errorf("runByID found %v, want the second run", r)
	}
	for _, name := range []string{"code-server", "code-server-20261220", ""} {
		if r := runByID(runs, name); r != nil {
			t.Errorf("runByID(%q) found %q, want nothing", name, r.ID)
		}
	}
}

func TestRunHelperStopExitsCleanlyOnlyWhenARunStops(t *testing.T) {
	for _, name := range []string{"", "no-such-run"} {
		if err := runHelperStop(context.Background(), name, true); !errors.Is(err, errNoRunToStop) {
			t.Errorf("runHelperStop(%q) with nothing running = %v, want errNoRunToStop", name, err)
		}
	}
}
