package scheduler

import (
	"testing"

	"github.com/condatainer/condatainer/internal/utils"
)

func TestSanitizeJobName(t *testing.T) {
	if got := SanitizeJobName("star/2.7.11b@abc 1"); got != "star-2.7.11b-abc-1" {
		t.Errorf("sanitized = %q", got)
	}
}

func TestHeaderNameIsChecked(t *testing.T) {
	if _, err := readPlainHeaders(utils.ScanAnnotations([]byte("#!/bin/bash\n#NAME: two words\n"))); err == nil {
		t.Error("a name with a space was accepted")
	}
}
