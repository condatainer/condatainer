package utils

import (
	"bufio"
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestConfirm(t *testing.T) {
	for _, tc := range []struct {
		why, input  string
		yes, no     bool // the answer when Enter means yes, and when it means no
		endsTheLine bool
	}{
		{"Enter takes the default", "\n", true, false, false},
		{"y agrees", "y\n", true, true, false},
		{"yes agrees in any case", "YES\n", true, true, false},
		{"n declines", "n\n", false, false, false},
		{"anything else declines", "maybe\n", false, false, false},
		{"input that ended declines", "", false, false, true},
	} {
		for byDefault, want := range map[bool]bool{true: tc.yes, false: tc.no} {
			var out bytes.Buffer
			got := confirm(context.Background(), &out, "Push? ", byDefault, bufio.NewReader(strings.NewReader(tc.input)))
			if got != want {
				t.Errorf("%s: answered %v with default %v, want %v", tc.why, got, byDefault, want)
			}
			if ended := strings.HasSuffix(out.String(), "\n"); ended != tc.endsTheLine {
				t.Errorf("%s: ended the prompt's line: %v, want %v", tc.why, ended, tc.endsTheLine)
			}
		}
	}
}
