package command

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/condatainer/condatainer/internal/logging"
)

func TestShowSiteTextLeavesOutTheUsualLines(t *testing.T) {
	usual := regexp.MustCompile(`^Submitted batch job \d+$`)
	for output, want := range map[string]string{
		"Submitted batch job 1\n":                                     "",
		"\nSubmitted batch job 1\n":                                   "",
		"SITE WARNING:\n 15 minutes only\nSubmitted batch job 1\n":    "SITE WARNING:\n 15 minutes only\n",
		"sbatch: one\r\n\nsbatch: two\nSubmitted batch job 1\nlast\n": "sbatch: one\n\nsbatch: two\nlast\n",
	} {
		var got bytes.Buffer
		ShowSiteText(logging.WithWriter(context.Background(), &got), []byte(output), usual)
		if got.String() != want {
			t.Errorf("%q shows %q; want %q", output, got.String(), want)
		}
	}
}

func TestShowSiteTextIsShownOnceOnStderr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stderr")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func(stderr *os.File) { os.Stderr = stderr }(os.Stderr)
	os.Stderr = file
	for range 3 {
		ShowSiteText(context.Background(), []byte("the same text of a site\n"), regexp.MustCompile("^$"))
	}
	file.Close()
	if got, _ := os.ReadFile(path); string(got) != "the same text of a site\n" {
		t.Errorf("stderr = %q; want the text once", got)
	}
}
