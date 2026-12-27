package utils

import (
	"bufio"
	"context"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	fn()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestPrintLinkIsTheLinkAloneOnALine(t *testing.T) {
	const link = "http://localhost:1/?cnt_token=abcdefghijklmnop"
	if got := captureStderr(t, func() { PrintLink(link) }); got != link+"\n" {
		t.Errorf("PrintLink wrote %q, want the link and a newline only", got)
	}
}

func TestPrintLinkIsQuietInQuietMode(t *testing.T) {
	old := QuietMode
	QuietMode = true
	defer func() { QuietMode = old }()
	if got := captureStderr(t, func() { PrintLink("http://localhost:1/") }); got != "" {
		t.Errorf("PrintLink wrote %q in quiet mode", got)
	}
}

// The lines the reader keeps are taken from the front, and the first it refuses is left for the next read.
func TestReadLeadingLinesStopsBeforeTheFirstRefused(t *testing.T) {
	keep := func(line string) bool { return strings.Contains(line, "=") && !strings.Contains(line, ":") }
	for _, tc := range []struct {
		name, in string
		kept     []string
		next     string
	}{
		{"answers follow", "A=1\nB=2\nhttps://x\n/y\n", []string{"A=1", "B=2"}, "https://x"},
		{"none kept", "https://x\n", nil, "https://x"},
		{"all kept, no final newline", "A=1\nB=2", []string{"A=1", "B=2"}, ""},
		{"empty", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := bufio.NewReader(strings.NewReader(tc.in))
			got, err := readLeadingLines(context.Background(), r, keep)
			if err != nil {
				t.Fatal(err)
			}
			next, _, _ := readLineFrom(context.Background(), r)
			if !reflect.DeepEqual(got, tc.kept) || next != tc.next {
				t.Errorf("kept %q then read %q, want %q then %q", got, next, tc.kept, tc.next)
			}
		})
	}
}
