package cmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
	"github.com/condatainer/condatainer/internal/store"
)

// A pinned path is in the project already, so nothing is copied for it.
func TestProjectStoreAddSkipsPathPins(t *testing.T) {
	root := projectRootDir(t)
	projecttest.PinEnv(t, root, "env.sqf", "content")
	found, err := buildsToAdd(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(found.add)+len(found.missing) != 0 {
		t.Errorf("found %+v", found)
	}
	if _, err := buildsToAdd(context.Background(), root, []string{"nothing/1.0"}); err == nil {
		t.Error("a name the project does not pin was accepted")
	}
}

// Declining the copy still fails when a pinned overlay is not installed.
func TestProjectStoreAddDeclinedWithMissingFails(t *testing.T) {
	root, layer := projectRootDir(t), t.TempDir()
	previous := config.GlobalDataPaths
	t.Cleanup(func() { config.GlobalDataPaths = previous })
	config.GlobalDataPaths.ImagesDirs = []string{layer}

	installed := projecttest.WriteEnv(t, filepath.Join(layer, "env.sqf"), "here")
	data, err := json.Marshal(installed)
	if err != nil {
		t.Fatal(err)
	}
	here, err := lock.StageEntry(root, capsule.EntryName(installed.Name, installed.Keys.Identity.Digest()),
		map[string][]byte{meta.FileName: data})
	if err != nil {
		t.Fatal(err)
	}
	current := lock.New()
	current.Pins[installed.Name] = pinOf(here)
	current.Pins["gone/1.0"] = pinOf(vendorArtifact(t, root, "gone/1.0", "#!/bin/bash\n"))
	if err := lock.Publish(root, current); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	// A test's stdin is empty, so the prompt is declined.
	cmd := newProjectStoreAddCmd()
	cmd.SetArgs(nil)
	cmd.SetOut(io.Discard)
	err = cmd.ExecuteContext(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(lock.ImagesPath(root)); !os.IsNotExist(err) {
		t.Errorf("something was copied: %v", err)
	}
}

// An installed build is copied into the project's store, which git leaves out, and the original stays.
func TestAddBuilds(t *testing.T) {
	root, layer := t.TempDir(), t.TempDir()
	installed := filepath.Join(layer, "env.sqf")
	projecttest.WriteEnv(t, installed, "content")
	one, err := additionAt(installed)
	if err != nil {
		t.Fatal(err)
	}
	if err := addBuilds(root, []addition{one}); err != nil {
		t.Fatal(err)
	}
	dir := lock.ImagesPath(root)
	kept := store.Scan(store.ScanOptions{Dirs: []string{dir}, Stored: true}).Candidates
	if len(kept) != 1 || kept[0].Identity != one.artifact.IdentityRef() {
		t.Fatalf("kept %+v", kept)
	}
	for _, path := range []string{installed, filepath.Join(dir, ".gitignore")} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
}
