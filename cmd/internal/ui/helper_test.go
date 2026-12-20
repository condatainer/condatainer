package ui

import (
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
)

func TestFormatRunSlotsListsByName(t *testing.T) {
	r := &helper.HelperRun{Slots: map[string]string{"index": "b/star/2", "genome": "a/genome/1"}}
	if got := formatRunSlots(r); got != "genome=a/genome/1 index=b/star/2" {
		t.Errorf("formatRunSlots = %q", got)
	}
	if formatRunSlots(&helper.HelperRun{}) != "" {
		t.Error("a run with no slots should list none")
	}
}
