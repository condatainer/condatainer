package scheduler

import (
	"testing"
)

func TestSanitizeJobName(t *testing.T) {
	if got := SanitizeJobName("star/2.7.11b@abc 1"); got != "star-2.7.11b-abc-1" {
		t.Errorf("sanitized = %q", got)
	}
}
