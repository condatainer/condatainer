package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
)

func TestFromArchive(t *testing.T) {
	for source, want := range map[string]bool{
		"https://example.org/app.tar.gz": true, "http://example.org/app": true, "./app.tar.gz": true, "./jq": true,
		"docker://ubuntu:22.04": false, "oras://x/y": false, "x.def": false, "x.sh": false, "x.sif": false,
	} {
		if got := fromArchive(source); got != want {
			t.Errorf("fromArchive(%q) = %v, want %v", source, got, want)
		}
	}
}

func TestCheckFromFlags(t *testing.T) {
	t.Cleanup(func() { createFrom, createBin, createInputs = "", nil, nil })
	for _, tc := range []struct {
		from        string
		bin, inputs []string
		args        []string
		want        string
	}{
		{"", nil, nil, []string{"samtools"}, ""},
		{"app.tar.gz", []string{"app"}, nil, nil, ""},
		{"x.def", nil, []string{"a=b"}, nil, ""},
		{"", []string{"app"}, nil, nil, "--bin"},
		{"docker://ubuntu", []string{"app"}, nil, nil, "--bin"},
		{"app.tar.gz", nil, []string{"pkg=x"}, nil, "--input"},
		{"docker://ubuntu", nil, nil, []string{"samtools"}, "samtools"},
	} {
		createFrom, createBin, createInputs = tc.from, tc.bin, tc.inputs
		err := checkFromFlags(tc.args)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err = %v", tc, err)
		}
	}
}

// A dry run and an installed overlay end before the archive is unpacked. This one could not be.
func TestCreateFromArchiveReadsNothing(t *testing.T) {
	prev := config.GlobalDataPaths
	t.Cleanup(func() { config.GlobalDataPaths = prev; createDryRun, createPrefix = false, "" })
	config.GlobalDataPaths.ImagesDirs = nil
	dir := t.TempDir()
	createPrefix = filepath.Join(dir, "app")
	unread := filepath.Join(dir, "app.tar.gz")

	if err := os.WriteFile(unread, []byte("\x1f\x8b"), 0o644); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(dir, "notes.yml")
	if err := os.WriteFile(notes, []byte("name: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	createDryRun = true
	if err := createFromArchive(t.Context(), createPrefix, notes, dir); err == nil {
		t.Error("dry run: a text file was planned as an archive")
	}
	if err := createFromArchive(t.Context(), createPrefix, unread, dir); err != nil {
		t.Errorf("dry run: %v", err)
	}
	createDryRun = false
	if err := createFromArchive(t.Context(), createPrefix, unread, dir); err == nil {
		t.Error("a damaged archive was built")
	}
	if err := os.WriteFile(createPrefix+".sqf", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := createFromArchive(t.Context(), createPrefix, unread, dir); err != nil {
		t.Errorf("installed: %v", err)
	}
}
