// Package projecttest builds the frozen environments that tests of a project pin.
package projecttest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/project/lock"
)

// WriteEnv packs an environment snapshot holding content at path, replacing what is there, and returns its manifest.
//   - Another content is another identity.
//   - The test is skipped when the host cannot build or read a .sqf.
func WriteEnv(t testing.TB, path, content string) meta.Manifest {
	t.Helper()
	for _, tool := range []string{"mksquashfs", "unsquashfs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion, Name: meta.EnvName, Type: artifact.TypeEnv,
		BuildType: meta.BuildTypeSnapshot, Platform: meta.NativePlatform(),
	}
	identity, err := key.PayloadKey([]key.TreeRecord{{Type: 'f', Mode: 0o644, Path: meta.EnvPrefix + "/file", ID: content}})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Keys = meta.Keys{Identity: identity, Equiv: identity}

	staging := t.TempDir()
	dir := filepath.Join(staging, meta.DirName)
	if err := meta.StageRuntime(dir, meta.Runtime{
		SchemaVersion: meta.SchemaVersion, Name: meta.EnvName, Type: artifact.TypeEnv,
		Platform: meta.NativePlatform(), Prefix: meta.EnvPrefix,
	}); err != nil {
		t.Fatal(err)
	}
	if err := meta.StageManifest(dir, manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	pack := exec.Command("mksquashfs", staging, path, "-no-progress", "-noappend", "-quiet", "-no-xattrs")
	if out, err := pack.CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, out)
	}
	return manifest
}

// PinEnv writes a snapshot holding content at relative under root, and pins it in the project there, which it creates when there is none.
func PinEnv(t testing.TB, root, relative, content string) {
	t.Helper()
	manifest := WriteEnv(t, filepath.Join(root, relative), content)
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := lock.StageEntry(root, capsule.EntryName(manifest.Name, manifest.Keys.Identity.Digest()),
		map[string][]byte{meta.FileName: data})
	if err != nil {
		t.Fatal(err)
	}
	current, err := lock.Load(root)
	if err != nil {
		current = lock.New()
	}
	if err := lock.Apply(root, current, &lock.Pinned{
		Request: lock.PathPrefix + filepath.ToSlash(relative), Name: manifest.Name,
		Artifact: entry, Arch: meta.NativeArch(), Manual: true,
	}); err != nil {
		t.Fatal(err)
	}
}
