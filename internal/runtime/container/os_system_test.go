package container

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/squashfs"
)

// packOsSqf builds an os overlay at path that holds release as its /etc/os-release, or none when release is empty.
func packOsSqf(t *testing.T, path, release string) {
	t.Helper()
	root := t.TempDir()
	rt := meta.Runtime{SchemaVersion: meta.SchemaVersion, Name: "sys", Type: artifact.TypeOS, Platform: meta.NativePlatform()}
	if err := meta.StageRuntime(filepath.Join(root, meta.DirName), rt); err != nil {
		t.Fatal(err)
	}
	if release != "" {
		if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "etc", "os-release"), []byte(release), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("mksquashfs", root, path, "-no-progress", "-noappend", "-quiet", "-no-xattrs")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, output)
	}
}

// Setup warns about an os overlay of another Linux system than the root, and only about that one.
func TestSetupWarnsAboutMixedSystems(t *testing.T) {
	requireSquashfsTools(t)
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	noble := "NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"24.04\"\n"
	packOsSqf(t, path("noble.sqf"), noble)
	packOsSqf(t, path("noble2.sqf"), noble)
	packOsSqf(t, path("jammy.sqf"), "NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"22.04\"\n")
	packOsSqf(t, path("unnamed.sqf"), "")

	warnings := func(names ...string) []string {
		t.Helper()
		var overlays, out []string
		for _, name := range names {
			overlays = append(overlays, path(name))
		}
		result, err := Setup(SetupConfig{Overlays: overlays})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range result.Diagnostics {
			if strings.Contains(d.Message, "may not start") {
				out = append(out, d.Message)
			}
		}
		return out
	}
	if got := warnings("jammy.sqf"); len(got) != 0 {
		t.Errorf("one system: %q", got)
	}
	if got := warnings("noble.sqf", "unnamed.sqf", "noble2.sqf"); len(got) != 0 {
		t.Errorf("same system: %q", got)
	}
	want := "jammy.sqf is Ubuntu 22.04, but noble.sqf is Ubuntu 24.04. Programs may not start."
	if got := warnings("noble.sqf", "noble2.sqf", "jammy.sqf"); len(got) != 1 || got[0] != want {
		t.Errorf("mixed systems = %q, want %q", got, want)
	}
}

func TestSystemKey(t *testing.T) {
	rocky := &squashfs.OSInfo{ID: "rocky", IDLike: []string{"rhel", "centos", "fedora"}, VersionID: "9.3"}
	for _, tc := range []struct {
		other *squashfs.OSInfo
		same  bool
	}{
		{&squashfs.OSInfo{ID: "rhel", IDLike: []string{"fedora"}, VersionID: "9.5"}, true},
		{&squashfs.OSInfo{ID: "rocky", IDLike: []string{"rhel"}, VersionID: "8.10"}, false},
		{&squashfs.OSInfo{ID: "debian", VersionID: "9"}, false},
	} {
		if got := systemKey(rocky) == systemKey(tc.other); got != tc.same {
			t.Errorf("rocky 9.3 and %s %s the same = %v, want %v", tc.other.ID, tc.other.VersionID, got, tc.same)
		}
	}
}
