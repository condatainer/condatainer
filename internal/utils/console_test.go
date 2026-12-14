package utils

import (
	"bufio"
	"context"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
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

// An open pipe with nothing in it is left alone, and the lines of one that holds data or has ended are read.
func TestReadLeadingLinesDoesNotWaitForASilentPipe(t *testing.T) {
	keep := func(line string) bool { return strings.Contains(line, "=") }
	read := func(f *os.File) []string {
		t.Helper()
		got := make(chan []string, 1)
		go func() {
			lines, _ := leadingLinesFrom(context.Background(), f, bufio.NewReader(f), keep)
			got <- lines
		}()
		select {
		case lines := <-got:
			return lines
		case <-time.After(5 * time.Second):
			t.Fatalf("the read waited for input (%s)", f.Name())
			return nil
		}
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if got := read(r); got != nil {
		t.Errorf("a silent pipe gave %q, want nothing", got)
	}
	if _, err := w.WriteString("A=1\nanswer\n"); err != nil {
		t.Fatal(err)
	}
	if got := read(r); !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Errorf("a pipe holding data gave %q, want [A=1]", got)
	}

	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if got := read(null); got != nil {
		t.Errorf("an ended input gave %q, want nothing", got)
	}
}
