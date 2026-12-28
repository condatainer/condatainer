package lock

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestIgnoreLine(t *testing.T) {
	root, cwd := "/p", "/p/src"
	for arg, want := range map[string]string{
		"tmp/*.py":     "/src/tmp/*.py",
		"../data":      "/data",
		"gen/":         "/src/gen/",
		"/notebooks":   "/notebooks",
		"/p/src/a.sh":  "/src/a.sh",
		"./a.sh":       "/src/a.sh",
		"../../escape": "",
		"/":            "",
		"..":           "",
	} {
		got, err := IgnoreLine(root, cwd, arg)
		if (err != nil) != (want == "") || got != want {
			t.Errorf("%q: %q, %v; want %q", arg, got, err, want)
		}
	}
}

func TestScriptsMatchingCountsScriptsInsideADirectory(t *testing.T) {
	root := t.TempDir()
	write(t, root, "lib/a.sh", "#!/bin/bash\n")
	write(t, root, "lib/deep/b.sh", "#!/bin/bash\n")
	write(t, root, "keep.sh", "#!/bin/bash\n")
	write(t, root, "cnt-lock/ignore", "/lib\n")

	got, err := ScriptsMatching(root, "/lib/")
	if err != nil || !reflect.DeepEqual(got, []string{"lib/a.sh", "lib/deep/b.sh"}) {
		t.Errorf("scripts = %v, %v", got, err)
	}
}

func TestWriteIgnoreListSortsAndDeduplicates(t *testing.T) {
	root := t.TempDir()
	if err := WriteIgnoreList(root, []string{"/b", "# note", "/a", "/b"}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadIgnoreList(filepath.Clean(root))
	if err != nil || !reflect.DeepEqual(got, []string{"# note", "/a", "/b"}) {
		t.Errorf("list = %v, %v", got, err)
	}
}

// Each rule counts what it leaves out. A folder hides what is in it, and a plain file is no script.
func TestListIgnored(t *testing.T) {
	root := t.TempDir()
	const script = "#!/bin/bash\n"
	for rel, body := range map[string]string{
		".gitignore":        "venv/\n*.log\ntmp.sh\n",
		"runs/.gitignore":   "scratch/\n!tmp.sh\n",
		"cnt-lock/ignore":   "# old work\n/old\n/src/*.sh\n/src/a.*\n/link.sh\n/gone\n",
		"venv/bin/x.sh":     script,
		"run.log":           "text\n",
		"tmp.sh":            script,
		"runs/tmp.sh":       script,
		"runs/scratch/y":    script,
		"old/deep/z.sh":     script,
		"src/a.sh":          script,
		"src/b.sh":          script,
		"src/keep.R":        "#!/usr/bin/env Rscript\n",
		".hidden/inside.sh": script,
	} {
		write(t, root, rel, body)
	}
	if err := os.Symlink("src/a.sh", filepath.Join(root, "link.sh")); err != nil {
		t.Fatal(err)
	}
	got, err := ListIgnored(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []IgnoreRule{
		{Line: "/link.sh", Matches: 1, Path: "link.sh"},
		{Line: "/old", Matches: 1, Path: "old/"},
		{Line: "scratch/", Gitignore: "runs/.gitignore", Matches: 1, Path: "runs/scratch/"},
		{Line: "/src/*.sh", Matches: 2, Path: "src/a.sh"},
		{Line: "/src/a.*", Matches: 1, Path: "src/a.sh"},
		{Line: "tmp.sh", Gitignore: ".gitignore", Matches: 1, Path: "tmp.sh"},
		{Line: "venv/", Gitignore: ".gitignore", Matches: 1, Path: "venv/"},
		{Line: "/gone"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}
